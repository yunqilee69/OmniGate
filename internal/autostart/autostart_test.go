package autostart

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstanceName(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	def := filepath.Join(home, ".omnigate", "omnigate.db")
	if got := InstanceName(def); got != "omnigate" {
		t.Fatalf("default db InstanceName = %q, want omnigate", got)
	}

	custom := "/tmp/x.db"
	abs, err := filepath.Abs(custom)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	want := "omnigate-" + hex.EncodeToString(sum[:])[:8]
	got := InstanceName(custom)
	if got != want {
		t.Fatalf("custom db InstanceName = %q, want %q", got, want)
	}
	if got2 := InstanceName(custom); got2 != got {
		t.Fatalf("InstanceName not stable: %q vs %q", got, got2)
	}
}

func TestBuildArgv(t *testing.T) {
	exe := "/usr/local/bin/omnigate"

	got := BuildArgv(exe, true, nil)
	want := []string{exe, "start", "--foreground"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("foreground argv = %v, want %v", got, want)
	}
	if got[1] != "start" || got[2] != "--foreground" {
		t.Fatalf("--foreground must follow start, got %v", got)
	}

	got = BuildArgv(exe, false, nil)
	for _, a := range got {
		if a == "--foreground" {
			t.Fatalf("foreground=false still contains --foreground: %v", got)
		}
	}
	if len(got) != 2 || got[0] != exe || got[1] != "start" {
		t.Fatalf("no-foreground argv = %v, want [%s start]", got, exe)
	}

	extra := []string{"--db", "/tmp/x.db", "--port", "9000"}
	got = BuildArgv(exe, true, extra)
	if len(got) != 3+len(extra) {
		t.Fatalf("extra argv len = %d, want %d (%v)", len(got), 3+len(extra), got)
	}
	if got[0] != exe || got[1] != "start" || got[2] != "--foreground" {
		t.Fatalf("prefix = %v, want [%s start --foreground ...]", got[:3], exe)
	}
	for i, a := range extra {
		if got[3+i] != a {
			t.Fatalf("extra[%d] = %q, want %q (full %v)", i, got[3+i], a, got)
		}
	}
}

// NewCommand 把实例参数绝对化后嵌入注册：管理器的工作目录各不相同，相对路径会在开机时
// 解析到别处、打开另一个数据库。这一条同时锁住 CLI 与 API 两条通道产出一致。
func TestNewCommandAbsolutizesPaths(t *testing.T) {
	c, err := NewCommand(Params{
		Exe:     "/usr/local/bin/omnigate",
		DBPath:  "data/omnigate.db",
		CfgPath: "./config.yaml",
		LogPath: "logs/omnigate.log",
		Port:    9000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != InstanceName("data/omnigate.db") {
		t.Fatalf("实例名应由 db 路径派生，got %q", c.Name)
	}
	joined := strings.Join(c.Argv, " ")
	for _, want := range []string{
		"--db " + absPath("data/omnigate.db"),
		"--config " + absPath("./config.yaml"),
		"--log " + absPath("logs/omnigate.log"),
		"--port 9000",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv missing %q: %v", want, c.Argv)
		}
	}
	if strings.Contains(joined, "--host") {
		t.Errorf("未覆盖 host 时不应嵌入 --host: %v", c.Argv)
	}
	// 用例给的 exe 是 Unix 形态；IsAbs 的平台语义不同，Windows 上跳过逐平台路径语法断言。
	if runtime.GOOS != "windows" && !filepath.IsAbs(c.Argv[0]) {
		t.Errorf("exe 应为绝对路径: %v", c.Argv)
	}

	// 流语义日志（stdout/off）由调用方转为空串：不嵌入 --log。
	c, err = NewCommand(Params{Exe: "/usr/local/bin/omnigate", DBPath: "/tmp/x.db"})
	if err != nil {
		t.Fatal(err)
	}
	if joined := strings.Join(c.Argv, " "); strings.Contains(joined, "--log") {
		t.Errorf("空日志路径不应嵌入 --log: %v", c.Argv)
	}
}

// 远程数据库的实例名与本地文件实例必须区分开，且与工作目录无关——锚是
// driver://host:port/db，不含 cwd。换目录运行若算出另一个实例名，就会认不出已注册的自启项。
func TestInstanceNameRemoteAnchorIsCwdIndependent(t *testing.T) {
	remote := "mysql://10.0.0.9:3306/gateway"
	name := InstanceName(remote)
	if !strings.HasPrefix(name, "omnigate-") {
		t.Fatalf("remote anchor name = %q", name)
	}
	// 与任何本地文件路径都不同名（除非哈希碰撞，可忽略）。
	if name == InstanceName(remote+".db") {
		t.Fatal("remote anchor must not collide with a local path instance name")
	}
	if name != InstanceName(remote) {
		t.Fatal("InstanceName not stable for remote anchor")
	}
}

// 连接串绝不能进自启注册（unit/plist/注册表都是明文）：远程库只嵌 --config，
// 且必须真的给了 config——否则开机进程拿不到 DSN，起不来或打开另一个库。
func TestNewCommandRemoteDSN(t *testing.T) {
	c, err := NewCommand(Params{
		Exe:     "/usr/local/bin/omnigate",
		Anchor:  "mysql://10.0.0.9:3306/gateway",
		DBPath:  "",
		DSN:     "omni:secret@tcp(10.0.0.9:3306)/gateway",
		CfgPath: "/etc/omnigate/config.yaml",
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(c.Argv, " ")
	if strings.Contains(joined, "secret") || strings.Contains(joined, "--db-driver") || strings.Contains(joined, "--db-dsn") {
		t.Fatalf("argv must not carry the DSN: %v", c.Argv)
	}
	if !strings.Contains(joined, "--config "+absPath("/etc/omnigate/config.yaml")) {
		t.Fatalf("remote instance must embed --config: %v", c.Argv)
	}
	if strings.Contains(joined, "--db") {
		t.Fatalf("remote instance must not embed --db: %v", c.Argv)
	}

	// 远程库但没给 config：拒绝注册，说明原因。
	_, err = NewCommand(Params{
		Exe:    "/usr/local/bin/omnigate",
		Anchor: "mysql://10.0.0.9:3306/gateway",
		DSN:    "omni:secret@tcp(10.0.0.9:3306)/gateway",
	})
	if err == nil {
		t.Fatal("remote DSN without config must be rejected")
	}
}
