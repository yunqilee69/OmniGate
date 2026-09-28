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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// buildArchive 造一个与 goreleaser 布局一致的 tar.gz：可执行文件在归档根，不嵌套目录。
func buildArchive(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range entries {
		hdr := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write header: %v", err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatalf("write body: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

// releaseServer 提供归档与校验和下载，可注入篡改的归档或错误的校验和。
type releaseServer struct {
	tag     string
	binary  []byte
	archive []byte
	tamper  bool // 归档被篡改（校验和仍按原始内容）
	badSum  bool // 校验和与归档不符
	noEntry bool // 校验和文件里没有目标平台的条目
	delay   time.Duration
	srv     *httptest.Server
}

func newReleaseServer(t *testing.T, r *releaseServer) *httptest.Server {
	t.Helper()
	asset := assetName(r.tag, runtime.GOOS, runtime.GOARCH)
	sums := checksumName(r.tag)
	real := buildArchive(t, map[string][]byte{binaryName(runtime.GOOS): r.binary})
	r.archive = real
	realSum := sha256.Sum256(real)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/"+asset):
			if r.delay > 0 {
				time.Sleep(r.delay)
			}
			body := r.archive
			if r.tamper {
				body = append(append([]byte{}, body...), 0x00)
			}
			_, _ = w.Write(body)
		case strings.HasSuffix(req.URL.Path, "/"+sums):
			var line string
			switch {
			case r.badSum:
				line = strings.Repeat("0", 64) + "  " + asset
			case r.noEntry:
				line = hex.EncodeToString(realSum[:]) + "  omnigate-" + normVersion(r.tag) + "-plan9-mips.tar.gz"
			default:
				line = hex.EncodeToString(realSum[:]) + "  " + asset
			}
			// 第二行是干扰项，验解析按文件名取条目而不是取第一行/最后一行。它用的是
			// 发布矩阵之外的平台：写成 darwin-arm64 的话，在 darwin/arm64 上跑测试时
			// 干扰项自己就变成了目标条目，noEntry 场景会退化成「哈希不符」。
			fmt.Fprintf(w, "%s\n%s  omnigate-%s-freebsd-riscv64.tar.gz\n", line, strings.Repeat("a", 64), normVersion(r.tag))
		default:
			http.NotFound(w, req)
		}
	})
	srv := httptest.NewServer(mux)
	r.srv = srv
	t.Cleanup(srv.Close)
	return srv
}

// waitFor 轮询等待条件成立，超时则失败。
func waitFor(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(msg)
}

// fakeInstall 在临时目录里放一个假的「已安装」可执行文件。
func fakeInstall(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "omnigate")
	if err := os.WriteFile(exe, []byte(content), 0o755); err != nil {
		t.Fatalf("seed binary: %v", err)
	}
	return exe
}

// newApplyChecker 组装一个指向假发布源的 Checker，并禁用测试机上的镜像类环境变量。
func newApplyChecker(t *testing.T, exe string, tag string) (*Checker, *releaseServer, *fakeGitHub, *httptest.Server) {
	t.Helper()
	t.Setenv("OMNIGATE_GH_PROXY", "")
	t.Setenv("OMNIGATE_USE_CDN", "")

	gh := &fakeGitHub{tag: tag}
	ghSrv := newFakeGitHub(t, gh)
	rel := &releaseServer{tag: tag, binary: []byte("NEW-BINARY-CONTENT")}
	relSrv := newReleaseServer(t, rel)

	c := New(Options{Version: "0.7.2", ExecPath: exe, GitHubBase: relSrv.URL, CDNBase: relSrv.URL + "/cdn", APIBase: ghSrv.URL})
	return c, rel, gh, relSrv
}

func TestApplyBinaryReplacesExecutable(t *testing.T) {

	if runtime.GOOS == "windows" {
		// Windows 刻意不提供一键更新（运行中的 exe 不可替换，见 applySupport），
		// 以下断言的是 rename 上位/权限位语义，在 Windows 上必失败。
		t.Skip("apply 语义测试不适用于 windows")
	}

	exe := fakeInstall(t, "OLD-BINARY")
	c, _, _, _ := newApplyChecker(t, exe, "v0.7.3")

	res, err := c.Apply(context.Background())
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Updated || res.Version != "v0.7.3" {
		t.Errorf("result = %+v", res)
	}
	if res.Restarting {
		t.Error("Restarting = true without Background mode")
	}
	if !strings.Contains(res.Message, "重启") {
		t.Errorf("message should tell the user to restart: %q", res.Message)
	}

	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read replaced binary: %v", err)
	}
	if string(got) != "NEW-BINARY-CONTENT" {
		t.Errorf("binary not replaced: %q", got)
	}
	st, err := os.Stat(exe)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if st.Mode().Perm()&0o100 == 0 {
		t.Errorf("replaced binary lost the executable bit: %v", st.Mode())
	}

	bak, err := os.ReadFile(exe + ".bak")
	if err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if string(bak) != "OLD-BINARY" {
		t.Errorf("backup content = %q, want the old binary", bak)
	}
	if !strings.Contains(res.Message, ".bak") {
		t.Errorf("message should mention the backup: %q", res.Message)
	}
	if leaked, _ := filepath.Glob(exe + ".new-*"); len(leaked) != 0 {
		t.Errorf("temp files left behind: %v", leaked)
	}
}

func TestApplyRejectsTamperedArchive(t *testing.T) {

	if runtime.GOOS == "windows" {
		// Windows 刻意不提供一键更新（运行中的 exe 不可替换，见 applySupport），
		// 以下断言的是 rename 上位/权限位语义，在 Windows 上必失败。
		t.Skip("apply 语义测试不适用于 windows")
	}

	exe := fakeInstall(t, "OLD-BINARY")
	c, rel, _, _ := newApplyChecker(t, exe, "v0.7.3")
	rel.tamper = true

	_, err := c.Apply(context.Background())
	if err == nil {
		t.Fatal("tampered archive must be rejected")
	}
	if !strings.Contains(err.Error(), "sha256") {
		t.Errorf("error should name the checksum mismatch: %v", err)
	}
	assertUntouched(t, exe)
}

func TestApplyRejectsMissingChecksumEntry(t *testing.T) {

	if runtime.GOOS == "windows" {
		// Windows 刻意不提供一键更新（运行中的 exe 不可替换，见 applySupport），
		// 以下断言的是 rename 上位/权限位语义，在 Windows 上必失败。
		t.Skip("apply 语义测试不适用于 windows")
	}

	exe := fakeInstall(t, "OLD-BINARY")
	c, rel, _, _ := newApplyChecker(t, exe, "v0.7.3")
	rel.noEntry = true

	_, err := c.Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "没有") {
		t.Fatalf("missing checksum entry must abort: %v", err)
	}
	assertUntouched(t, exe)
}

func TestApplyDownloadFailureKeepsBinary(t *testing.T) {

	if runtime.GOOS == "windows" {
		// Windows 刻意不提供一键更新（运行中的 exe 不可替换，见 applySupport），
		// 以下断言的是 rename 上位/权限位语义，在 Windows 上必失败。
		t.Skip("apply 语义测试不适用于 windows")
	}

	exe := fakeInstall(t, "OLD-BINARY")
	c, rel, _, _ := newApplyChecker(t, exe, "v0.7.3")
	rel.srv.Close() // 主源与备用源同时失效

	_, err := c.Apply(context.Background())
	if err == nil {
		t.Fatal("expected download failure")
	}
	if !strings.Contains(err.Error(), "下载失败") {
		t.Errorf("error = %v", err)
	}
	assertUntouched(t, exe)
}

func TestApplyNoUpdate(t *testing.T) {
	exe := fakeInstall(t, "OLD-BINARY")
	c, _, _, _ := newApplyChecker(t, exe, "v0.7.2") // 与当前版本一致

	_, err := c.Apply(context.Background())
	if !errors.Is(err, ErrNoUpdate) {
		t.Fatalf("err = %v, want ErrNoUpdate", err)
	}
	assertUntouched(t, exe)
}

func TestApplyUnsupportedPlatformIsNotOffered(t *testing.T) {
	exe := fakeInstall(t, "OLD-BINARY")
	c, _, _, _ := newApplyChecker(t, exe, "v0.7.3")
	c.opts.ExecPath = "" // 定位不到可执行文件

	info := c.Info(context.Background(), false)
	if info.CanApply {
		t.Error("CanApply = true without an exec path")
	}
	if info.ApplyHint == "" {
		t.Error("ApplyHint should explain the alternative")
	}
	if _, err := c.Apply(context.Background()); err == nil {
		t.Fatal("Apply must fail when one-click update is unsupported")
	}
}

// 后台守护进程模式下，更新成功后要拉起重启助手（--wait-pid 指向自己）并标记 Restarting。
func TestApplySpawnRestartInBackground(t *testing.T) {

	if runtime.GOOS == "windows" {
		// Windows 刻意不提供一键更新（运行中的 exe 不可替换，见 applySupport），
		// 以下断言的是 rename 上位/权限位语义，在 Windows 上必失败。
		t.Skip("apply 语义测试不适用于 windows")
	}

	t.Setenv("OMNIGATE_GH_PROXY", "")
	t.Setenv("OMNIGATE_USE_CDN", "")

	// 用一个 shell 脚本冒充新二进制：它会把自己的参数写到文件里，便于断言。
	dir := t.TempDir()
	script := filepath.Join(dir, "omnigate")
	argsFile := filepath.Join(dir, "args.txt")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	// 让归档里装的就是这个脚本
	gh := &fakeGitHub{tag: "v0.7.3"}
	ghSrv := newFakeGitHub(t, gh)
	rel := &releaseServer{tag: "v0.7.3", binary: []byte(body)}
	relSrv := newReleaseServer(t, rel)

	shutdown := make(chan struct{}, 1)
	c2 := New(Options{
		Version:    "0.7.2",
		ExecPath:   script,
		Background: true,
		StartArgs:  []string{"start", "--db", "/tmp/x.db"},
		Shutdown:   func() { shutdown <- struct{}{} },
		GitHubBase: relSrv.URL, CDNBase: relSrv.URL + "/cdn", APIBase: ghSrv.URL,
	})

	res, err := c2.Apply(context.Background())
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Restarting {
		t.Fatalf("Restarting = false, message: %q", res.Message)
	}

	waitFor(t, func() bool {
		b, err := os.ReadFile(argsFile)
		return err == nil && strings.Contains(string(b), "--wait-pid")
	}, "restart helper did not run with --wait-pid")

	args, _ := os.ReadFile(argsFile)
	if !strings.Contains(string(args), "--db\n/tmp/x.db") {
		t.Errorf("start args not forwarded: %q", args)
	}
	if !strings.Contains(string(args), fmt.Sprintf("--wait-pid\n%d", os.Getpid())) {
		t.Errorf("--wait-pid should point at this process: %q", args)
	}

	// AfterResponse 触发优雅退出钩子（由 API 层在响应写出后调用）
	c2.AfterResponse()
	select {
	case <-shutdown:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown hook not called")
	}
}

// 自启管理器托管（--foreground）时不该拉重启助手：更新成功后标记 Restarting，
// AfterResponse 调用 Restart 钩子（main 里以非零码退出，由 systemd/launchd 拉起新二进制）。
func TestApplySupervisedRestart(t *testing.T) {

	if runtime.GOOS == "windows" {
		// Windows 刻意不提供一键更新（运行中的 exe 不可替换，见 applySupport），
		// 以下断言的是 rename 上位/权限位语义，在 Windows 上必失败。
		t.Skip("apply 语义测试不适用于 windows")
	}

	exe := fakeInstall(t, "OLD-BINARY")
	c, _, _, _ := newApplyChecker(t, exe, "v0.7.3")

	restarted := make(chan struct{}, 1)
	c.opts.Supervised = true
	c.opts.Restart = func() { restarted <- struct{}{} }

	if !c.autoRestart() {
		t.Error("托管的更新应当可以自动重启")
	}
	res, err := c.Apply(context.Background())
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Restarting {
		t.Fatalf("Restarting = false, message: %q", res.Message)
	}
	c.AfterResponse()
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("supervised restart hook not called")
	}
}

// 并发点两次「一键更新」：Apply 内部串行化，最终文件必须是完整的新二进制。
func TestApplyConcurrentCallsStayConsistent(t *testing.T) {

	if runtime.GOOS == "windows" {
		// Windows 刻意不提供一键更新（运行中的 exe 不可替换，见 applySupport），
		// 以下断言的是 rename 上位/权限位语义，在 Windows 上必失败。
		t.Skip("apply 语义测试不适用于 windows")
	}

	exe := fakeInstall(t, "OLD-BINARY")
	c, rel, _, _ := newApplyChecker(t, exe, "v0.7.3")
	rel.delay = 150 * time.Millisecond // 拉长下载，让两次调用真正重叠

	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := c.Apply(context.Background())
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil && !errors.Is(err, ErrNoUpdate) {
			t.Errorf("concurrent Apply: %v", err)
		}
	}

	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "NEW-BINARY-CONTENT" {
		t.Errorf("binary corrupted by concurrent applies: %q", got)
	}
	if leaked, _ := filepath.Glob(exe + ".new-*"); len(leaked) != 0 {
		t.Errorf("temp files left behind: %v", leaked)
	}
}

func TestExtractBinary(t *testing.T) {
	archive := buildArchive(t, map[string][]byte{
		"LICENSE":   []byte("MIT"),
		"omnigate":  []byte("BINARY"),
		"README.md": []byte("readme"),
	})
	got, err := extractBinary(archive, "omnigate")
	if err != nil {
		t.Fatalf("extractBinary: %v", err)
	}
	if string(got) != "BINARY" {
		t.Errorf("extracted %q", got)
	}

	if _, err := extractBinary(archive, "omnigate.exe"); err == nil {
		t.Error("missing entry must be an error")
	}
	if _, err := extractBinary([]byte("not gzip"), "omnigate"); err == nil {
		t.Error("invalid gzip must be an error")
	}

	// 嵌套目录里的同名文件也要能取到（布局变化时的兜底）
	nested := buildArchive(t, map[string][]byte{"dist/omnigate": []byte("NESTED")})
	if got, err := extractBinary(nested, "omnigate"); err != nil || string(got) != "NESTED" {
		t.Errorf("nested extract = %q, %v", got, err)
	}
}

func assertUntouched(t *testing.T, exe string) {
	t.Helper()
	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read binary: %v", err)
	}
	if string(got) != "OLD-BINARY" {
		t.Errorf("binary was modified on failure: %q", got)
	}
	if _, err := os.Stat(exe + ".bak"); !os.IsNotExist(err) {
		t.Error("no backup should be created when the update fails")
	}
}

// TestWriteFileSyncCleansUpOnFailure 写盘失败不能留半成品：更新会在可执行文件同目录
// 落 *.new-<pid>（同目录才能 rename 原子替换），中途失败留下一个像二进制的残骸，
// 用户下次看到会以为是可用的新版本。
func TestWriteFileSyncCleansUpOnFailure(t *testing.T) {
	dir := t.TempDir()
	// 目标是目录：OpenFile 会失败，不该有心跳残留
	target := filepath.Join(dir, "as-dir")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFileSync(target, []byte("x"), 0o755); err == nil {
		t.Error("写入目录应当报错")
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("已存在的目录不应被删除: %v", err)
	}
}

// TestWriteFileSyncWritesAndSyncs 正常路径：内容、权限都对。
func TestWriteFileSyncWritesAndSyncs(t *testing.T) {

	if runtime.GOOS == "windows" {
		// Windows 刻意不提供一键更新（运行中的 exe 不可替换，见 applySupport），
		// 以下断言的是 rename 上位/权限位语义，在 Windows 上必失败。
		t.Skip("apply 语义测试不适用于 windows")
	}

	path := filepath.Join(t.TempDir(), "omnigate.new-1")
	if err := writeFileSync(path, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "binary" {
		t.Errorf("内容 = %q, want binary", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("权限 = %v, want 0755（umask 不该削掉可执行位）", info.Mode().Perm())
	}
}

// TestSweepStaleTempFiles 只清陈旧残骸：可能另有实例正在更新，正在写的临时文件不能碰。
func TestSweepStaleTempFiles(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "omnigate")
	stale := exe + ".new-999999"
	fresh := exe + ".new-" + fmt.Sprint(os.Getpid())
	other := filepath.Join(dir, "omnigate.bak")
	for _, p := range []string{stale, fresh, other} {
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	sweepStaleTempFiles(exe)

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("陈旧临时文件应被清除: %v", err)
	}
	for _, p := range []string{fresh, other} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s 不该被删: %v", filepath.Base(p), err)
		}
	}
}
