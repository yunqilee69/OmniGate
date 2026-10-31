// Command omnigate 是 OpenAI 兼容的 AI 网关入口。
//
// 默认把所有运行时数据(数据库、启动层配置、运行日志)集中到 ~/.omnigate/ 下,
// 首次运行无配置时自动初始化该目录与默认 config.yaml,用户无需手工准备。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cloudomni/omnigate/internal/api"
	"github.com/cloudomni/omnigate/internal/autostart"
	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/notify"
	"github.com/cloudomni/omnigate/internal/proxy"
	"github.com/cloudomni/omnigate/internal/recovery"
	"github.com/cloudomni/omnigate/internal/store"
	"github.com/cloudomni/omnigate/internal/update"
)

// 以下变量由 goreleaser 在构建时通过 -ldflags -X 注入。
// 本地 `go build` 时为占位值。
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

// appDirName 是用户主目录下集中管理 OmniGate 数据/配置/日志的目录名。
const appDirName = ".omnigate"

// expandHome 把路径开头的 ~ 展开为用户主目录(~user/... 不支持,原样返回)。
func expandHome(p string) string {
	if p == "" || p[0] != '~' {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	if p[1] == '/' || p[1] == filepath.Separator {
		return filepath.Join(home, p[2:])
	}
	return p
}

// appHomeDir 返回 ~/.omnigate 绝对路径;获取不到主目录时回落到当前目录下 .omnigate。
func appHomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", appDirName)
	}
	return filepath.Join(home, appDirName)
}

// isLogToken 判定 --log 参数是否走流/关闭语义(而非文件路径)。
func isLogToken(s string) bool {
	switch s {
	case "stdout", "stderr", "off", "-":
		return true
	}
	return false
}

// setupLogger 配置全局 slog 输出。
//
//   - "stdout"        → 仅 stdout(给开发/前台)
//   - "stderr" / ""   → 仅 stderr
//   - "off" / "-"     → 全部丢弃
//   - 其他路径        → stderr + 文件(终端可见且持久化)
//
// 返回的 io.Closer 是文件句柄(若有),由 main 在退出时 Close。
func setupLogger(logPath string) (io.Closer, error) {
	var w io.Writer
	var file io.Closer

	switch logPath {
	case "stdout":
		w = os.Stdout
	case "", "stderr":
		w = os.Stderr
	case "off", "-":
		w = io.Discard
	default:
		if dir := filepath.Dir(logPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create log dir %s: %w", dir, err)
			}
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, fmt.Errorf("open log file %s: %w", logPath, err)
		}
		file = f
		w = io.MultiWriter(os.Stderr, f)
	}

	slog.SetDefault(slog.New(slog.NewTextHandler(w, nil)))
	return file, nil
}

func main() {
	// 解析子命令
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "start":
			startCommand()
			return
		case "stop":
			stopCommand()
			return
		case "restart":
			restartCommand()
			return
		case "status":
			statusCommand()
			return
		case "update":
			updateCommand()
			return
		case "autostart":
			autostartMain()
			return
		case "help", "-h", "--help":
			printHelp()
			return
		case "-version", "--version":
			fmt.Printf("omnigate %s (commit %s, built %s)\n", version, commit, date)
			return
		}
	}

	// 无子命令时默认为 start
	startCommand()
}

func printHelp() {
	fmt.Println("OmniGate - OpenAI 兼容的 AI 网关")
	fmt.Printf("版本: %s\n\n", version)
	fmt.Println("用法:")
	fmt.Println("  omnigate [command] [flags]")
	fmt.Println()
	fmt.Println("可用命令:")
	fmt.Println("  start        启动服务（默认后台模式）")
	fmt.Println("  stop         停止运行中的服务")
	fmt.Println("  restart      重启服务（先停止再用相同参数启动）")
	fmt.Println("  status       查看服务状态")
	fmt.Println("  update       检查并更新到最新版本")
	fmt.Println("  autostart    安装/卸载/查看开机自启 (install | uninstall | status)")
	fmt.Println("  help         显示帮助信息")
	fmt.Println()
	fmt.Println("start 命令标志:")
	fmt.Println("  --db <path>         数据库文件路径 (默认: ~/.omnigate/omnigate.db)")
	fmt.Println("  --config <path>     配置文件路径 (默认: ~/.omnigate/config.yaml)")
	fmt.Println("  --log <path>        日志输出 (默认: ~/.omnigate/omnigate.log)")
	fmt.Println("  --host <addr>       监听地址 (覆盖 config.yaml server.host)")
	fmt.Println("  --port <n>          监听端口 (覆盖 config.yaml server.port)")
	fmt.Println("  --foreground        前台运行模式")
	fmt.Println("  --version           显示版本信息")
	fmt.Println()
	fmt.Println("update 命令标志:")
	fmt.Println("  --check             只检查是否有新版本，不下载安装")
	fmt.Println()
	fmt.Println("stop/status 命令标志:")
	fmt.Println("  --db <path>         目标实例的数据库路径 (PID 文件与其同目录)")
	fmt.Println("restart 标志: --db --config --log --host --port --foreground（其余同 start）")
	fmt.Println("autostart 标志: --db --config --log --host --port (选择目标实例)")
	fmt.Println()
	fmt.Println("示例:")
	fmt.Println("  omnigate              # 后台启动服务")
	fmt.Println("  omnigate start        # 后台启动服务")
	fmt.Println("  omnigate start --foreground  # 前台启动服务")
	fmt.Println("  omnigate stop         # 停止服务")
	fmt.Println("  omnigate restart      # 重启服务")
	fmt.Println("  omnigate status       # 查看状态")
}

// dbRef 本次启动要连接的数据库目标。
type dbRef struct {
	Driver string // sqlite | mysql | postgres
	Path   string // SQLite 数据库文件路径；远程库为空
	DSN    string // MySQL/Postgres 连接串；SQLite 为空
}

// anchor 实例标识：一个数据库即一个实例。SQLite 为数据库文件绝对路径，
// 远程库为不含凭据的 driver://地址（见 store.Anchor）。
func (r dbRef) anchor() string { return store.Anchor(r.Driver, r.Path, r.DSN) }

// storeConfig 映射为 store 的打开参数（含初始化 SQL 与连接池）。
func (r dbRef) storeConfig(boot config.Bootstrap) store.Config {
	files := make([]string, 0, len(boot.Database.InitSQL))
	for _, p := range boot.Database.InitSQL {
		if p = expandHome(strings.TrimSpace(p)); p != "" {
			files = append(files, p)
		}
	}
	return store.Config{
		Driver:          r.Driver,
		Path:            r.Path,
		DSN:             r.DSN,
		InitSQLFiles:    files,
		InitSQLInline:   boot.Database.InitSQLInline,
		MaxOpenConns:    boot.Database.MaxOpenConns,
		MaxIdleConns:    boot.Database.MaxIdleConns,
		ConnMaxLifetime: time.Duration(boot.Database.ConnMaxLifetimeS) * time.Second,
	}
}

// pidFilePath 把 PID 文件与实例一一对应：一个数据库即一个实例。
//
// SQLite 放数据库同目录（沿用既有行为，开发实例 ./data/ 与用户实例 ~/.omnigate/ 因此可同时运行）；
// 远程库没有自己的目录，统一放 ~/.omnigate/ 并用实例名区分不同目标。
func (r dbRef) pidFilePath() string {
	if r.Driver == store.DriverSQLite {
		dir := filepath.Dir(r.Path)
		if dir == "" || dir == "." {
			return "omnigate.pid"
		}
		return filepath.Join(dir, "omnigate.pid")
	}
	return filepath.Join(appHomeDir(), autostart.InstanceName(r.anchor())+".pid")
}

func writePidFile(pid int, ref dbRef) error {
	// 目录可能尚不存在（--db 指向新目录，或进程在 store.Open 建目录之前写 PID），
	// 不先建目录会静默失败：服务照常起来，但 stop/restart 找不到 PID 文件。
	path := ref.pidFilePath()
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, []byte(strconv.Itoa(pid)), 0o644)
}

func readPidFile(ref dbRef) (int, error) {
	data, err := os.ReadFile(ref.pidFilePath())
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(data)))
}

func removePidFile(ref dbRef) error {
	return os.Remove(ref.pidFilePath())
}

// dbOverride 命令行显式给出的数据库目标覆盖项。字段各自独立：只写 --db 就只覆盖 SQLite 路径，
// 只写 --db-driver 就只换驱动、连接串仍取配置文件里的值。
type dbOverride struct {
	path, driver, dsn          string
	hasPath, hasDriver, hasDSN bool
}

// resolveDBRef 按 CLI 显式覆盖 > 环境变量 > config.yaml > 默认值解析数据库目标。
// 环境变量已在 config 解析阶段叠加进 boot，这里只需在其上应用 CLI 覆盖。
func resolveDBRef(boot config.Bootstrap, ov dbOverride) (dbRef, error) {
	ref := dbRef{Driver: boot.DBDriver(), Path: boot.Database.Path, DSN: boot.Database.DSN}
	// --db 是「按文件选实例」的写法，语义上等同于显式指定 SQLite。
	if ov.hasPath {
		ref.Driver, ref.Path, ref.DSN = store.DriverSQLite, expandHome(ov.path), ""
	}
	if ov.hasDriver {
		driver, err := store.NormalizeDriver(ov.driver)
		if err != nil {
			return dbRef{}, err
		}
		ref.Driver = driver
	}
	if ov.hasDSN {
		ref.DSN = ov.dsn
	}
	if ref.Driver == store.DriverSQLite {
		if ref.Path == "" {
			ref.Path = filepath.Join(appHomeDir(), "omnigate.db")
		}
		ref.Path, ref.DSN = expandHome(ref.Path), ""
	} else {
		ref.Path = ""
		if ref.DSN == "" {
			return dbRef{}, fmt.Errorf("database.driver=%s 需要 database.dsn（或 --db-dsn）", ref.Driver)
		}
	}
	return ref, nil
}

// dbFlags 给子命令注册数据库目标相关的 flag，三个子命令（stop/status/start）与 autostart 共用。
func dbFlags(fs *flag.FlagSet) (dbPath, dbDriver, dbDSN *string) {
	dbPath = fs.String("db", filepath.Join(appHomeDir(), "omnigate.db"),
		"SQLite database file path (selects which instance)")
	dbDriver = fs.String("db-driver", "",
		"database driver: sqlite|mysql|postgres (default: database.driver from config.yaml)")
	dbDSN = fs.String("db-dsn", "",
		"database DSN for mysql/postgres (default: database.dsn from config.yaml)")
	return dbPath, dbDriver, dbDSN
}

// dbOverrideOf 从已解析的 flag 里挑出显式传入的那些（未传入的保持配置文件取值）。
func dbOverrideOf(fs *flag.FlagSet, dbPath, dbDriver, dbDSN string) dbOverride {
	var ov dbOverride
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "db":
			ov.path, ov.hasPath = dbPath, true
		case "db-driver":
			ov.driver, ov.hasDriver = dbDriver, true
		case "db-dsn":
			ov.dsn, ov.hasDSN = dbDSN, true
		}
	})
	return ov
}

// resolveDBRefOf 读启动层配置（只探测、不落盘）再应用 CLI 覆盖。stop/status/autostart 用它：
// 这三个子命令只定位实例，不该顺手在用户主目录里写下 config.yaml 及其目录。
func resolveDBRefOf(fs *flag.FlagSet, cfgPath, dbPath, dbDriver, dbDSN string) (dbRef, error) {
	boot, err := config.LoadBootstrapExisting(cfgPath)
	if err != nil {
		return dbRef{}, err
	}
	return resolveDBRef(boot, dbOverrideOf(fs, dbPath, dbDriver, dbDSN))
}

// resolveDBRefArgs 与 resolveDBRefOf 同义，但数据来自 restart 原样转发的参数。
// restart 不能拿 flag 包解析目标实例：其余参数要一字不改地交给 start，遇到未知标志会直接报错退出，
// 所以只能手工扫 --name value / --name=value。
func resolveDBRefArgs(args []string) (dbRef, error) {
	cfgPath := filepath.Join(appHomeDir(), "config.yaml")
	if v, ok := flagValue(args, "config"); ok {
		cfgPath = expandHome(v)
	}
	// LoadBootstrapExisting：配置文件真的不存在时 start 会自己生成，重启不该顺手写一份。
	boot, err := config.LoadBootstrapExisting(cfgPath)
	if err != nil {
		return dbRef{}, err
	}
	var ov dbOverride
	if v, ok := flagValue(args, "db"); ok {
		ov.path, ov.hasPath = v, true
	}
	if v, ok := flagValue(args, "db-driver"); ok {
		ov.driver, ov.hasDriver = v, true
	}
	if v, ok := flagValue(args, "db-dsn"); ok {
		ov.dsn, ov.hasDSN = v, true
	}
	return resolveDBRef(boot, ov)
}

// resolveListen 决定实际绑定地址：--host / --port 分别覆盖 config.yaml 对应字段。
func resolveListen(boot config.Bootstrap, hostOverride string, portOverride int) string {
	if hostOverride != "" {
		boot.Server.Host = hostOverride
	}
	if portOverride != 0 {
		boot.Server.Port = portOverride
	}
	return boot.Listen()
}

// listenFromConfig 给尚未持有 Bootstrap 的命令（status）解析绑定地址。
// 配置读失败时回退默认 127.0.0.1:17777，避免横幅缺地址。
func listenFromConfig(cfgPath, hostOverride string, portOverride int) string {
	boot, err := config.LoadBootstrap(expandHome(cfgPath))
	if err != nil {
		boot.Server.Host = "127.0.0.1"
		boot.Server.Port = 17777
	}
	return resolveListen(boot, hostOverride, portOverride)
}

// manageURL 把绑定地址转成浏览器可打开的管理台 URL。
// 0.0.0.0 / :: 等通配绑定由 DisplayURL 换成 127.0.0.1，不等于实际监听地址。
func manageURL(listen string) string {
	return config.DisplayURL(listen) + "/manage"
}

func stopCommand() {
	fs := flag.NewFlagSet("stop", flag.ExitOnError)
	dbPath, dbDriver, dbDSN := dbFlags(fs)
	cfgPath := fs.String("config", filepath.Join(appHomeDir(), "config.yaml"),
		"bootstrap config file path (resolves the target instance when --db is not given)")
	fs.Parse(os.Args[2:])

	ref, err := resolveDBRefOf(fs, expandHome(*cfgPath), *dbPath, *dbDriver, *dbDSN)
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ %v\n", err)
		os.Exit(1)
	}

	pid, err := readPidFile(ref)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Println("✗ 服务未运行（找不到PID文件）")
		} else {
			fmt.Printf("✗ 读取PID文件失败: %v\n", err)
		}
		os.Exit(1)
	}

	if !isProcessRunning(pid) {
		fmt.Printf("✗ 进程 %d 不存在，清理PID文件\n", pid)
		removePidFile(ref)
		os.Exit(1)
	}

	fmt.Printf("正在停止服务 (PID: %d)...\n", pid)
	if err := terminateProcess(pid); err != nil {
		fmt.Printf("✗ 停止进程失败: %v\n", err)
		os.Exit(1)
	}

	// 等待进程退出（最多5秒）
	for range 50 {
		time.Sleep(100 * time.Millisecond)
		if !isProcessRunning(pid) {
			removePidFile(ref)
			fmt.Println("✓ 服务已停止")
			return
		}
	}
	fmt.Printf("✗ 进程 %d 在 5s 内未退出\n", pid)
	os.Exit(1)
}

// flagValue 从原样转发的参数里扫描 --name value / --name=value 两种写法。
// restart 只用它取 --db/--config 定位目标实例：其余参数要一字不改地交给 start，
// 所以不能拿 flag 包解析（未知标志会直接报错退出），只能手工扫。
func flagValue(args []string, name string) (string, bool) {
	flagName := "--" + name
	prefix := flagName + "="
	for i, a := range args {
		switch {
		case a == flagName && i+1 < len(args):
			return args[i+1], true
		case strings.HasPrefix(a, prefix):
			return strings.TrimPrefix(a, prefix), true
		}
	}
	return "", false
}

// restartCommand 一键关闭并重新启动：先优雅终止目标实例（若在运行），再以相同参数拉起新实例。
//
// 重启不自己轮询端口释放，而是把旧 PID 交给 start 的 --wait-pid 助手——那条路径正是自更新
// 重启在走的：等旧进程退出、再多等 300ms 确保端口真正释放。否则 stop 刚返回就 start，
// 新进程会撞上 bind: address already in use。
func restartCommand() {
	// 参数整体转发给 start（含 --foreground/--host/--port 等），故只从中挑出定位实例所需的几个。
	// 定位必须跟着 config.yaml 走，否则「数据库目标写在 config.yaml 里」的实例会因找不到 PID
	// 文件而漏停，新进程反而在 start 的检查里报「服务已在运行」。
	args := os.Args[2:]
	ref, err := resolveDBRefArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ %v\n", err)
		os.Exit(1)
	}

	oldPID := 0
	if pid, err := readPidFile(ref); err == nil {
		if isProcessRunning(pid) {
			fmt.Printf("正在停止服务 (PID: %d)...\n", pid)
			// 进程可能恰好在检查与发信号之间自己退出（重启撞上正常关停），这时信号返回
			// ESRCH，但目标已达成，不该判失败。
			if err := terminateProcess(pid); err != nil && isProcessRunning(pid) {
				fmt.Fprintf(os.Stderr, "✗ 停止进程失败: %v\n", err)
				os.Exit(1)
			}
			oldPID = pid
		} else {
			// PID 文件残留但进程早已不在，清掉再启动，免得 start 的检查读到一个死 PID
			removePidFile(ref)
		}
	} else {
		fmt.Println("服务未运行，直接启动")
	}

	startArgs := append([]string{"start"}, args...)
	if oldPID > 0 {
		startArgs = append(startArgs, "--wait-pid", strconv.Itoa(oldPID))
	}

	// 标准输出接回当前终端：后台模式下 start 父进程打印启动横幅后即退出（此时已重新后台化），
	// --foreground 则与 start 一样常驻等待。两种情况都等子进程结束，顺带回收它。
	cmd := exec.Command(os.Args[0], startArgs...)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "✗ 启动服务失败: %v\n", err)
		os.Exit(1)
	}
	if err := cmd.Wait(); err != nil {
		os.Exit(1)
	}
}

// waitForExit 轮询等待指定进程退出，供自更新重启助手使用：旧进程必须先释放端口。
func waitForExit(pid int, timeout time.Duration) error {
	if pid <= 0 || pid == os.Getpid() {
		return nil
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isProcessRunning(pid) {
			// 进程退出与端口释放之间有窗口，稍等再绑定，避免 bind: address already in use
			time.Sleep(300 * time.Millisecond)
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("等待进程 %d 退出超时（%s）", pid, timeout)
}

// appendLog 直接向日志文件追加一行。重启助手的 stdout/stderr 是关闭的，
// 它自己的诊断信息只能落到日志文件里，否则"重启失败"会静默无声。
func appendLog(logPath, msg string) {
	if logPath == "" || isLogToken(logPath) {
		return
	}
	f, err := os.OpenFile(expandHome(logPath), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s [omnigate] %s\n", time.Now().Format(time.RFC3339), msg)
}

// restartArgs 复刻本次启动的参数，供自更新重启助手复用（可执行文件路径由 update 包补上）。
//
// 远程库一律靠 --config 复现目标：连接串会进子进程的命令行（`ps` 可见），能不写就不写。
// 但 CLI 显式给的 --db-driver/--db-dsn 不能丢——那种情况下配置文件里并没有目标。
// 日志走流/关闭语义（--log stdout|off）时故意不带 --log：后台子进程的 stdout 是关的，
// 沿用会让重启后的服务彻底没有日志，改为回落到 config.yaml / 默认日志文件。
func restartArgs(ref dbRef, cfgPath, logPath, hostOverride string, portOverride int, ov dbOverride) []string {
	args := []string{"start", "--config", cfgPath}
	if ref.Driver == store.DriverSQLite {
		args = append(args, "--db", ref.Path)
	} else {
		if ov.hasDriver {
			args = append(args, "--db-driver", ref.Driver)
		}
		if ov.hasDSN {
			args = append(args, "--db-dsn", ref.DSN)
		}
	}
	if !isLogToken(logPath) {
		args = append(args, "--log", logPath)
	}
	if hostOverride != "" {
		args = append(args, "--host", hostOverride)
	}
	if portOverride != 0 {
		args = append(args, "--port", strconv.Itoa(portOverride))
	}
	return args
}

// exitCodeRestart 是自启托管进程「请管理器重启我」的退出码。非零即可触发
// systemd 的 Restart=on-failure 与 launchd 的 KeepAlive(SuccessfulExit=false)。
const exitCodeRestart = 3

// restartUnderSupervisor 让开机自启管理器用新二进制重启本服务。原地替换已完成，
// 只需结束自己：os.Exit 不跑 defer，先手动清掉 PID 文件，避免残留误导下一轮启动检查。
func restartUnderSupervisor(ref dbRef) {
	_ = removePidFile(ref)
	os.Exit(exitCodeRestart)
}

// autostartLogPath 决定日志路径是否写进自启注册：流/关闭语义（stdout/stderr/off）不能当
// 文件路径用，返回空串表示不嵌入 --log。
func autostartLogPath(logPath string) string {
	if isLogToken(logPath) {
		return ""
	}
	return logPath
}

// updateCommand 检查并安装最新版本。CLI 不自带重启：前台/手动启动的实例由用户自行
// 重启，后台守护进程则可以从管理台一键更新（这时才会自动重启）。
func updateCommand() {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	checkOnly := fs.Bool("check", false, "仅检查是否有新版本，不下载安装")
	fs.Parse(os.Args[2:])

	exePath, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ 无法定位当前可执行文件: %v\n", err)
		os.Exit(1)
	}
	chk := update.New(update.Options{Version: version, Commit: commit, BuildDate: date, ExecPath: exePath})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if *checkOnly {
		info := chk.Info(ctx, true)
		printVersionInfo(info)
		if info.Latest == "" {
			fmt.Fprintf(os.Stderr, "✗ 检查更新失败: %s\n", info.Error)
			os.Exit(1)
		}
		if info.UpdateAvailable {
			fmt.Println("\n  运行 'omnigate update' 升级到最新版本")
		} else if info.CanApply {
			// dev / 不可解析的本地版本：比较不出"谁更新"，但有可安装的目标版本
			fmt.Printf("\n  当前为开发构建（%s），运行 'omnigate update' 安装最新发布版\n", info.Current)
		} else {
			fmt.Println("\n✓ 已是最新版本")
		}
		return
	}

	fmt.Printf("当前版本 %s，正在检查更新…\n", version)
	res, err := chk.Apply(ctx)
	switch {
	case errors.Is(err, update.ErrNoUpdate):
		printVersionInfo(chk.Info(ctx, false)) // 命中缓存，不再触网
		fmt.Println("\n✓ 已是最新版本")
		return
	case err != nil:
		fmt.Fprintf(os.Stderr, "✗ 更新失败: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("✓ %s\n", res.Message)
	fmt.Println("  重启服务以生效: omnigate restart")
}

func printVersionInfo(info update.Info) {
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Printf("  当前版本: %s\n", info.Current)
	if info.Latest != "" {
		fmt.Printf("  最新版本: %s\n", info.Latest)
	}
	if info.PublishedAt != "" {
		fmt.Printf("  发布时间: %s\n", info.PublishedAt)
	}
	if info.ReleaseURL != "" {
		fmt.Printf("  发布页:   %s\n", info.ReleaseURL)
	}
	if info.Error != "" {
		fmt.Printf("  检查失败: %s\n", info.Error)
	}
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
}

func statusCommand() {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	dbPath, dbDriver, dbDSN := dbFlags(fs)
	cfgPath := fs.String("config", filepath.Join(appHomeDir(), "config.yaml"),
		"bootstrap config file path (resolves the target instance when --db is not given)")
	fs.Parse(os.Args[2:])

	ref, err := resolveDBRefOf(fs, expandHome(*cfgPath), *dbPath, *dbDriver, *dbDSN)
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ %v\n", err)
		os.Exit(1)
	}

	pid, err := readPidFile(ref)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Println("状态: 未运行")
		} else {
			fmt.Printf("状态: 未知 (读取PID失败: %v)\n", err)
		}
		os.Exit(1)
	}

	if isProcessRunning(pid) {
		listen := listenFromConfig(expandHome(*cfgPath), "", 0)
		fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
		fmt.Printf("  OmniGate %s\n", version)
		fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
		fmt.Println("  状态: 运行中 ✓")
		fmt.Printf("  PID: %d\n", pid)
		fmt.Printf("  监听地址: %s\n", listen)
		fmt.Printf("  管理台: %s\n", manageURL(listen))
		fmt.Printf("  数据库: %s\n", dbDescription(ref))
		_, desc := autostart.Installed(ref.anchor())
		fmt.Printf("  开机自启: %s\n", desc)
		fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	} else {
		fmt.Println("状态: 未运行 (PID文件存在但进程不存在)")
		removePidFile(ref)
		os.Exit(1)
	}
}

// dbDescription 状态横幅里的数据库目标展示：SQLite 给文件路径，远程库给不含凭据的地址。
func dbDescription(ref dbRef) string {
	if ref.Driver == store.DriverSQLite {
		return ref.Path
	}
	return ref.anchor()
}

func startCommand() {
	appHome := appHomeDir()

	var (
		dbPath       string
		dbDriver     string
		dbDSN        string
		cfgPath      string
		logPath      string
		hostOverride string
		portOverride int
		showVersion  bool
		foreground   bool
		isChild      bool
		waitPid      int
	)

	fs := flag.NewFlagSet("start", flag.ExitOnError)
	fs.StringVar(&dbPath, "db", filepath.Join(appHome, "omnigate.db"),
		"SQLite database file path (default: ~/.omnigate/omnigate.db)")
	fs.StringVar(&dbDriver, "db-driver", "",
		"database driver: sqlite|mysql|postgres (default: database.driver from config.yaml)")
	fs.StringVar(&dbDSN, "db-dsn", "",
		"database DSN for mysql/postgres (default: database.dsn from config.yaml)")
	fs.StringVar(&cfgPath, "config", filepath.Join(appHome, "config.yaml"),
		"bootstrap config file path (auto-initialized with defaults on first run)")
	fs.StringVar(&logPath, "log", filepath.Join(appHome, "omnigate.log"),
		"log output: file path (default ~/.omnigate/omnigate.log) | stdout | stderr | off")
	fs.StringVar(&hostOverride, "host", "",
		"override server.host from config.yaml (highest priority)")
	fs.IntVar(&portOverride, "port", 0,
		"override server.port from config.yaml (highest priority)")
	fs.BoolVar(&showVersion, "version", false,
		"print version and exit")
	fs.BoolVar(&foreground, "foreground", false,
		"run in foreground mode with verbose logging (default: false, background mode)")
	fs.BoolVar(&isChild, "child", false,
		"internal flag: marks this process as background child (do not use manually)")
	fs.IntVar(&waitPid, "wait-pid", 0,
		"internal flag: wait for this PID to exit before starting (used by self-update restart)")

	// 跳过 "start" 子命令解析标志
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "start" {
		args = args[1:]
	}
	fs.Parse(args)

	// 由开机自启管理器（systemd/launchd）拉起时，其单元会注入本环境变量（见 internal/autostart）。
	// 托管的 --foreground 进程语义与手动前台不同：更新后可以非零退出让管理器重启。
	supervised := os.Getenv(autostart.SupervisedEnv) != ""

	// 检测 --log 是否显式指定（决定 config.yaml / 环境变量能否回退覆盖）
	logExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "log" {
			logExplicit = true
		}
	})

	if showVersion {
		fmt.Printf("omnigate %s (commit %s, built %s)\n", version, commit, date)
		return
	}
	if portOverride != 0 && (portOverride < 1 || portOverride > 65535) {
		fmt.Fprintf(os.Stderr, "invalid --port %d (want 1-65535)\n", portOverride)
		os.Exit(1)
	}

	// PID 文件跟随数据库目标：先按 CLI > 环境变量 > config.yaml 解析生效的目标，
	// 使开发实例与用户实例、以及连不同库的多个入口可同时运行且互不干扰。
	boot, err := config.LoadBootstrap(expandHome(cfgPath))
	if err != nil {
		fmt.Fprintf(os.Stderr, "load bootstrap config failed: %v\n", err)
		os.Exit(1)
	}
	ov := dbOverrideOf(fs, dbPath, dbDriver, dbDSN)
	ref, err := resolveDBRef(boot, ov)
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ %v\n", err)
		os.Exit(1)
	}
	listen := resolveListen(boot, hostOverride, portOverride)

	// 自更新重启助手：先等旧进程退出，再走正常启动流程（它已释放端口，PID 文件可能还在，
	// 但里面的 PID 已不在运行，下面的"已在运行"检查会放行）。--child 是助手随后派生出的
	// 真正守护进程，它会原样继承本参数，那时旧进程早已退出，无需也不该再等一遍。
	if waitPid > 0 && !isChild {
		if err := waitForExit(waitPid, 60*time.Second); err != nil {
			appendLog(logPath, "restart helper: "+err.Error())
			fmt.Fprintf(os.Stderr, "✗ %v\n", err)
			os.Exit(1)
		}
		appendLog(logPath, fmt.Sprintf("restart helper: 旧进程 %d 已退出，重新启动服务", waitPid))
	}

	// 检查是否已有实例运行
	if !isChild {
		if pid, err := readPidFile(ref); err == nil && isProcessRunning(pid) {
			// 自启管理器（systemd/launchd）托管的进程撞上已有实例时，这是「无事可做」而非
			// 失败：退出码必须为 0，否则 Restart=on-failure / KeepAlive 会每几秒重拉一次，
			// 与在服务运行中点「开启自启」形成重启风暴。手动启动仍按错误退出（脚本据此判断）。
			if supervised {
				fmt.Printf("已有实例在运行 (PID: %d)，本次由开机自启管理器拉起的进程直接退出\n", pid)
				fmt.Println("  开机自启已注册，当前实例继续服务；下次登录/重启由管理器接管")
				os.Exit(0)
			}
			fmt.Printf("✗ 服务已在运行 (PID: %d)\n", pid)
			fmt.Printf("  监听地址: %s\n", listen)
			fmt.Printf("  管理台: %s\n", manageURL(listen))
			fmt.Println("  使用 'omnigate status' 查看状态")
			fmt.Println("  使用 'omnigate stop' 停止服务")
			os.Exit(1)
		}
	}

	// 如果不是前台模式且不是子进程，重启自己为后台进程
	if !foreground && !isChild {
		args := []string{"start"}
		args = append(args, os.Args[1:]...)
		// 跳过重复的 "start"
		if len(args) > 1 && args[1] == "start" {
			args = append(args[:1], args[2:]...)
		}
		args = append(args, "--child")

		cmd := exec.Command(os.Args[0], args...)

		// 分离标准输入输出
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil

		// 设置进程组（Unix）或创建新进程（Windows）
		cmd.SysProcAttr = daemonSysProcAttr()

		if err := cmd.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "✗ 启动后台进程失败: %v\n", err)
			os.Exit(1)
		}

		// 写入PID文件
		if err := writePidFile(cmd.Process.Pid, ref); err != nil {
			fmt.Fprintf(os.Stderr, "⚠ 写入PID文件失败: %v\n", err)
		}

		fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
		fmt.Printf("  OmniGate %s\n", version)
		fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
		fmt.Printf("✓ 服务已在后台启动 (PID: %d)\n", cmd.Process.Pid)
		fmt.Printf("  监听地址: %s\n", listen)
		fmt.Printf("  管理台: %s\n", manageURL(listen))
		fmt.Printf("  数据库: %s\n", dbDescription(ref))
		fmt.Printf("  数据目录: %s\n", appHome)
		fmt.Printf("  查看日志: tail -f %s\n", expandHome(logPath))
		fmt.Println()
		fmt.Println("  命令:")
		fmt.Println("    omnigate status  - 查看状态")
		fmt.Println("    omnigate stop    - 停止服务")

		// 父进程退出
		return
	}

	// 展开 ~ 到用户主目录（日志的流/关闭 token 不展开）
	cfgPath = expandHome(cfgPath)
	if !isLogToken(logPath) {
		logPath = expandHome(logPath)
	}

	// 四级优先级：CLI flag > 环境变量 > config.yaml > 代码默认值
	// 环境变量已在 LoadBootstrap 内覆盖 config.yaml 对应字段
	// 数据库目标已在上方解析（PID 文件位置依赖它），此处仅做日志路径回退
	if !logExplicit && boot.Log.Path != "" {
		logPath = expandHome(boot.Log.Path)
	}

	// 子进程或前台模式写入自己的PID（数据库目标已解析完毕，PID 文件位置由它决定）
	if isChild || foreground {
		if err := writePidFile(os.Getpid(), ref); err != nil {
			slog.Warn("write pid file failed", "err", err)
		}
		// 确保退出时清理PID文件
		defer removePidFile(ref)
	}

	// 配置日志（失败时 fallback 到 stderr，不阻塞启动）
	logFile, err := setupLogger(logPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v; falling back to stderr\n", err)
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	}
	if logFile != nil {
		defer logFile.Close()
	}

	// SQLite 需要先备好数据库文件所在目录；远程库没有本地目录要建。
	if ref.Driver == store.DriverSQLite {
		if dir := filepath.Dir(ref.Path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				slog.Error("create db dir failed", "err", err, "dir", dir)
				os.Exit(1)
			}
		}
	}

	st, err := store.OpenWith(ref.storeConfig(boot))
	if err != nil {
		slog.Error("open store failed", "err", err, "driver", ref.Driver, "database", dbDescription(ref))
		os.Exit(1)
	}

	rt, err := config.NewRuntimeManager(st)
	if err != nil {
		slog.Error("init runtime config failed", "err", err)
		os.Exit(1)
	}

	go func() {
		if err := store.Backfill(st.DB); err != nil {
			slog.Warn("backfill request_log_daily failed", "err", err)
			return
		}
		slog.Info("request_log_daily backfill ok")
	}()

	auth := api.AdminAuth{
		Username: boot.Admin.Username,
		Password: boot.Admin.Password,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 自更新：后台守护进程可直接替换二进制并拉起重启助手；前台/手动启动的实例
	// 由用户自己重启（stop 只关掉本进程，没人会把它拉起来）。
	exePath := ""
	if p, err := os.Executable(); err == nil {
		exePath = p
	} else {
		slog.Warn("resolve executable path failed, self-update restart disabled", "err", err)
	}
	upd := update.New(update.Options{
		Version:    version,
		Commit:     commit,
		BuildDate:  date,
		ExecPath:   exePath,
		Background: isChild && !foreground,
		StartArgs:  restartArgs(ref, cfgPath, logPath, hostOverride, portOverride, ov),
		Shutdown:   stop,
		// 自启管理器托管的前台进程：更新后可非零退出交给管理器重启（见 restartUnderSupervisor）。
		Supervised: supervised && foreground,
		Restart:    func() { restartUnderSupervisor(ref) },
	})

	plane := proxy.New(st, rt)
	srv := api.New(st, rt, auth, plane, plane, api.WithUpdater(upd),
		api.WithAutostartCommand(func() (autostart.Command, error) {
			return autostart.NewCommand(autostart.Params{
				Anchor:  ref.anchor(),
				DBPath:  ref.Path,
				DSN:     ref.DSN,
				CfgPath: cfgPath,
				LogPath: autostartLogPath(logPath),
				Host:    hostOverride,
				Port:    portOverride,
			})
		}))
	httpSrv := &http.Server{
		Addr:              listen,
		Handler:           srv.Router(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	// 等待 HTTP 服务器启动
	serverReady := make(chan struct{})
	go func() {
		// 短暂延迟确保监听已绑定
		time.Sleep(100 * time.Millisecond)
		close(serverReady)
	}()

	// 保留期清理：启动 30s 后先跑一次，之后每小时一次；保留期为 0 的表在 PurgeRetentions 内部跳过。
	go func() {
		boot := time.NewTimer(30 * time.Second)
		defer boot.Stop()
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-boot.C:
			case <-tick.C:
			}
			cfg := rt.Snapshot()
			deleted, err := store.PurgeRetentions(st.DB, cfg.LogRetentionDays, cfg.CaptureRetentionDays)
			if err != nil {
				slog.Warn("retention purge failed", "err", err)
				continue
			}
			// 站内通知按条数兜底（低频事件产生，量级极小），不单独开保留期配置。
			if n, err := st.PruneNotifications(store.NotificationKeepRows); err != nil {
				slog.Warn("prune notifications failed", "err", err)
			} else if n > 0 {
				deleted["notification"] = n
			}
			if len(deleted) > 0 {
				slog.Info("retention purge done", "deleted", deleted)
			}
		}
	}()

	// 软配额告警扫描 + 站内通知中心：模型健康每 30s 扫一次，配额按 quota.check_interval_s
	// 到点扫描（配置改动即时生效）；命中时记站内通知，配额类事件再尽力外发到启用渠道。
	go notify.New(st, rt).Run(ctx)

	// 定时探测被自动禁用的组合，成功则自动解禁。默认关闭（probe.recover_enabled），
	// 关闭时循环每个 tick 直接返回，不产生任何出站请求。
	go recovery.New(st, rt).Run(ctx)

	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server error", "err", err)
			os.Exit(1)
		}
	}()

	// 等待服务器就绪
	<-serverReady

	accessURL := manageURL(listen)

	shortCommit := commit
	if len(commit) > 7 {
		shortCommit = commit[:7]
	}

	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Printf("  OmniGate %s (%s)\n", version, shortCommit)
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Printf("  监听地址:  %s\n", listen)
	fmt.Printf("  管理台:    %s\n", accessURL)
	fmt.Printf("  数据目录:  %s\n", appHome)
	fmt.Printf("  数据库:    %s\n", dbDescription(ref))
	fmt.Printf("  配置文件:  %s\n", cfgPath)
	fmt.Printf("  日志文件:  %s\n", logPath)
	fmt.Printf("  认证模式:  %s\n", auth.Mode())
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	// 仅在前台模式或子进程中显示启动完成消息
	if foreground {
		fmt.Println("\n✓ 服务已启动（前台模式，按 Ctrl+C 停止）")
		slog.Info("foreground mode: serving",
			"listen", listen,
			"driver", ref.Driver,
			"database", dbDescription(ref),
			"config", cfgPath,
			"log", logPath,
			"admin_auth", auth.Mode())
	} else {
		// 后台子进程静默启动
		slog.Info("background mode: serving", "pid", os.Getpid())
	}

	<-ctx.Done()
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful shutdown failed", "err", err)
	}
	if err := st.Close(); err != nil {
		slog.Error("close store failed", "err", err)
	}
	slog.Info("bye")
}
