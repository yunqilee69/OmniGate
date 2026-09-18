package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudomni/omnigate/internal/config"
)

func TestListenFromConfig_usesHostPortOverride(t *testing.T) {
	got := listenFromConfig(filepath.Join(t.TempDir(), "missing.yaml"), "0.0.0.0", 8080)
	want := "0.0.0.0:8080"
	if got != want {
		t.Fatalf("listenFromConfig override = %q, want %q", got, want)
	}
	if manageURL(got) != "http://127.0.0.1:8080/manage" {
		t.Fatalf("manageURL(%q) = %q", got, manageURL(got))
	}
}

func TestListenFromConfig_readsConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yaml := "server:\n  host: 192.168.1.8\n  port: 9000\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	got := listenFromConfig(path, "", 0)
	want := "192.168.1.8:9000"
	if got != want {
		t.Fatalf("listenFromConfig config = %q, want %q", got, want)
	}
	if manageURL(got) != "http://192.168.1.8:9000/manage" {
		t.Fatalf("manageURL(%q) = %q", got, manageURL(got))
	}
}

func TestListenFromConfig_wildcardHostKeepsBindAddr(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yaml := "server:\n  host: 0.0.0.0\n  port: 18080\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	got := listenFromConfig(path, "", 0)
	if got != "0.0.0.0:18080" {
		t.Fatalf("listenFromConfig wildcard = %q, want 0.0.0.0:18080", got)
	}
	if manageURL(got) != "http://127.0.0.1:18080/manage" {
		t.Fatalf("manageURL(%q) = %q, want http://127.0.0.1:18080/manage", got, manageURL(got))
	}
}

func TestListenFromConfig_defaultsWhenMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	got := listenFromConfig(path, "", 0)
	want := "127.0.0.1:17777"
	if got != want {
		t.Fatalf("listenFromConfig missing = %q, want %q", got, want)
	}
}

func TestResolveListen_hostAndPortOverride(t *testing.T) {
	boot := config.Bootstrap{}
	boot.Server.Host = "127.0.0.1"
	boot.Server.Port = 17777
	got := resolveListen(boot, "0.0.0.0", 9001)
	if got != "0.0.0.0:9001" {
		t.Fatalf("resolveListen = %q, want 0.0.0.0:9001", got)
	}
}

func TestResolveListen_partialOverride(t *testing.T) {
	boot := config.Bootstrap{}
	boot.Server.Host = "127.0.0.1"
	boot.Server.Port = 17777
	if got := resolveListen(boot, "0.0.0.0", 0); got != "0.0.0.0:17777" {
		t.Fatalf("host-only override = %q, want 0.0.0.0:17777", got)
	}
	if got := resolveListen(boot, "", 9001); got != "127.0.0.1:9001" {
		t.Fatalf("port-only override = %q, want 127.0.0.1:9001", got)
	}
}
