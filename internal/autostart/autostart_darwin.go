//go:build darwin

package autostart

import (
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func launchdLabel(name string) string {
	return "com.cloudomni." + name
}

func plistDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "LaunchAgents")
}

func plistPath(name string) string {
	return filepath.Join(plistDir(), launchdLabel(name)+".plist")
}

func guiTarget(name string) string {
	return "gui/" + strconv.Itoa(os.Getuid()) + "/" + launchdLabel(name)
}

func launchdPlistContent(c Command) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key><string>`)
	_ = xml.EscapeText(&b, []byte(launchdLabel(c.Name)))
	b.WriteString(`</string>
    <key>ProgramArguments</key>
    <array>
`)
	for _, arg := range c.Argv {
		b.WriteString("        <string>")
		_ = xml.EscapeText(&b, []byte(arg))
		b.WriteString("</string>\n")
	}
	b.WriteString(`    </array>
    <key>RunAtLoad</key><true/>
    <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
    <key>ProcessType</key><string>Background</string>
    <key>EnvironmentVariables</key>
    <dict>
        <key>` + SupervisedEnv + `</key><string>launchd</string>
    </dict>
</dict>
</plist>
`)
	return b.String()
}

func runLaunchctl(args ...string) (string, error) {
	cmd := exec.Command("launchctl", args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Install 写 LaunchAgent plist 并 bootstrap/kickstart。幂等。
func Install(c Command) error {
	dir := plistDir()
	if dir == "" {
		return fmt.Errorf("无法解析用户主目录")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create LaunchAgents dir: %w", err)
	}
	path := plistPath(c.Name)
	if err := os.WriteFile(path, []byte(launchdPlistContent(c)), 0o644); err != nil {
		return fmt.Errorf("write plist: %w", err)
	}
	target := guiTarget(c.Name)
	if _, err := runLaunchctl("print", target); err == nil {
		if out, err := runLaunchctl("kickstart", target); err != nil {
			return fmt.Errorf("launchctl kickstart: %s", nonempty(out, err.Error()))
		}
		return nil
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	if out, err := runLaunchctl("bootstrap", domain, path); err != nil {
		return fmt.Errorf("launchctl bootstrap: %s", nonempty(out, err.Error()))
	}
	return nil
}

func nonempty(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// Uninstall 停用（disable）并删除 plist，刻意不 bootout。
//
// launchd 的 bootout 会立刻终止该 label 下的进程，而在服务里点「关闭自启」时，那个进程正是
// 当前应答请求的进程——响应还没写完就被自己杀掉，前端只看到网络错误，状态也无从刷新。
// disable 写入 launchd 的持久禁用记录（下次登录不再加载），当前实例保持运行，与 Linux 侧
// 语义一致（删除单元也不 --now）。代价是作业仍留在本次登录的 launchd 里，直到注销。
func Uninstall(name string) error {
	_, _ = runLaunchctl("disable", guiTarget(name))
	if err := os.Remove(plistPath(name)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove plist: %w", err)
	}
	return nil
}

// State 查询 plist 是否存在以及 launchd 是否已加载。
func State(name string) Info {
	info := Info{Manager: "launchd"}
	_, err := os.Stat(plistPath(name))
	info.Installed = err == nil

	// plist 是「下次登录是否会被加载」的唯一依据：uninstall 只 disable 不 bootout，
	// 作业仍留在本次登录的 launchd 里（print 成功），但 plist 已删——不能据此报「已启用」。
	out, printErr := runLaunchctl("print", guiTarget(name))
	if printErr == nil && info.Installed {
		info.Enabled = true
		info.Running = strings.Contains(out, "state = running")
	}

	switch {
	case !info.Installed:
		info.Detail = "未安装"
	case info.Enabled && info.Running:
		info.Detail = "已启用（launchd）· 运行中"
	case info.Enabled:
		info.Detail = "已启用（launchd）"
	default:
		info.Detail = "已安装（launchd）"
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
		return true, "已启用（launchd）"
	}
	return true, "已安装（launchd）"
}
