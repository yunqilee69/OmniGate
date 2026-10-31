package recovery

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/proxy"
	"github.com/cloudomni/omnigate/internal/store"
)

const testNow = int64(1700000000)

func newRecoveryStack(t *testing.T) (*store.Store, *config.RuntimeManager) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "recovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	rt, err := config.NewRuntimeManager(st)
	if err != nil {
		t.Fatal(err)
	}
	return st, rt
}

func updateSettings(t *testing.T, rt *config.RuntimeManager, kv map[string]any) {
	t.Helper()
	payload := map[string]json.RawMessage{}
	for k, v := range kv {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		payload[k] = b
	}
	if err := rt.Update(payload); err != nil {
		t.Fatal(err)
	}
}

func seedRecoveryModel(t *testing.T, st *store.Store, typ string) (store.Provider, store.Model) {
	t.Helper()
	p := store.Provider{Name: "p-" + typ, BaseURL: "https://example.test"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := store.Model{ProviderID: p.ID, Name: "m-" + typ, Type: typ}
	if err := st.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	return p, m
}

func addRecoveryKey(t *testing.T, st *store.Store, p store.Provider, m store.Model, value string) store.ApiKey {
	t.Helper()
	k := store.ApiKey{ProviderID: p.ID, KeyValue: value}
	if err := st.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID}).Error; err != nil {
		t.Fatal(err)
	}
	return k
}

func addBan(t *testing.T, st *store.Store, m store.Model, k store.ApiKey, kv map[string]any) store.ModelKeyBan {
	t.Helper()
	ban := store.ModelKeyBan{
		ModelID: m.ID, KeyID: k.ID, Status: "perm_banned",
		Origin: store.BanOriginAuto, LastError: "500", FailCount: 3,
	}
	if err := st.DB.Create(&ban).Error; err != nil {
		t.Fatal(err)
	}
	if len(kv) > 0 {
		if err := st.DB.Model(&ban).Updates(kv).Error; err != nil {
			t.Fatal(err)
		}
		if err := st.DB.First(&ban, ban.ID).Error; err != nil {
			t.Fatal(err)
		}
	}
	return ban
}

func newTestRunner(st *store.Store, rt *config.RuntimeManager, probe ProbeFunc) *Runner {
	r := New(st, rt)
	r.now = func() time.Time { return time.Unix(testNow, 0) }
	r.probe = probe
	r.jitter = func(d time.Duration) time.Duration { return d }
	return r
}

func enableProbe(t *testing.T, rt *config.RuntimeManager) {
	t.Helper()
	updateSettings(t, rt, map[string]any{
		"probe.recover_enabled": true,
		"probe.interval_s":      60,
	})
}

func TestRunOnceRecoversAutoBan(t *testing.T) {
	st, rt := newRecoveryStack(t)
	enableProbe(t, rt)
	p, m := seedRecoveryModel(t, st, "chat")
	k := addRecoveryKey(t, st, p, m, "sk-1")
	addBan(t, st, m, k, nil)

	calls := 0
	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		calls++
		return proxy.ProbeResult{Ok: true, LatencyMs: 5}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("probe calls = %d, want 1", calls)
	}
	var n int64
	st.DB.Model(&store.ModelKeyBan{}).Where("model_id = ? AND key_id = ?", m.ID, k.ID).Count(&n)
	if n != 0 {
		t.Fatalf("auto ban should be removed, got %d rows", n)
	}
}

func TestRunOnceKeepsManualBan(t *testing.T) {
	st, rt := newRecoveryStack(t)
	enableProbe(t, rt)
	p, m := seedRecoveryModel(t, st, "chat")
	k := addRecoveryKey(t, st, p, m, "sk-1")
	addBan(t, st, m, k, map[string]any{
		"origin": store.BanOriginManual, "ban_reason": store.ManualBanReason,
	})

	calls := 0
	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		calls++
		return proxy.ProbeResult{Ok: true}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("manual ban must not be probed, calls = %d", calls)
	}
}

func TestRunOnceFailureBacksOff(t *testing.T) {
	st, rt := newRecoveryStack(t)
	enableProbe(t, rt)
	p, m := seedRecoveryModel(t, st, "chat")
	k := addRecoveryKey(t, st, p, m, "sk-1")
	ban := addBan(t, st, m, k, nil)

	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		return proxy.ProbeResult{Ok: false, ErrCode: "500", Message: "upstream down"}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var got store.ModelKeyBan
	if err := st.DB.First(&got, ban.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.ProbeFailCount != 1 || got.LastProbeOK || got.LastProbeAt != testNow {
		t.Fatalf("probe state wrong: %+v", got)
	}
	if got.NextProbeAt != testNow+60 {
		t.Fatalf("next probe = %d, want %d (base interval)", got.NextProbeAt, testNow+60)
	}
	if got.Status != "perm_banned" || got.FailCount != 3 || got.LastError != "500" {
		t.Fatalf("probe failure must not touch breaker state: %+v", got)
	}
}

func TestRunOnceAuthSkippedByDefault(t *testing.T) {
	st, rt := newRecoveryStack(t)
	enableProbe(t, rt)
	p, m := seedRecoveryModel(t, st, "chat")
	k := addRecoveryKey(t, st, p, m, "sk-1")
	addBan(t, st, m, k, map[string]any{"last_error": "401"})

	calls := 0
	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		calls++
		return proxy.ProbeResult{Ok: false, ErrCode: "401"}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("401 should be skipped by default, calls = %d", calls)
	}

	updateSettings(t, rt, map[string]any{"probe.recover_auth": true})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("401 should be probed when enabled, calls = %d", calls)
	}
}

func TestRunOnceDisabledOnlySkipsPartialModel(t *testing.T) {
	st, rt := newRecoveryStack(t)
	enableProbe(t, rt)
	updateSettings(t, rt, map[string]any{"probe.mode": "disabled_only"})
	p, m := seedRecoveryModel(t, st, "chat")
	addRecoveryKey(t, st, p, m, "sk-healthy")
	bad := addRecoveryKey(t, st, p, m, "sk-bad")
	addBan(t, st, m, bad, nil)

	calls := 0
	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		calls++
		return proxy.ProbeResult{Ok: false, ErrCode: "500"}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("disabled_only must skip partially healthy model, calls = %d", calls)
	}

	updateSettings(t, rt, map[string]any{"probe.mode": "banned_any"})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("banned_any should probe the banned combo, calls = %d", calls)
	}
}

func TestRunOnceSkipsExcludedType(t *testing.T) {
	st, rt := newRecoveryStack(t)
	enableProbe(t, rt)
	p, m := seedRecoveryModel(t, st, "image")
	k := addRecoveryKey(t, st, p, m, "sk-1")
	addBan(t, st, m, k, nil)

	calls := 0
	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		calls++
		return proxy.ProbeResult{Ok: false, ErrCode: "500"}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("image should be excluded by default, calls = %d", calls)
	}

	updateSettings(t, rt, map[string]any{"probe.types": []string{"chat", "image"}})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("image should be probed after opt-in, calls = %d", calls)
	}
}

func TestRunOnceRespectsLease(t *testing.T) {
	st, rt := newRecoveryStack(t)
	enableProbe(t, rt)
	p, m := seedRecoveryModel(t, st, "chat")
	k := addRecoveryKey(t, st, p, m, "sk-1")
	addBan(t, st, m, k, map[string]any{"probe_lease_until": testNow + 60})

	calls := 0
	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		calls++
		return proxy.ProbeResult{Ok: false, ErrCode: "500"}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("leased ban must be skipped, calls = %d", calls)
	}
}

func TestRunOnceDisabledSwitch(t *testing.T) {
	st, rt := newRecoveryStack(t)
	p, m := seedRecoveryModel(t, st, "chat")
	k := addRecoveryKey(t, st, p, m, "sk-1")
	addBan(t, st, m, k, nil)

	calls := 0
	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		calls++
		return proxy.ProbeResult{Ok: true}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("recover_enabled=false must not probe, calls = %d", calls)
	}
}

func TestRunOnceDegradedMultiplier(t *testing.T) {
	st, rt := newRecoveryStack(t)
	enableProbe(t, rt)
	updateSettings(t, rt, map[string]any{"probe.degraded_multiplier": 4})
	p, m := seedRecoveryModel(t, st, "chat")
	addRecoveryKey(t, st, p, m, "sk-healthy")
	bad := addRecoveryKey(t, st, p, m, "sk-bad")
	addBan(t, st, m, bad, map[string]any{"last_probe_at": testNow - 100})

	calls := 0
	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		calls++
		return proxy.ProbeResult{Ok: false, ErrCode: "500"}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("degraded interval is 240s, 100s ago must not be due, calls = %d", calls)
	}

	if err := st.DB.Model(&store.ModelKeyBan{}).Where("model_id = ? AND key_id = ?", m.ID, bad.ID).
		Update("last_probe_at", testNow-300).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("300s ago should be due at 240s interval, calls = %d", calls)
	}
}

func TestRunOnceSkipsUnbanWhenManualAppearsDuringProbe(t *testing.T) {
	st, rt := newRecoveryStack(t)
	enableProbe(t, rt)
	p, m := seedRecoveryModel(t, st, "chat")
	k := addRecoveryKey(t, st, p, m, "sk-1")
	ban := addBan(t, st, m, k, nil)

	r := newTestRunner(st, rt, func(context.Context, int64, int64, time.Duration) proxy.ProbeResult {
		// 模拟探测期间管理员下达手动禁用。
		if err := st.DB.Model(&store.ModelKeyBan{}).Where("id = ?", ban.ID).
			Updates(map[string]any{"origin": store.BanOriginManual, "ban_reason": store.ManualBanReason}).Error; err != nil {
			t.Fatal(err)
		}
		return proxy.ProbeResult{Ok: true}
	})
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var got store.ModelKeyBan
	if err := st.DB.First(&got, ban.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Origin != store.BanOriginManual || got.Status != "perm_banned" {
		t.Fatalf("manual ban was lost: %+v", got)
	}
}

func TestBackoffDelay(t *testing.T) {
	cfg := &config.Runtime{
		ProbeIntervalS:    60,
		ProbeMaxIntervalS: 3600,
	}
	identity := func(d time.Duration) time.Duration { return d }
	tests := []struct {
		failCount int
		want      time.Duration
	}{
		{0, 60 * time.Second},
		{1, 120 * time.Second},
		{2, 240 * time.Second},
		{6, 3600 * time.Second},
		{50, 3600 * time.Second},
	}
	for _, tt := range tests {
		if got := backoffDelay(cfg, 60*time.Second, tt.failCount, identity); got != tt.want {
			t.Errorf("backoffDelay(fail=%d) = %v, want %v", tt.failCount, got, tt.want)
		}
	}
}

func TestEffectiveInterval(t *testing.T) {
	cfg := &config.Runtime{ProbeIntervalS: 300, ProbeDegradedMultiplier: 4}
	if d, ok := effectiveInterval(cfg, "disabled"); !ok || d != 300*time.Second {
		t.Fatalf("disabled interval = %v ok=%v", d, ok)
	}
	if d, ok := effectiveInterval(cfg, "active"); !ok || d != 1200*time.Second {
		t.Fatalf("active interval = %v ok=%v", d, ok)
	}
	if _, ok := effectiveInterval(cfg, "cooldown"); ok {
		t.Fatal("cooldown should not be probed")
	}
}
