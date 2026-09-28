package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/cloudomni/omnigate/internal/autostart"
	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/store"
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
	fmt.Println("用法: omnigate autostart <install|uninstall|status> [--db --db-driver --db-dsn --config --log --host --port]")
	fmt.Println()
	fmt.Println("  install     注册开机自启（幂等；未运行时尝试立即启动）")
	fmt.Println("  uninstall   移除开机自启注册（运行中的实例保持运行）")
	fmt.Println("  status      查看当前实例的自启注册状态")
	fmt.Println()
	fmt.Println("标志与 start 一致，用于选择目标实例；显式传入的 flag 会嵌入自启命令。")
}

func runAutostart(sub string) {
	appHome := appHomeDir()
	var (
		dbPath       string
		dbDriver     string
		dbDSN        string
		cfgPath      string
		logPath      string
		hostOverride string
		portOverride int
	)
	fs := flag.NewFlagSet("autostart", flag.ExitOnError)
	fs.StringVar(&dbPath, "db", filepath.Join(appHome, "omnigate.db"),
		"SQLite database file path (selects which instance)")
	fs.StringVar(&dbDriver, "db-driver", "",
		"database driver: sqlite|mysql|postgres (default: database.driver from config.yaml)")
	fs.StringVar(&dbDSN, "db-dsn", "",
		"database DSN for mysql/postgres (default: database.dsn from config.yaml)")
	fs.StringVar(&cfgPath, "config", filepath.Join(appHome, "config.yaml"),
		"bootstrap config file path")
	fs.StringVar(&logPath, "log", filepath.Join(appHome, "omnigate.log"),
		"log output path embedded into autostart command")
	fs.StringVar(&hostOverride, "host", "",
		"override server.host embedded into autostart command")
	fs.IntVar(&portOverride, "port", 0,
		"override server.port embedded into autostart command")
	_ = fs.Parse(os.Args[3:])

	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

	cfgPath = expandHome(cfgPath)
	// 本命令只读配置里的数据库目标与日志路径，不落盘：install/uninstall/status 都不该因为
	// 「查一眼状态」在用户主目录里生成 config.yaml 及其目录。
	ref, err := resolveDBRefOf(fs, cfgPath, dbPath, dbDriver, dbDSN)
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ %v\n", err)
		os.Exit(1)
	}

	boot, err := config.LoadBootstrapExisting(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ 加载配置失败: %v\n", err)
		os.Exit(1)
	}
	if !explicit["log"] && boot.Log.Path != "" {
		logPath = expandHome(boot.Log.Path)
	} else {
		logPath = expandHome(logPath)
	}
	// 流/关闭语义（stdout/stderr/off）不能作为文件路径写进注册。
	if isLogToken(logPath) {
		logPath = ""
	}

	if portOverride != 0 && (portOverride < 1 || portOverride > 65535) {
		fmt.Fprintf(os.Stderr, "✗ invalid --port %d (want 1-65535)\n", portOverride)
		os.Exit(1)
	}

	// 与 API 通道共用同一构造：ExecStart 里始终带上本实例的数据库目标与 config/log 绝对路径，
	// 避免自启进程在不同工作目录下打开另一个数据库、跑成另一个实例。
	cmd, err := autostart.NewCommand(autostart.Params{
		Anchor:  ref.anchor(),
		DBPath:  ref.Path,
		DSN:     ref.DSN,
		CfgPath: cfgPath,
		LogPath: logPath,
		Host:    hostOverride,
		Port:    portOverride,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ %v\n", err)
		os.Exit(1)
	}
	if ref.Driver != store.DriverSQLite {
		fmt.Println("  提示: 远程数据库实例的自启注册只带 --config，请确保 database.dsn 写在配置文件里")
	}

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
		fmt.Println("  运行中的实例保持运行")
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
