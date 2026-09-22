package autostart

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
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
