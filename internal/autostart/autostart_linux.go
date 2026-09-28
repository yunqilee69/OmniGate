//go:build linux

package autostart

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
)

func unitDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "systemd", "user")
}

func unitPath(name string) string {
	return filepath.Join(unitDir(), name+".service")
}

func systemdEscape(arg string) string {
	if !strings.ContainsAny(arg, " \t\"\\") {
		return arg
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(arg) + `"`
}

func systemdUnitContent(c Command) string {
	parts := make([]string, len(c.Argv))
	for i, a := range c.Argv {
		parts[i] = systemdEscape(a)
	}
	return `[Unit]
Description=OmniGate AI Gateway
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=` + strings.Join(parts, " ") + `
Restart=on-failure
RestartSec=3
# 标记本进程由 systemd 托管：更新后以非零码退出即可让上面的 Restart 策略拉起新二进制；
# 与已有实例撞 PID 时则按「无事可做」退出（0），不会被 Restart 反复重拉。
Environment=` + SupervisedEnv + `=systemd

[Install]
WantedBy=default.target
`
}

func runUserSystemctl(args ...string) error {
	cmd := exec.Command("systemctl", append([]string{"--user"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("systemctl --user %s: %s", strings.Join(args, " "), msg)
	}
	return nil
}

func systemctlOutput(args ...string) (string, error) {
	cmd := exec.Command("systemctl", append([]string{"--user"}, args...)...)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func tryEnableLinger() {
	name := os.Getenv("USER")
	if u, err := user.Current(); err == nil && u.Username != "" {
		name = u.Username
	}
	if name == "" {
		return
	}
	out, err := exec.Command("loginctl", "enable-linger", name).CombinedOutput()
	if err != nil {
		slog.Info("如需未登录即启动：sudo loginctl enable-linger $USER",
			"err", err, "output", strings.TrimSpace(string(out)))
	}
}

// Install 写 systemd 用户单元并 enable；未运行时 start。幂等。
func Install(c Command) error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return fmt.Errorf("当前环境无 systemd 用户会话，无法安装用户级自启")
	}
	dir := unitDir()
	if dir == "" {
		return fmt.Errorf("无法解析用户主目录")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create systemd user dir: %w", err)
	}
	if err := os.WriteFile(unitPath(c.Name), []byte(systemdUnitContent(c)), 0o644); err != nil {
		return fmt.Errorf("write unit file: %w", err)
	}
	if err := runUserSystemctl("daemon-reload"); err != nil {
		return err
	}
	if err := runUserSystemctl("enable", c.Name+".service"); err != nil {
		return err
	}
	active, _ := systemctlOutput("is-active", c.Name+".service")
	if active != "active" {
		if err := runUserSystemctl("start", c.Name+".service"); err != nil {
			return err
		}
	}
	tryEnableLinger()
	return nil
}

// Uninstall 停用并删除用户单元，不加 --now，保持当前实例运行。幂等。
func Uninstall(name string) error {
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = runUserSystemctl("disable", name+".service")
	}
	if err := os.Remove(unitPath(name)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove unit file: %w", err)
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = runUserSystemctl("daemon-reload")
	}
	return nil
}

// State 查询 systemd 用户单元注册/启用/运行状态。
func State(name string) Info {
	info := Info{Manager: "systemd user"}
	_, err := os.Stat(unitPath(name))
	info.Installed = err == nil

	if _, lookErr := exec.LookPath("systemctl"); lookErr != nil {
		if !info.Installed {
			info.Detail = "未安装"
			return info
		}
		info.Detail = "已安装（systemd user）· 状态未知"
		return info
	}

	if enabled, err := systemctlOutput("is-enabled", name+".service"); err == nil {
		info.Enabled = enabled == "enabled"
	}
	if active, err := systemctlOutput("is-active", name+".service"); err == nil {
		info.Running = active == "active"
	}

	switch {
	case !info.Installed:
		info.Detail = "未安装"
	case info.Enabled && info.Running:
		info.Detail = "已启用（systemd user）· 运行中"
	case info.Enabled:
		info.Detail = "已启用（systemd user）"
	default:
		info.Detail = "已安装（systemd user）"
	}
	return info
}

// Installed 注册是否存在 + 状态横幅文案。
func Installed(dbPath string) (bool, string) {
	info := State(InstanceName(dbPath))
	if !info.Installed {
		return false, "未安装"
	}
	if info.Enabled {
		return true, "已启用（systemd user）"
	}
	return true, "已安装（systemd user）"
}
