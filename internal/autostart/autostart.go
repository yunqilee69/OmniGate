// Package autostart 管理用户级开机自启注册（CLI 与管理 API 共用）。
package autostart

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const defaultInstance = "omnigate"

// SupervisedEnv 是写入自启注册的环境变量名。管理器拉起的进程据此知道自己是托管的：
// 更新后可以以非零码退出交给管理器重启，且与已有实例的 PID 互斥时按「无事可做」退出
// （退出码 0）而不是失败退出——后者会让 Restart=on-failure / KeepAlive 每几秒重拉一次。
const SupervisedEnv = "OMNIGATE_SUPERVISED"

// Info 自启状态汇总（API 与 CLI 共用，JSON 字段即 wire 契约）。
type Info struct {
	Installed bool   `json:"installed"` // 注册存在
	Enabled   bool   `json:"enabled"`   // 管理器已启用（systemd enabled / launchd 已加载 / Windows 注册值存在=Installed）
	Running   bool   `json:"running"`   // 实例进程运行中（管理器查询，失败回退 false）
	Manager   string `json:"manager"`   // "systemd user" | "launchd" | "Windows Run key" | ""（不支持平台）
	Detail    string `json:"detail"`    // 人类可读汇总，如 "已启用（systemd user）· 运行中"
}

// Command 一次自启注册的完整信息。
type Command struct {
	Name string   // 实例名（InstanceName 结果）
	Argv []string // [exe, "start", "--foreground", 实例参数...]；Windows 无 --foreground
}

// Params 描述一次注册要嵌入的实例参数。路径由调用方给出（CLI 的 flag，或运行中实例的
// 真实生效路径），本包一律转成绝对路径再写入——systemd/launchd/Windows Run 的启动工作
// 目录各不相同（$HOME / / / System32），相对路径会在开机时解析到别处，打开另一个数据库。
type Params struct {
	Exe string // 可执行文件；空则取 os.Executable()
	// Anchor 数据库目标的实例标识（见 store.Anchor）：SQLite 为数据库文件绝对路径，
	// 远程库为不含凭据的 driver://地址。决定实例名；为空时退化为按 DBPath 推导。
	Anchor string
	// DBPath 仅 SQLite 用：作为 --db 写入注册，让开机进程打开同一个数据库文件。
	DBPath string
	// DSN 非空表示目标是远程数据库。连接串**不会**写进注册（见 NewCommand），
	// 只用来把实例名与本地文件实例区分开。
	DSN     string
	CfgPath string // 启动层配置文件
	LogPath string // 日志文件（仅接受真实文件路径，stdout/stderr/off 等流语义请留空）
	Host    string // 仅在显式覆盖 config.yaml 时非空
	Port    int    // 仅在显式覆盖 config.yaml 时非零
}

// InstanceName 实例名：默认数据库 → "omnigate"；其他目标 → "omnigate-" + sha256(标识) 前 8 位十六进制。
//
// 标识即「一个数据库 = 一个实例」（见 store.Anchor）。文件路径先绝对化再哈希：同一份
// config.yaml 在不同工作目录下起出来的进程必须是同一个实例名。远程库的标识形如
// driver://host:port/db，本来就与工作目录无关，绝不能再拼上 cwd，否则换个目录运行
// 就会算出另一个实例名、认不出已注册的自启项。
func InstanceName(anchor string) string {
	key := anchor
	if key != "" && !strings.Contains(key, "://") {
		key = absPath(key)
	}
	if key == "" || key == defaultAnchor() {
		return defaultInstance
	}
	return defaultInstance + "-" + hashSuffix(key)
}

func defaultAnchor() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return absPath(filepath.Join(home, ".omnigate", "omnigate.db"))
}

func absPath(p string) string {
	if p == "" {
		return p
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return filepath.Clean(abs)
}

// hashSuffix 非默认目标的哈希后缀（前 8 位十六进制），InstanceName 与 Windows 值名共用。
// 入参必须已经归一（InstanceName 负责），否则同一目标会算出不同实例名。
func hashSuffix(anchor string) string {
	sum := sha256.Sum256([]byte(anchor))
	return hex.EncodeToString(sum[:])[:8]
}

// BuildArgv 组装启动命令：[exe, "start"] + ("--foreground" 当 foreground 为真) + extra。
func BuildArgv(exe string, foreground bool, extra []string) []string {
	argv := []string{exe, "start"}
	if foreground {
		argv = append(argv, "--foreground")
	}
	if len(extra) > 0 {
		argv = append(argv, extra...)
	}
	return argv
}

// NewCommand 组装一次注册所需的自启命令。API 与 CLI 共用，保证两条通道产出的 ExecStart
// 完全一致：可执行文件 + start + 实例参数，路径一律绝对化。
//
// 远程数据库只嵌 --config，不嵌连接串：systemd unit / launchd plist / Windows 注册表值
// 都是明文文件，把数据库口令写进去等于把它摊在磁盘上。代价是这类实例必须把
// database.dsn 落在 config.yaml 里（不能只用命令行或环境变量给），否则返回错误说明原因。
func NewCommand(p Params) (Command, error) {
	exe, err := resolveExe(p.Exe)
	if err != nil {
		return Command{}, err
	}
	anchor := p.Anchor
	if anchor == "" {
		anchor = p.DBPath
	}

	extra := make([]string, 0, 10)
	if p.DSN != "" {
		if p.CfgPath == "" {
			return Command{}, fmt.Errorf("远程数据库实例的开机自启需要把 database.dsn 写进启动层配置文件（--config）：连接串不能嵌进自启注册")
		}
	} else if p.DBPath != "" {
		extra = append(extra, "--db", absPath(p.DBPath))
	}
	if p.CfgPath != "" {
		extra = append(extra, "--config", absPath(p.CfgPath))
	}
	if p.LogPath != "" {
		extra = append(extra, "--log", absPath(p.LogPath))
	}
	if p.Host != "" {
		extra = append(extra, "--host", p.Host)
	}
	if p.Port != 0 {
		extra = append(extra, "--port", strconv.Itoa(p.Port))
	}
	return Command{
		Name: InstanceName(anchor),
		Argv: BuildArgv(exe, runtime.GOOS != "windows", extra),
	}, nil
}

// resolveExe 解析并规范化可执行文件路径：/proc/self/exe 已解析符号链接，npm shim →
// vendor 真实二进制；go run 的临时目录会被拒绝（那个路径重启后不存在）。
func resolveExe(exe string) (string, error) {
	if exe == "" {
		p, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("resolve executable: %w", err)
		}
		exe = p
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if isGoRunExe(exe) {
		return "", fmt.Errorf("请先安装二进制（npm install -g 或 go build 到固定路径）再配置自启")
	}
	return exe, nil
}

func isGoRunExe(exe string) bool {
	tmp, err := filepath.Abs(os.TempDir())
	if err != nil {
		tmp = os.TempDir()
	}
	abs := absPath(exe)
	tmp = filepath.Clean(tmp)
	sep := string(filepath.Separator)
	if abs != tmp && !strings.HasPrefix(abs, tmp+sep) {
		return false
	}
	return strings.Contains(abs, string(filepath.Separator)+"go-build")
}
