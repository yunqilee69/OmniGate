package config

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/cloudomni/omnigate/internal/store"
)

func newRuntimeForTest(t *testing.T) *RuntimeManager {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	rt, err := NewRuntimeManager(st)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func updateOne(t *testing.T, rt *RuntimeManager, key string, value any) error {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return rt.Update(map[string]json.RawMessage{key: b})
}

func TestProbeSettingDefaults(t *testing.T) {
	rt := newRuntimeForTest(t)
	snap := rt.Snapshot()
	if snap.ProbeRecoverEnabled {
		t.Fatal("probe recovery must default to off")
	}
	if snap.ProbeMode != store.ProbeModeBannedAny {
		t.Fatalf("probe mode = %q", snap.ProbeMode)
	}
	if snap.ProbeIntervalS != 300 || snap.ProbeDegradedMultiplier != 4 {
		t.Fatalf("probe intervals = %d/%d", snap.ProbeIntervalS, snap.ProbeDegradedMultiplier)
	}
	if snap.ProbeTimeoutS != 15 || snap.ProbeMaxConcurrency != 2 || snap.ProbeMaxPerCycle != 20 {
		t.Fatalf("probe runtime defaults = %+v", snap)
	}
	if snap.ProbeRecoverAuth {
		t.Fatal("auth probe must default to off")
	}
	if len(snap.ProbeTypes) != 3 {
		t.Fatalf("probe types = %v", snap.ProbeTypes)
	}
}

func TestProbeSettingValidation(t *testing.T) {
	rt := newRuntimeForTest(t)

	if err := updateOne(t, rt, "probe.mode", "whatever"); err == nil {
		t.Fatal("invalid mode should be rejected")
	}
	if err := updateOne(t, rt, "probe.types", []string{"chat", "video"}); err == nil {
		t.Fatal("video must be rejected")
	}
	if err := updateOne(t, rt, "probe.types", []string{}); err == nil {
		t.Fatal("empty types should be rejected")
	}
	if err := updateOne(t, rt, "probe.interval_s", 10); err == nil {
		t.Fatal("interval below 60s should be rejected")
	}

	if err := updateOne(t, rt, "probe.mode", store.ProbeModeDisabledOnly); err != nil {
		t.Fatalf("valid mode rejected: %v", err)
	}
	if got := rt.Snapshot().ProbeMode; got != store.ProbeModeDisabledOnly {
		t.Fatalf("mode = %q", got)
	}
	if err := updateOne(t, rt, "probe.types", []string{"chat", "image"}); err != nil {
		t.Fatalf("valid types rejected: %v", err)
	}
}

func TestProbeMaxIntervalClampedToInterval(t *testing.T) {
	rt := newRuntimeForTest(t)
	if err := updateOne(t, rt, "probe.interval_s", 3600); err != nil {
		t.Fatal(err)
	}
	if err := updateOne(t, rt, "probe.max_interval_s", 60); err != nil {
		t.Fatal(err)
	}
	if got := rt.Snapshot().ProbeMaxIntervalS; got != 3600 {
		t.Fatalf("max interval should be clamped to interval, got %d", got)
	}
}
