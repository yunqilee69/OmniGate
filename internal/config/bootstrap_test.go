package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadBootstrapDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	boot, err := LoadBootstrap(path)
	if err != nil {
		t.Fatalf("load bootstrap: %v", err)
	}
	if boot.Server.Host != defaultHost || boot.Server.Port != defaultPort {
		t.Fatalf("server = %s:%d, want %s:%d", boot.Server.Host, boot.Server.Port, defaultHost, defaultPort)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("default config not written: %v", err)
	}
}

func TestLoadBootstrapPasswordMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	yaml := "server:\n  host: 0.0.0.0\n  port: 8080\nadmin:\n  username: admin\n  password: s3cret\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	boot, err := LoadBootstrap(path)
	if err != nil {
		t.Fatalf("load bootstrap: %v", err)
	}
	if boot.Admin.Username != "admin" || boot.Admin.Password != "s3cret" {
		t.Fatalf("admin creds = %+v", boot.Admin)
	}
}

func TestLoadBootstrapHostPort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	yaml := "server:\n  host: 0.0.0.0\n  port: 18080\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	boot, err := LoadBootstrap(path)
	if err != nil {
		t.Fatalf("load bootstrap: %v", err)
	}
	if boot.Server.Host != "0.0.0.0" || boot.Server.Port != 18080 {
		t.Fatalf("server = %s:%d, want 0.0.0.0:18080", boot.Server.Host, boot.Server.Port)
	}
	if boot.Listen() != "0.0.0.0:18080" {
		t.Fatalf("Listen() = %q, want 0.0.0.0:18080", boot.Listen())
	}
}

func TestLoadBootstrapEnvOverrideListen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	yaml := "server:\n  host: 127.0.0.1\n  port: 17777\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SERVER_HOST", "0.0.0.0")
	t.Setenv("SERVER_PORT", "19000")
	boot, err := LoadBootstrap(path)
	if err != nil {
		t.Fatalf("load bootstrap: %v", err)
	}
	if boot.Listen() != "0.0.0.0:19000" {
		t.Fatalf("Listen() = %q, want 0.0.0.0:19000 (env overrides yaml)", boot.Listen())
	}
}

func TestLoadBootstrapAdminValidation(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, wantErr string
	}{
		{"colon in username", "admin:\n  username: ad:min\n  password: pw\n", "冒号"},
		{"missing password", "admin:\n  username: admin\n", "password 为空"},
	} {
		path := filepath.Join(t.TempDir(), "cfg.yaml")
		if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadBootstrap(path)
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Fatalf("%s: err = %v, want contains %q", tc.name, err, tc.wantErr)
		}
	}
}

func TestLoadBootstrapDatabasePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	yaml := "database:\n  path: /custom/db/path.db\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	boot, err := LoadBootstrap(path)
	if err != nil {
		t.Fatalf("load bootstrap: %v", err)
	}
	if boot.Database.Path != "/custom/db/path.db" {
		t.Fatalf("database.path = %q, want /custom/db/path.db", boot.Database.Path)
	}
}

func TestLoadBootstrapLogPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	yaml := "log:\n  path: /var/log/omnigate.log\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	boot, err := LoadBootstrap(path)
	if err != nil {
		t.Fatalf("load bootstrap: %v", err)
	}
	if boot.Log.Path != "/var/log/omnigate.log" {
		t.Fatalf("log.path = %q, want /var/log/omnigate.log", boot.Log.Path)
	}
}

func TestLoadBootstrapEmptyPaths(t *testing.T) {
	// 未设置 database.path / log.path 时，应为空字符串（由调用方填入默认值）
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	boot, err := LoadBootstrap(path)
	if err != nil {
		t.Fatalf("load bootstrap: %v", err)
	}
	if boot.Database.Path != "" {
		t.Fatalf("database.path = %q, want empty", boot.Database.Path)
	}
	if boot.Log.Path != "" {
		t.Fatalf("log.path = %q, want empty", boot.Log.Path)
	}
}

func TestLoadBootstrapEnvOverrideDBPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	yaml := "database:\n  path: /from/yaml.db\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_PATH", "/from/env.db")
	boot, err := LoadBootstrap(path)
	if err != nil {
		t.Fatalf("load bootstrap: %v", err)
	}
	if boot.Database.Path != "/from/env.db" {
		t.Fatalf("database.path = %q, want /from/env.db (env overrides yaml)", boot.Database.Path)
	}
}

func TestDisplayURL(t *testing.T) {
	tests := []struct {
		listen, want string
	}{
		{"127.0.0.1:17777", "http://127.0.0.1:17777"},
		{"0.0.0.0:17777", "http://127.0.0.1:17777"},
		{":17777", "http://127.0.0.1:17777"},
		{"[::]:8080", "http://127.0.0.1:8080"},
		{"192.168.1.8:9000", "http://192.168.1.8:9000"},
		{"[::1]:17777", "http://[::1]:17777"},
	}
	for _, tt := range tests {
		t.Run(tt.listen, func(t *testing.T) {
			got := DisplayURL(tt.listen)
			if got != tt.want {
				t.Fatalf("DisplayURL(%q)=%q, want %q", tt.listen, got, tt.want)
			}
		})
	}
}

func TestLoadBootstrapEnvOverrideLogPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	yaml := "log:\n  path: /from/yaml.log\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOG_PATH", "/from/env.log")
	boot, err := LoadBootstrap(path)
	if err != nil {
		t.Fatalf("load bootstrap: %v", err)
	}
	if boot.Log.Path != "/from/env.log" {
		t.Fatalf("log.path = %q, want /from/env.log (env overrides yaml)", boot.Log.Path)
	}
}

// TestLoadBootstrapExistingDoesNotWrite 只读场景（autostart status/uninstall 读 db/log 路径）
// 不该因为「看一眼状态」就在用户主目录里生成 config.yaml 与它的目录；同时回退值必须与
// LoadBootstrap 一致，否则 status 算出的实例名可能和 install 写下的对不上。
func TestLoadBootstrapExistingDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "sub")
	path := filepath.Join(nested, "config.yaml")

	boot, err := LoadBootstrapExisting(path)
	if err != nil {
		t.Fatalf("LoadBootstrapExisting: %v", err)
	}
	if _, err := os.Stat(nested); !os.IsNotExist(err) {
		t.Errorf("不应创建配置目录: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("不应创建配置文件: %v", err)
	}

	byDefault, err := LoadBootstrap(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if boot.Listen() != byDefault.Listen() {
		t.Errorf("默认监听地址不一致: %s vs %s", boot.Listen(), byDefault.Listen())
	}
	if boot.Database.Path != byDefault.Database.Path || boot.Log.Path != byDefault.Log.Path {
		t.Errorf("默认路径不一致: db=%q/%q log=%q/%q",
			boot.Database.Path, byDefault.Database.Path, boot.Log.Path, byDefault.Log.Path)
	}
}

// TestLoadBootstrapExistingReadsFile 文件存在时两条路径必须等价（status 读到的就是 install 会嵌入的）。
func TestLoadBootstrapExistingReadsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := "server:\n  host: 0.0.0.0\n  port: 18888\ndatabase:\n  path: /tmp/x.db\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	boot, err := LoadBootstrapExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	if boot.Server.Host != "0.0.0.0" || boot.Server.Port != 18888 || boot.Database.Path != "/tmp/x.db" {
		t.Fatalf("解析结果不对: %+v", boot)
	}
}
