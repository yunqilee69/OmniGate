package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/cloudomni/omnigate/internal/autostart"
	"github.com/cloudomni/omnigate/internal/config"
)

func autostartMain() {
	if len(os.Args) < 3 {
		printAutostartUsage()
		os.Exit(1)
	}
	sub := os.Args[2]
	switch sub {
	case "install", "uninstall", "status":
		runAutostart(sub)
	case "-h", "--help", "help":
		printAutostartUsage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n", sub)
		printAutostartUsage()
		os.Exit(1)
	}
}

func printAutostartUsage() {
	fmt.Println("用法: omnigate autostart <install|uninstall|status> [--db --config --log --host --port]")
	fmt.Println()
	fmt.Println("  install     注册开机自启（幂等；未运行时尝试立即启动）")
	fmt.Println("  uninstall   移除开机自启注册（运行中的实例保持运行；macOS launchd bootout 会停进程）")
	fmt.Println("  status      查看当前实例的自启注册状态")
	fmt.Println()
	fmt.Println("标志与 start 一致，用于选择目标实例；显式传入的 flag 会嵌入自启命令。")
}

func runAutostart(sub string) {
	appHome := appHomeDir()
	var (
		dbPath       string
		cfgPath      string
		portOverride int
	)
	fs := flag.NewFlagSet("autostart", flag.ExitOnError)
	fs.StringVar(&dbPath, "db", filepath.Join(appHome, "omnigate.db"),
		"SQLite database file path (selects which instance)")
	fs.StringVar(&cfgPath, "config", filepath.Join(appHome, "config.yaml"),
		"bootstrap config file path")
	fs.String("log", filepath.Join(appHome, "omnigate.log"),
		"log output path embedded into autostart command when explicit")
	fs.String("host", "",
		"override server.host embedded into autostart command when explicit")
	fs.IntVar(&portOverride, "port", 0,
		"override server.port embedded into autostart command when explicit")
	_ = fs.Parse(os.Args[3:])

	var extra []string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "db":
			extra = append(extra, "--db", f.Value.String())
		case "config":
			extra = append(extra, "--config", f.Value.String())
		case "log":
			extra = append(extra, "--log", f.Value.String())
		case "host":
			extra = append(extra, "--host", f.Value.String())
		case "port":
			extra = append(extra, "--port", f.Value.String())
		}
	})

	boot, err := config.LoadBootstrap(expandHome(cfgPath))
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ 加载配置失败: %v\n", err)
		os.Exit(1)
	}
	dbExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "db" {
			dbExplicit = true
		}
	})
	if !dbExplicit && boot.Database.Path != "" {
		dbPath = expandHome(boot.Database.Path)
	} else {
		dbPath = expandHome(dbPath)
	}

	if portOverride != 0 && (portOverride < 1 || portOverride > 65535) {
		fmt.Fprintf(os.Stderr, "✗ invalid --port %d (want 1-65535)\n", portOverride)
		os.Exit(1)
	}

	cmd, err := autostart.CurrentCommand(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ %v\n", err)
		os.Exit(1)
	}
	cmd.Argv = autostart.BuildArgv(cmd.Argv[0], runtime.GOOS != "windows", extra)

	switch sub {
	case "install":
		if err := autostart.Install(cmd); err != nil {
			fmt.Fprintf(os.Stderr, "✗ 安装开机自启失败: %v\n", err)
			os.Exit(1)
		}
		info := autostart.State(cmd.Name)
		fmt.Printf("✓ 已安装开机自启\n")
		printAutostartState(cmd.Name, info)
		if runtime.GOOS == "windows" {
			fmt.Println("  提示: 已注册，下次登录自动启动；立即启动请运行 omnigate start")
		}
	case "uninstall":
		if err := autostart.Uninstall(cmd.Name); err != nil {
			fmt.Fprintf(os.Stderr, "✗ 卸载开机自启失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("✓ 已移除开机自启注册")
		if runtime.GOOS == "darwin" {
			fmt.Println("  注意: macOS launchd bootout 会停止当前运行实例")
		} else {
			fmt.Println("  运行中的实例保持运行")
		}
	case "status":
		printAutostartState(cmd.Name, autostart.State(cmd.Name))
	}
}

func printAutostartState(name string, info autostart.Info) {
	fmt.Printf("  实例名: %s\n", name)
	fmt.Printf("  安装:   %s\n", yesNo(info.Installed))
	fmt.Printf("  启用:   %s\n", yesNo(info.Enabled))
	fmt.Printf("  运行:   %s\n", yesNo(info.Running))
	mgr := info.Manager
	if mgr == "" {
		mgr = "-"
	}
	fmt.Printf("  管理器: %s\n", mgr)
	if info.Detail != "" {
		fmt.Printf("  详情:   %s\n", info.Detail)
	}
}

func yesNo(v bool) string {
	if v {
		return "是"
	}
	return "否"
}
