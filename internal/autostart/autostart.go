// Package autostart 管理用户级开机自启注册（CLI 与管理 API 共用）。
package autostart

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const defaultInstance = "omnigate"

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
	Argv []string // [exe, "start", "--foreground", 显式flag...]；Windows 无 --foreground
}

// InstanceName 实例名：默认 db → "omnigate"；自定义 → "omnigate-" + sha256(db 绝对路径) 前 8 位十六进制。
func InstanceName(dbPath string) string {
	abs := absPath(dbPath)
	if def := defaultDBPath(); def != "" && abs == def {
		return defaultInstance
	}
	return defaultInstance + "-" + hashSuffix(abs)
}

func defaultDBPath() string {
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

// hashSuffix db 非默认时的哈希后缀（前 8 位十六进制），InstanceName 与 Windows 值名共用。
func hashSuffix(dbPath string) string {
	sum := sha256.Sum256([]byte(absPath(dbPath)))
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

// CurrentCommand 当前运行实例（API 与无显式 flag 的 CLI 用）。
//
// exe=os.Executable()（/proc/self/exe 已解析符号链接，npm shim → vendor 真实二进制）。
// exe 落在 go run 的临时目录（TempDir 下 go-build）→ 报错提示先安装到固定路径。
func CurrentCommand(dbPath string) (Command, error) {
	exe, err := os.Executable()
	if err != nil {
		return Command{}, fmt.Errorf("resolve executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if isGoRunExe(exe) {
		return Command{}, fmt.Errorf("请先安装二进制（npm install -g 或 go build 到固定路径）再配置自启")
	}
	return Command{
		Name: InstanceName(dbPath),
		Argv: BuildArgv(exe, runtime.GOOS != "windows", nil),
	}, nil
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
