package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudomni/omnigate/internal/store"
)

func TestFlagValue(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		flag   string
		want   string
		wantOK bool
	}{
		{name: "space form", args: []string{"--db", "/tmp/a.db"}, flag: "db", want: "/tmp/a.db", wantOK: true},
		{name: "equals form", args: []string{"--db=/tmp/a.db"}, flag: "db", want: "/tmp/a.db", wantOK: true},
		{name: "deep in list", args: []string{"--log", "stdout", "--db", "/tmp/a.db", "--foreground"}, flag: "db", want: "/tmp/a.db", wantOK: true},
		{name: "value with space", args: []string{"--db", "/tmp/with space/a.db"}, flag: "db", want: "/tmp/with space/a.db", wantOK: true},
		{name: "missing", args: []string{"--log", "stdout"}, flag: "db", wantOK: false},
		{name: "dangling flag", args: []string{"--log", "stdout", "--db"}, flag: "db", wantOK: false},
		{name: "empty args", args: nil, flag: "db", wantOK: false},
		// 另一个标志的值恰好叫 --db：只看键名，不把值当键
		{name: "value that looks like flag", args: []string{"--log", "--db", "/tmp/a.db"}, flag: "db", want: "/tmp/a.db", wantOK: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := flagValue(tt.args, tt.flag)
			if ok != tt.wantOK || got != tt.want {
				t.Fatalf("flagValue(%v, %q) = (%q, %v), want (%q, %v)", tt.args, tt.flag, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestResolveDBRef_prefersExplicitFlag(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	yaml := "database:\n  path: " + filepath.Join(dir, "from-config.db") + "\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	explicit := filepath.Join(dir, "explicit.db")
	ref, err := resolveDBRefArgs([]string{"--config", cfg, "--db", explicit})
	if err != nil {
		t.Fatal(err)
	}
	if ref.Driver != store.DriverSQLite || ref.Path != explicit {
		t.Fatalf("resolveDBRefArgs = %+v, want sqlite %q", ref, explicit)
	}

	ref, err = resolveDBRefArgs([]string{"--config", cfg})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "from-config.db"); ref.Path != want {
		t.Fatalf("resolveDBRefArgs = %+v, want config path %q", ref, want)
	}
}

// 配置文件里的远程库目标：restart 必须跟着它走，否则会去 ~/.omnigate/omnigate.db 找 PID 文件，
// 漏停真正的实例。
func TestResolveDBRef_readsRemoteTargetFromConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	dsn := "omnigate:pw@tcp(10.0.0.9:3306)/gateway"
	if err := os.WriteFile(cfg, []byte("database:\n  driver: mysql\n  dsn: \""+dsn+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ref, err := resolveDBRefArgs([]string{"--config", cfg})
	if err != nil {
		t.Fatal(err)
	}
	if ref.Driver != store.DriverMySQL || ref.DSN != dsn || ref.Path != "" {
		t.Fatalf("resolveDBRefArgs = %+v, want mysql %q", ref, dsn)
	}
	// 实例标识必须不含口令：它会进 PID 文件名与自启实例名。
	if strings.Contains(ref.anchor(), "pw") {
		t.Fatalf("实例标识泄露了凭据: %q", ref.anchor())
	}
	if !strings.Contains(ref.anchor(), "10.0.0.9:3306/gateway") {
		t.Fatalf("实例标识应含无凭据地址，got %q", ref.anchor())
	}

	// CLI 显式覆盖优先级最高：--db 把目标拉回本地文件。
	ref, err = resolveDBRefArgs([]string{"--config", cfg, "--db", filepath.Join(dir, "x.db")})
	if err != nil {
		t.Fatal(err)
	}
	if ref.Driver != store.DriverSQLite || ref.DSN != "" {
		t.Fatalf("--db 应把目标切回 sqlite，got %+v", ref)
	}

	// 只给 --db-driver 时连接串仍取配置文件里的值。
	ref, err = resolveDBRefArgs([]string{"--config", cfg, "--db-driver", "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if ref.Driver != store.DriverPostgres || ref.DSN != dsn {
		t.Fatalf("--db-driver 应只换驱动，got %+v", ref)
	}
}

// 远程库必须有连接串，否则早报错而不是等 GORM 抛一个含糊的连接失败。
func TestResolveDBRef_remoteWithoutDSN(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte("database:\n  driver: postgres\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveDBRefArgs([]string{"--config", cfg}); err == nil {
		t.Fatal("缺 database.dsn 时应当报错")
	}
}

// 配置文件不存在时不落盘、也不崩：回落到默认 db 路径（与 start 的解析结果一致）。
func TestResolveDBRef_missingConfigFallsBackToDefault(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "config.yaml")
	ref, err := resolveDBRefArgs([]string{"--config", missing})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(appHomeDir(), "omnigate.db"); ref.Path != want {
		t.Fatalf("resolveDBRefArgs = %+v, want %q", ref, want)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("只读探测不应写出 config.yaml, Stat err = %v", err)
	}
}
