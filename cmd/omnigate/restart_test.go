package main

import (
	"os"
	"path/filepath"
	"testing"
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

func TestResolveInstanceDB_prefersExplicitFlag(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	yaml := "database:\n  path: " + filepath.Join(dir, "from-config.db") + "\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	explicit := filepath.Join(dir, "explicit.db")
	got := resolveInstanceDB([]string{"--config", cfg, "--db", explicit})
	if got != explicit {
		t.Fatalf("resolveInstanceDB = %q, want explicit %q", got, explicit)
	}

	got = resolveInstanceDB([]string{"--config", cfg})
	if want := filepath.Join(dir, "from-config.db"); got != want {
		t.Fatalf("resolveInstanceDB = %q, want config %q", got, want)
	}
}

// 配置文件不存在时不落盘、也不崩：回落到默认 db 路径（与 start 的解析结果一致）。
func TestResolveInstanceDB_missingConfigFallsBackToDefault(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "config.yaml")
	got := resolveInstanceDB([]string{"--config", missing})
	if want := filepath.Join(appHomeDir(), "omnigate.db"); got != want {
		t.Fatalf("resolveInstanceDB = %q, want %q", got, want)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("只读探测不应写出 config.yaml, Stat err = %v", err)
	}
}
