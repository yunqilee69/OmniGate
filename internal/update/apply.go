package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ErrNoUpdate 表示没有可用的目标版本（已是最新或本地版本更新），API 层映射为 409。
var ErrNoUpdate = errors.New("当前已是最新版本")

const (
	maxArchiveBytes = 64 << 20  // 归档体积上限，防止异常响应体撑爆内存
	maxBinaryBytes  = 128 << 20 // 归档内可执行文件体积上限
)

// ApplyResult 是一次「一键更新」的结果。
type ApplyResult struct {
	Updated    bool   `json:"updated"`
	Version    string `json:"version"`
	Restarting bool   `json:"restarting"`
	Message    string `json:"message"`
}

// Apply 执行更新：先强制刷新最新版本，再按安装方式分派（独立二进制自替换 / npm 全局升级），
// 最后按运行方式决定如何让新版本生效：后台守护进程拉起重启助手，自启托管的进程非零退出
// 交给 systemd/launchd，其余只提示用户手动重启。
//
// 任何一步失败都返回 error 且不改动磁盘上的可执行文件（校验和不符尤其如此）。
func (c *Checker) Apply(ctx context.Context) (*ApplyResult, error) {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.afterApply = restartNone

	info := c.Info(ctx, true)
	if info.Latest == "" {
		if info.Error != "" {
			return nil, errors.New(info.Error)
		}
		return nil, errors.New("无法获取最新版本")
	}
	// 先判"没有目标版本"再判"平台是否支持"：已是最新的答复与平台无关，
	// 不应在 Windows 上被"无法原地替换"的解释覆盖。
	if normVersion(info.Latest) == normVersion(c.opts.Version) {
		return nil, ErrNoUpdate
	}
	if !info.CanApply {
		if info.ApplyHint != "" {
			return nil, errors.New(info.ApplyHint)
		}
		return nil, ErrNoUpdate
	}

	var (
		msg string
		err error
	)
	if info.InstallKind == "npm" {
		msg, err = c.applyNPM(ctx, info.Latest)
	} else {
		msg, err = c.applyBinary(ctx, info.Latest)
	}
	if err != nil {
		return nil, err
	}

	res := &ApplyResult{Updated: true, Version: info.Latest, Message: msg}
	switch {
	case c.opts.Background && c.opts.Shutdown != nil && len(c.opts.StartArgs) > 0:
		if err := c.spawnRestart(); err != nil {
			res.Message += fmt.Sprintf("。自动重启失败（%v），请手动执行：omnigate stop && omnigate start", err)
		} else {
			c.afterApply = restartDaemon
			res.Restarting = true
			res.Message += "。服务正在重启，页面稍后自动刷新"
		}
	case c.opts.Supervised && c.opts.Restart != nil:
		// 开机自启托管的实例：替换已生效，非零退出即可让 systemd/launchd 拉起新二进制。
		c.afterApply = restartSupervised
		res.Restarting = true
		res.Message += "。服务正在重启，页面稍后自动刷新"
	default:
		res.Message += "。重启服务后生效（前台运行请 Ctrl+C 后重新启动）"
	}
	return res, nil
}

// applyBinary 下载当前平台的归档、校验 sha256 后原子替换可执行文件。
//
// 替换顺序：新文件先落到同目录的临时文件（保证跨设备 rename 不会失败），再把旧二进制
// 改名存为 .bak（失败时可回滚），最后 rename 上位——rename 在同一文件系统内是原子的，
// 运行中的进程继续持有旧 inode，不受影响。
func (c *Checker) applyBinary(ctx context.Context, tag string) (string, error) {
	if runtime.GOOS == "windows" {
		return "", errors.New("Windows 下无法原地替换正在运行的可执行文件：" + windowsHint())
	}
	if !platformSupported(runtime.GOOS, runtime.GOARCH) {
		return "", fmt.Errorf("当前平台 %s/%s 没有预编译包，请从 GitHub Releases 手动下载", runtime.GOOS, runtime.GOARCH)
	}
	exe := c.opts.ExecPath
	if exe == "" {
		return "", errors.New("无法定位当前可执行文件，请手动更新")
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}

	name := assetName(tag, runtime.GOOS, runtime.GOARCH)
	archivePrimary, archiveFallback := c.archiveURLs(tag)
	archive, err := c.fetchWithFallback(ctx, archivePrimary, archiveFallback, "安装包")
	if err != nil {
		return "", err
	}
	// 校验和只取官方源，失败即中止：镜像无法自证其哈希（见 checksumURL 注释）。
	checksums, err := c.getBytes(ctx, c.checksumURL(tag))
	if err != nil {
		return "", fmt.Errorf("校验和下载失败（需能访问官方源，可用 OMNIGATE_GH_PROXY 加速）：%w", err)
	}

	// fail closed：校验条目缺失或哈希不符都拒绝写入
	want := expectedChecksum(string(checksums), name)
	if want == "" {
		return "", fmt.Errorf("校验和文件里没有 %s 的条目，已拒绝更新", name)
	}
	sum := sha256.Sum256(archive)
	if got := hex.EncodeToString(sum[:]); got != want {
		return "", fmt.Errorf("安装包 sha256 与校验和不符（期望 %s，实际 %s），已拒绝更新", short(want), short(got))
	}

	bin, err := extractBinary(archive, binaryName(runtime.GOOS))
	if err != nil {
		return "", err
	}
	if len(bin) == 0 {
		return "", errors.New("安装包内的可执行文件为空，已拒绝更新")
	}

	tmp := fmt.Sprintf("%s.new-%d", exe, os.Getpid())
	sweepStaleTempFiles(exe)
	if err := writeFileSync(tmp, bin, 0o755); err != nil {
		return "", fmt.Errorf("写入 %s 失败（目录不可写？请用 sudo 或改用手动/npm 更新）：%w", tmp, err)
	}

	bak := exe + ".bak"
	_ = os.Remove(bak)
	backedUp := os.Rename(exe, bak) == nil
	if err := os.Rename(tmp, exe); err != nil {
		os.Remove(tmp)
		if backedUp {
			_ = os.Rename(bak, exe) // 回滚，尽量不把服务留在无二进制的状态
		}
		return "", fmt.Errorf("替换可执行文件失败：%w", err)
	}

	msg := fmt.Sprintf("已更新到 %s", normVersion(tag))
	if backedUp {
		msg += fmt.Sprintf("（旧版本备份在 %s）", bak)
	}
	return msg, nil
}

// writeFileSync 以指定权限写入并落盘，任一步失败都不留半成品。
//
// 先 fsync 再让调用方 rename 上位：否则断电后可能出现「改名已生效、内容还在页缓存」的
// 状态——换上去的二进制是空的。O_CREATE 的权限还会被 umask 削，所以显式再 chmod 一次，
// 免得装出个不可执行的 omnigate。
func writeFileSync(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return err
	}
	if err := os.Chmod(path, mode); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// sweepStaleTempFiles 清掉同目录里遗留的 *.new-* 半成品（进程被杀的残留）。
// 只清理 1 小时以上的：同一台机器上可能另有实例正在更新，按名字一概删除会打断它。
func sweepStaleTempFiles(exe string) {
	matches, err := filepath.Glob(exe + ".new-*")
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, m := range matches {
		info, err := os.Stat(m)
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(m)
	}
}

// applyNPM 走 npm 全局升级。npm 包装层把包版本号与 GitHub tag 对齐，因此 @latest 即可。
//
// 只在安装目录确实位于 node_modules 下时才调用；执行完会核对 npm 全局目录与当前运行位置
// 是否同一份——用 nvm 装包而守护进程用的是另一个 node 时，npm 会升级到别处而不报错，
// 那种"升级成功但版本没变"的假象必须显式提示。
func (c *Checker) applyNPM(ctx context.Context, tag string) (string, error) {
	npm, err := findNPM()
	if err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, npm, "install", "-g", npmPackage+"@latest").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("npm 升级失败：%v\n%s", err, tailLines(string(out), 20))
	}

	msg := fmt.Sprintf("已通过 npm 升级到 %s", normVersion(tag))
	if prefix, perr := npmGlobalPrefix(ctx, npm); perr == nil && prefix != "" && !sameInstall(prefix, c.opts.ExecPath) {
		msg += fmt.Sprintf("。注意：npm 全局目录为 %s，与当前运行位置（%s）不是同一份安装，实际生效的可能仍是旧版本",
			prefix, c.opts.ExecPath)
	}
	return msg, nil
}

// fetchWithFallback 依次尝试主源与备用源（GitHub ↔ R2 CDN）。
func (c *Checker) fetchWithFallback(ctx context.Context, primary, fallback, what string) ([]byte, error) {
	b, err := c.getBytes(ctx, primary)
	if err == nil {
		return b, nil
	}
	if fallback == "" || fallback == primary {
		return nil, fmt.Errorf("%s下载失败：%w", what, err)
	}
	b2, err2 := c.getBytes(ctx, fallback)
	if err2 != nil {
		return nil, fmt.Errorf("%s下载失败：主源 %v；备用源 %v", what, err, err2)
	}
	return b2, nil
}

func (c *Checker) getBytes(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "omnigate-updater/"+normVersion(c.opts.Version))

	// 归档几十 MB，必须用长超时的客户端；ctx（API 层的 5 分钟）仍是最终上限。
	resp, err := c.downloadClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s (%s)", resp.Status, url)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxArchiveBytes))
	if err != nil {
		return nil, err
	}
	return body, nil
}

// extractBinary 从 tar.gz 里取出指定文件名的可执行文件。归档不嵌套目录，
// 但仍按 basename 匹配，避免 goreleaser 布局变化时取错文件。
func extractBinary(archive []byte, want string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("安装包不是有效的 gzip：%w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取安装包失败：%w", err)
		}
		if hdr.Typeflag != tar.TypeReg || path.Base(hdr.Name) != want {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, maxBinaryBytes))
		if err != nil {
			return nil, fmt.Errorf("解压 %s 失败：%w", want, err)
		}
		return b, nil
	}
	return nil, fmt.Errorf("安装包里找不到 %s（归档布局可能已变化）", want)
}

// expectedChecksum 在 goreleaser 的 checksums 文本里找目标文件的哈希。
// 行格式为 "<sha256hex>  <filename>"，hash 与文件名之间可能有列对齐空格。
func expectedChecksum(text, fileName string) string {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[len(fields)-1] == fileName {
			return strings.ToLower(fields[0])
		}
	}
	return ""
}

// platformSupported 与 .goreleaser.yaml 的 goos/goarch 矩阵保持一致。
func platformSupported(goos, goarch string) bool {
	switch goos {
	case "linux", "darwin", "windows":
	default:
		return false
	}
	switch goarch {
	case "amd64", "arm64":
		return true
	}
	return false
}

// applySupport 判定当前环境能否一键更新，不能时给出可执行的替代方案。
func (c *Checker) applySupport(kind string) (bool, string) {
	if c.opts.ExecPath == "" {
		return false, "无法定位当前可执行文件，请手动更新"
	}
	if runtime.GOOS == "windows" {
		return false, windowsHint()
	}
	if kind == "npm" {
		return true, ""
	}
	if !platformSupported(runtime.GOOS, runtime.GOARCH) {
		return false, fmt.Sprintf("当前平台 %s/%s 没有预编译包，请从 GitHub Releases 手动下载", runtime.GOOS, runtime.GOARCH)
	}
	return true, ""
}

func windowsHint() string {
	return "请执行 npm install -g " + npmPackage + "@latest，或从 GitHub Releases 下载新版本覆盖安装"
}

// findNPM 定位 npm：优先 PATH，其次 nvm 与常见全局安装目录（守护进程的 PATH 可能不含它们）。
func findNPM() (string, error) {
	if p, err := exec.LookPath("npm"); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		"/usr/local/bin/npm",
		"/opt/homebrew/bin/npm",
		"/usr/bin/npm",
	}
	if home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "npm"))
		if matches, err := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "npm")); err == nil {
			candidates = append(candidates, matches...)
		}
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("未找到 npm，请手动执行：npm install -g %s@latest", npmPackage)
}

// npmGlobalPrefix 返回 npm 全局安装前缀（npm prefix -g）。
func npmGlobalPrefix(ctx context.Context, npm string) (string, error) {
	out, err := exec.CommandContext(ctx, npm, "prefix", "-g").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// sameInstall 判断 npm 全局目录与当前可执行文件是否属于同一份安装。
func sameInstall(prefix, execPath string) bool {
	if prefix == "" || execPath == "" {
		return true // 判不出来时不报警
	}
	norm := func(p string) string { return strings.ReplaceAll(p, `\`, "/") }
	p, e := norm(prefix), norm(execPath)
	if !strings.HasPrefix(e, strings.TrimSuffix(p, "/")+"/") {
		return false
	}
	return strings.Contains(e, "/node_modules/")
}

// spawnRestart 拉起重启助手：它以 --wait-pid 等待本进程退出，再按原参数重新 start。
// 必须是独立会话（Setpgid），否则随本进程所在进程组一起被信号带走。
func (c *Checker) spawnRestart() error {
	args := append([]string{}, c.opts.StartArgs...)
	args = append(args, "--wait-pid", strconv.Itoa(os.Getpid()))

	cmd := exec.Command(c.opts.ExecPath, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmd.SysProcAttr = detachedProcAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func short(hash string) string {
	if len(hash) <= 12 {
		return hash
	}
	return hash[:12]
}

// tailLines 取输出末尾若干行，用于把 npm 的报错带进提示里（完整日志在服务日志文件）。
func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
