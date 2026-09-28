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

// systemdEscape 把参数转成可写进 ExecStart 的形式。两层问题要分开处理：
//   - 分词：含空格/制表符/引号/反斜杠的参数必须整体加引号，引号与反斜杠再自行转义；
//   - systemd 自身语法：% 是说明符前缀（%i/%h…）、$ 触发变量展开，二者在引号内同样生效，
//     字面量只能翻倍写。漏掉这层，路径里带 % 或 $ 的实例会让 ExecStart 解析成别的东西——
//     单元能加载，但开机起不来。
func systemdEscape(arg string) string {
	s := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(arg)
	if strings.ContainsAny(s, " \t\"\\") {
		return `"` + s + `"`
	}
	return s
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
func Installed(anchor string) (bool, string) {
	info := State(InstanceName(anchor))
	if !info.Installed {
		return false, "未安装"
	}
	if info.Enabled {
		return true, "已启用（systemd user）"
	}
	return true, "已安装（systemd user）"
}
