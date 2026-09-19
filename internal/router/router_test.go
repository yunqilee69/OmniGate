package router

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func seed(t *testing.T, st *store.Store) (route string) {
	t.Helper()
	p := store.Provider{Name: "zhipu", BaseURL: "https://example.com"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	mkKeys := func(prefix string, n int) []int64 {
		t.Helper()
		ids := make([]int64, 0, n)
		for i := 0; i < n; i++ {
			k := store.ApiKey{ProviderID: p.ID, KeyValue: prefix + string(rune('a'+i)), Status: "active"}
			if err := st.DB.Create(&k).Error; err != nil {
				t.Fatal(err)
			}
			ids = append(ids, k.ID)
		}
		return ids
	}
	premium := mkKeys("pk-", 3)
	basic := mkKeys("bk-", 2)

	m46 := store.Model{ProviderID: p.ID, Name: "glm-4.6", Status: "active"}
	mFlash := store.Model{ProviderID: p.ID, Name: "glm-4.5-flash", Status: "active"}
	st.DB.Create(&m46)
	st.DB.Create(&mFlash)
	for _, id := range premium {
		st.DB.Create(&store.ModelKey{ModelID: m46.ID, KeyID: id})
	}
	for _, id := range basic {
		st.DB.Create(&store.ModelKey{ModelID: mFlash.ID, KeyID: id})
	}

	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m46.ID, Weight: 7})
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: mFlash.ID, Weight: 3})
	return rt.Name
}

// banCombos 给模型全部绑定组合打禁用记录（测试用：替代已退役的模型级状态机）。
func banCombos(t *testing.T, st *store.Store, modelID int64, status string, bannedUntil int64) {
	t.Helper()
	var mks []store.ModelKey
	if err := st.DB.Where("model_id = ?", modelID).Find(&mks).Error; err != nil {
		t.Fatal(err)
	}
	for _, mk := range mks {
		if err := st.DB.Create(&store.ModelKeyBan{
			ModelID: mk.ModelID, KeyID: mk.KeyID,
			Status: status, BannedUntil: bannedUntil,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestWeightedDistribution(t *testing.T) {
	st := newStore(t)
	route := seed(t, st)
	sel := NewSelector(st)
	snap, found, err := sel.LoadSnapshot(route)
	if err != nil || !found {
		t.Fatalf("load snapshot: found=%v err=%v", found, err)
	}
	now := time.Now()
	tried := map[Combo]bool{}
	counts := map[string]int{}
	const n = 10000
	for i := 0; i < n; i++ {
		att, ok := sel.Pick(snap, tried, now, 0)
		if !ok {
			t.Fatal("pick failed")
		}
		counts[att.Model.Name]++
	}
	if counts["glm-4.6"] < 6700 || counts["glm-4.6"] > 7300 {
		t.Fatalf("7:3 distribution broken: %v", counts)
	}
	if counts["glm-4.5-flash"] < 2700 || counts["glm-4.5-flash"] > 3300 {
		t.Fatalf("7:3 distribution broken: %v", counts)
	}
}

func TestRoundRobinWithinModel(t *testing.T) {
	st := newStore(t)
	route := seed(t, st)
	sel := NewSelector(st)
	snap, _, _ := sel.LoadSnapshot(route)
	now := time.Now()
	tried := map[Combo]bool{}
	seen := map[int64]int{}
	for i := 0; i < 30; i++ {
		att, ok := sel.Pick(snap, tried, now, 0)
		if !ok {
			t.Fatal("pick failed")
		}
		if att.Model.Name != "glm-4.6" {
			continue
		}
		seen[att.Key.ID]++
	}
	for id, c := range seen {
		if c < 4 || c > 10 {
			t.Fatalf("round-robin uneven for key %d: %d", id, c)
		}
	}
}

func TestExhaustionAndSkip(t *testing.T) {
	st := newStore(t)
	route := seed(t, st)

	var m store.Model
	st.DB.Where("name = ?", "glm-4.6").First(&m)
	var flash store.Model
	st.DB.Where("name = ?", "glm-4.5-flash").First(&flash)

	sel := NewSelector(st)
	snap, _, _ := sel.LoadSnapshot(route)
	now := time.Now()

	tried := map[Combo]bool{}
	reachedFlash := false
	for {
		att, ok := sel.Pick(snap, tried, now, 0)
		if !ok {
			break
		}
		tried[att.Combo()] = true
		if att.Model.Name != "glm-4.6" {
			reachedFlash = true
		}
	}
	if !reachedFlash {
		t.Fatal("exhausting glm-4.6 keys must transfer to glm-4.5-flash")
	}
	if _, ok := sel.Pick(snap, tried, now, 0); ok {
		t.Fatal("all keys tried: pick must fail")
	}

	// 组合级禁用：glm-4.6 全部组合冷却中 + flash 全部组合永久禁用 → 无候选
	banCombos(t, st, m.ID, "temp_banned", now.Unix()+60)
	banCombos(t, st, flash.ID, "perm_banned", 0)
	snap2, _, _ := sel.LoadSnapshot(route)
	if _, ok := sel.Pick(snap2, map[Combo]bool{}, now, 0); ok {
		t.Fatal("cooldown + disabled combos must yield no candidate")
	}

	// 冷却到期（半开）：glm-4.6 组合恢复可选
	st.DB.Model(&store.ModelKeyBan{}).Where("model_id = ?", m.ID).Update("banned_until", now.Unix()-1)
	snap3, _, _ := sel.LoadSnapshot(route)
	if att, ok := sel.Pick(snap3, map[Combo]bool{}, now, 0); !ok || att.Model.Name != "glm-4.6" {
		t.Fatal("expired cooldown (half-open) must be selectable again")
	}
}

func TestLoadSnapshotUnknownRoute(t *testing.T) {
	st := newStore(t)
	sel := NewSelector(st)
	if _, found, err := sel.LoadSnapshot("nope"); found || err != nil {
		t.Fatalf("expect not-found, got found=%v err=%v", found, err)
	}
}

func TestAffinityLifecycle(t *testing.T) {
	sel := NewSelector(newStore(t))
	now := time.Now()

	if _, ok := sel.Affinity("k", now); ok {
		t.Fatal("empty table must miss")
	}
	sel.SetAffinity("k", 42, time.Minute, now)
	if id, ok := sel.Affinity("k", now); !ok || id != 42 {
		t.Fatalf("within ttl: got id=%d ok=%v", id, ok)
	}
	if _, ok := sel.Affinity("k", now.Add(2*time.Minute)); ok {
		t.Fatal("must expire after ttl")
	}
	if _, ok := sel.Affinity("k", now); ok {
		t.Fatal("expired entry must be lazily removed")
	}

	sel.SetAffinity("k2", 7, -time.Minute, now)
	if _, ok := sel.Affinity("k2", now); ok {
		t.Fatal("non-positive ttl must not record")
	}
}

func TestAffinityOverflowResets(t *testing.T) {
	sel := NewSelector(newStore(t))
	now := time.Now()
	for i := 0; i <= affinityCap; i++ {
		sel.SetAffinity(fmt.Sprintf("k%d", i), int64(i), time.Hour, now)
	}
	sel.affMu.Lock()
	size := len(sel.aff)
	sel.affMu.Unlock()
	expectedMin := affinityCap/2 + 1
	expectedMax := affinityCap/2 + 2
	if size < expectedMin || size > expectedMax {
		t.Fatalf("overflow must evict random half, expected %d-%d, got size %d", expectedMin, expectedMax, size)
	}
}

func TestPickPrefersAffinityModel(t *testing.T) {
	st := newStore(t)
	route := seed(t, st)
	sel := NewSelector(st)
	snap, _, _ := sel.LoadSnapshot(route)
	now := time.Now()

	var flash store.Model
	st.DB.Where("name = ?", "glm-4.5-flash").First(&flash)

	// 首选模型可用：每次都锁定 flash（权重 3:7 下纯随机几乎不可能连续命中）
	for i := 0; i < 50; i++ {
		att, ok := sel.Pick(snap, map[Combo]bool{}, now, flash.ID)
		if !ok || att.Model.ID != flash.ID {
			t.Fatalf("preferred model must win: ok=%v model=%d", ok, att.Model.ID)
		}
	}

	// 首选模型全部组合冷却：无感降级为加权随机
	banCombos(t, st, flash.ID, "temp_banned", now.Unix()+60)
	snap2, _, _ := sel.LoadSnapshot(route)
	att, ok := sel.Pick(snap2, map[Combo]bool{}, now, flash.ID)
	if !ok || att.Model.ID == flash.ID {
		t.Fatalf("cooldown preferred must fall back: ok=%v model=%v", ok, att.Model.Name)
	}

	// 冷却到期（半开）：首选恢复锁定
	st.DB.Model(&store.ModelKeyBan{}).Where("model_id = ?", flash.ID).Update("banned_until", now.Unix()-1)
	snap3, _, _ := sel.LoadSnapshot(route)
	if att, ok := sel.Pick(snap3, map[Combo]bool{}, now, flash.ID); !ok || att.Model.ID != flash.ID {
		t.Fatal("half-open preferred model must win again")
	}
}

func TestPickTransfersSharedKeyAcrossModels(t *testing.T) {
	st := newStore(t)
	p := store.Provider{Name: "ar", BaseURL: "https://example.com"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-shared", Status: "active"}
	if err := st.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	m1 := store.Model{ProviderID: p.ID, Name: "glm-5.3", Status: "active"}
	m2 := store.Model{ProviderID: p.ID, Name: "deepseek-v4-flash", Status: "active"}
	if err := st.DB.Create(&m1).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&m2).Error; err != nil {
		t.Fatal(err)
	}
	st.DB.Create(&store.ModelKey{ModelID: m1.ID, KeyID: k.ID})
	st.DB.Create(&store.ModelKey{ModelID: m2.ID, KeyID: k.ID})
	rt := store.Route{Name: "agentrouter"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m1.ID, Weight: 1})
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m2.ID, Weight: 1})

	sel := NewSelector(st)
	snap, _, err := sel.LoadSnapshot(rt.Name)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tried := map[Combo]bool{}
	att1, ok := sel.Pick(snap, tried, now, 0)
	if !ok {
		t.Fatal("first pick must succeed")
	}
	tried[att1.Combo()] = true
	att2, ok := sel.Pick(snap, tried, now, 0)
	if !ok {
		t.Fatal("shared key must still allow the other model")
	}
	if att2.Model.ID == att1.Model.ID {
		t.Fatalf("second pick must be the other model, both %s", att1.Model.Name)
	}
	if att2.Key.ID != att1.Key.ID {
		t.Fatalf("both hops should reuse the shared key, got %d then %d", att1.Key.ID, att2.Key.ID)
	}
	tried[att2.Combo()] = true
	if _, ok := sel.Pick(snap, tried, now, 0); ok {
		t.Fatal("both combos tried: pick must fail")
	}
}

func TestLoadSnapshotProviderModel(t *testing.T) {
	st := newStore(t)
	p := store.Provider{Name: "openrouter", BaseURL: "https://example.com"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := store.Model{ProviderID: p.ID, Name: "anthropic/claude-3.5-sonnet", Status: "active", Protocol: "completions"}
	if err := st.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-or", Status: "active"}
	if err := st.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID}).Error; err != nil {
		t.Fatal(err)
	}

	sel := NewSelector(st)
	snap, found, err := sel.LoadSnapshot("openrouter/anthropic/claude-3.5-sonnet")
	if err != nil || !found {
		t.Fatalf("load provider/model: found=%v err=%v", found, err)
	}
	if snap.Route.ID != 0 {
		t.Fatalf("direct snapshot Route.ID = %d, want 0", snap.Route.ID)
	}
	if snap.Route.Endpoint != "completions" {
		t.Fatalf("direct snapshot endpoint = %q, want completions", snap.Route.Endpoint)
	}
	if len(snap.Targets) != 1 || snap.Targets[0].ModelID != m.ID {
		t.Fatalf("targets = %+v, want model %d", snap.Targets, m.ID)
	}
	att, ok := sel.Pick(snap, map[Combo]bool{}, time.Now(), 0)
	if !ok {
		t.Fatal("pick must succeed on direct snapshot")
	}
	if att.Model.ID != m.ID || att.Provider.ID != p.ID || att.Key.ID != k.ID {
		t.Fatalf("pick landed on model=%d provider=%d key=%d", att.Model.ID, att.Provider.ID, att.Key.ID)
	}
	if att.Model.Name != "anthropic/claude-3.5-sonnet" {
		t.Fatalf("physical model name = %q", att.Model.Name)
	}
}

func TestLoadSnapshotPrefersExactRouteOverProviderModel(t *testing.T) {
	st := newStore(t)
	p := store.Provider{Name: "zhipu", BaseURL: "https://example.com"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	phys := store.Model{ProviderID: p.ID, Name: "glm-4.6", Status: "active"}
	alias := store.Model{ProviderID: p.ID, Name: "glm-flash", Status: "active"}
	if err := st.DB.Create(&phys).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&alias).Error; err != nil {
		t.Fatal(err)
	}
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-z", Status: "active"}
	if err := st.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	st.DB.Create(&store.ModelKey{ModelID: phys.ID, KeyID: k.ID})
	st.DB.Create(&store.ModelKey{ModelID: alias.ID, KeyID: k.ID})
	rt := store.Route{Name: "zhipu/glm-4.6"}
	if err := st.DB.Create(&rt).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: alias.ID, Weight: 1}).Error; err != nil {
		t.Fatal(err)
	}

	sel := NewSelector(st)
	snap, found, err := sel.LoadSnapshot("zhipu/glm-4.6")
	if err != nil || !found {
		t.Fatalf("load: found=%v err=%v", found, err)
	}
	if snap.Route.ID != rt.ID {
		t.Fatalf("must prefer exact route id=%d, got %d", rt.ID, snap.Route.ID)
	}
	att, ok := sel.Pick(snap, map[Combo]bool{}, time.Now(), 0)
	if !ok || att.Model.ID != alias.ID {
		t.Fatalf("exact route should pick alias model, ok=%v model=%s", ok, att.Model.Name)
	}
}

func TestLoadSnapshotProviderModelUnknown(t *testing.T) {
	st := newStore(t)
	p := store.Provider{Name: "zhipu", BaseURL: "https://example.com"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	sel := NewSelector(st)
	for _, name := range []string{"zhipu/nope", "missing/glm-4.6", "zhipu/", "/glm-4.6"} {
		if _, found, err := sel.LoadSnapshot(name); found || err != nil {
			t.Fatalf("%s: found=%v err=%v, want not-found", name, found, err)
		}
	}
}

func TestLoadSnapshotProviderModelNativeEndpoint(t *testing.T) {
	st := newStore(t)
	p := store.Provider{Name: "anthropic", BaseURL: "https://api.anthropic.com"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := store.Model{ProviderID: p.ID, Name: "claude-sonnet-4", Status: "active", Protocol: "messages", Type: "chat"}
	if err := st.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-ant", Status: "active"}
	if err := st.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})

	sel := NewSelector(st)
	snap, found, err := sel.LoadSnapshot("anthropic/claude-sonnet-4")
	if err != nil || !found {
		t.Fatalf("load: found=%v err=%v", found, err)
	}
	if snap.Route.Endpoint != "messages" {
		t.Fatalf("endpoint = %q, want messages", snap.Route.Endpoint)
	}
}

func TestWeightedKeysWithinModel(t *testing.T) {
	st := newStore(t)
	p := store.Provider{Name: "zhipu", BaseURL: "https://example.com"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	k7 := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-7", Status: "active"}
	k3 := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-3", Status: "active"}
	st.DB.Create(&k7)
	st.DB.Create(&k3)
	m := store.Model{ProviderID: p.ID, Name: "glm-4.6", Status: "active"}
	st.DB.Create(&m)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k7.ID, Weight: 7})
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k3.ID, Weight: 3})
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})

	sel := NewSelector(st)
	snap, _, err := sel.LoadSnapshot(rt.Name)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	counts := map[int64]int{}
	const n = 10000
	for i := 0; i < n; i++ {
		att, ok := sel.Pick(snap, map[Combo]bool{}, now, 0)
		if !ok {
			t.Fatal("pick failed")
		}
		counts[att.Key.ID]++
	}
	if counts[k7.ID] < 6700 || counts[k7.ID] > 7300 {
		t.Fatalf("7:3 key distribution broken: %v", counts)
	}
	if counts[k3.ID] < 2700 || counts[k3.ID] > 3300 {
		t.Fatalf("7:3 key distribution broken: %v", counts)
	}
}

func TestWeightedKeysSkipBanned(t *testing.T) {
	st := newStore(t)
	p := store.Provider{Name: "zhipu", BaseURL: "https://example.com"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	kHot := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-hot", Status: "active"}
	kCold := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-cold", Status: "active"}
	st.DB.Create(&kHot)
	st.DB.Create(&kCold)
	m := store.Model{ProviderID: p.ID, Name: "glm-4.6", Status: "active"}
	st.DB.Create(&m)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: kHot.ID, Weight: 99})
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: kCold.ID, Weight: 1})
	st.DB.Create(&store.ModelKeyBan{
		ModelID: m.ID, KeyID: kHot.ID, Status: "perm_banned", BanReason: "test",
	})
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})

	sel := NewSelector(st)
	snap, _, err := sel.LoadSnapshot(rt.Name)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := 0; i < 20; i++ {
		att, ok := sel.Pick(snap, map[Combo]bool{}, now, 0)
		if !ok {
			t.Fatal("only remaining key must still be pickable")
		}
		if att.Key.ID != kCold.ID {
			t.Fatalf("banned high-weight key must be skipped, got key %d", att.Key.ID)
		}
	}
}

func TestPickModelSkipsExhausted(t *testing.T) {
	st := newStore(t)
	route := seed(t, st)
	sel := NewSelector(st)
	snap, _, _ := sel.LoadSnapshot(route)
	now := time.Now()
	tried := map[Combo]bool{}
	skip := map[int64]bool{}

	m1, ok := sel.PickModel(snap, tried, now, 0, skip)
	if !ok {
		t.Fatal("first model hop must succeed")
	}
	skip[m1.ID] = true
	for {
		att, ok := sel.PickKey(snap, m1, tried, now)
		if !ok {
			break
		}
		tried[att.Combo()] = true
	}
	m2, ok := sel.PickModel(snap, tried, now, 0, skip)
	if !ok {
		t.Fatal("second model hop must succeed after exhausting first")
	}
	if m2.ID == m1.ID {
		t.Fatalf("exhausted model must not be reselected, got %s", m1.Name)
	}
	skip[m2.ID] = true
	for {
		att, ok := sel.PickKey(snap, m2, tried, now)
		if !ok {
			break
		}
		tried[att.Combo()] = true
	}
	if _, ok := sel.PickModel(snap, tried, now, 0, skip); ok {
		t.Fatal("no remaining models: PickModel must fail")
	}
}
