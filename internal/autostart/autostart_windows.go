//go:build windows

package autostart

import (
	"fmt"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

func runValueName(name string) string {
	if name == defaultInstance {
		return "OmniGate"
	}
	return "OmniGate-" + strings.TrimPrefix(name, defaultInstance+"-")
}

func joinWindowsArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if strings.ContainsAny(a, " \t") {
			parts[i] = `"` + a + `"`
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}

func openRunKey() (registry.Key, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return 0, fmt.Errorf("打开注册表 Run 键失败: %w；可手动执行: reg add HKCU\\Software\\Microsoft\\Windows\\CurrentVersion\\Run /v OmniGate /d \"\\\"<exe>\\\" start\" /f", err)
	}
	return k, nil
}

// Install 写入 HKCU Run 键。下次登录生效，无法即时启动。
func Install(c Command) error {
	k, err := openRunKey()
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.SetStringValue(runValueName(c.Name), joinWindowsArgv(c.Argv)); err != nil {
		return fmt.Errorf("写入注册表 Run 值失败: %w", err)
	}
	return nil
}

// Uninstall 删除 HKCU Run 值（不存在忽略）。不停当前运行实例。
func Uninstall(name string) error {
	k, err := openRunKey()
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(runValueName(name)); err != nil && err != registry.ErrNotExist {
		return fmt.Errorf("删除注册表 Run 值失败: %w", err)
	}
	return nil
}

// State 查询 Run 值是否存在。注册表无法查询运行态，Running 恒为 false。
func State(name string) Info {
	info := Info{Manager: "Windows Run key"}
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		info.Detail = "未安装"
		return info
	}
	defer k.Close()
	_, _, err = k.GetStringValue(runValueName(name))
	info.Installed = err == nil
	info.Enabled = info.Installed
	if info.Installed {
		info.Detail = "已安装（登录启动）；下次登录自动启动，立即启动请运行 omnigate start"
	} else {
		info.Detail = "未安装"
	}
	return info
}

// Installed 注册是否存在 + 状态横幅文案。
func Installed(dbPath string) (bool, string) {
	info := State(InstanceName(dbPath))
	if !info.Installed {
		return false, "未安装"
	}
	return true, "已安装（登录启动）"
}
