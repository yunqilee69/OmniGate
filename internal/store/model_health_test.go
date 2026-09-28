package store

import (
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestModelHealth(t *testing.T) {
	const now = int64(1700000000)

	keys := []ApiKey{{ID: 1, Name: "k1"}, {ID: 2, Name: "k2"}}
	bans := func(items ...ModelKeyBan) map[int64]ModelKeyBan {
		m := map[int64]ModelKeyBan{}
		for _, b := range items {
			m[b.KeyID] = b
		}
		return m
	}

	tests := []struct {
		name       string
		bound      []ApiKey
		bans       map[int64]ModelKeyBan
		wantStatus string
		wantReason string
		wantStats  ModelKeyStats
		wantFail   int
		wantErr    string
	}{
		{
			name: "未绑定密钥", bound: nil, bans: bans(),
			wantStatus: "no_key", wantReason: "未绑定密钥",
			wantStats: ModelKeyStats{},
		},
		{
			name: "无禁用行即全可用", bound: keys, bans: bans(),
			wantStatus: "active", wantStats: ModelKeyStats{Total: 2, Active: 2},
		},
		{
			name: "部分永久禁用仍可用", bound: keys,
			bans:       bans(ModelKeyBan{KeyID: 1, Status: "perm_banned", FailCount: 3, LastError: "401"}),
			wantStatus: "active", wantStats: ModelKeyStats{Total: 2, Active: 1, Disabled: 1},
			wantFail: 3, wantErr: "401",
		},
		{
			name: "全部永久禁用即 disabled", bound: keys,
			bans: bans(
				ModelKeyBan{KeyID: 1, Status: "perm_banned", FailCount: 3, LastError: "401"},
				ModelKeyBan{KeyID: 2, Status: "perm_banned", FailCount: 5, LastError: "403"},
			),
			wantStatus: "disabled", wantReason: "全部密钥已禁用（组合禁用）",
			wantStats: ModelKeyStats{Total: 2, Disabled: 2},
			wantFail:  5, wantErr: "403", // 取失败次数最多那条的错误
		},
		{
			name: "全部冷却中", bound: keys,
			bans: bans(
				ModelKeyBan{KeyID: 1, Status: "temp_banned", BannedUntil: now + 60},
				ModelKeyBan{KeyID: 2, Status: "temp_banned", BannedUntil: now + 30},
			),
			wantStatus: "cooldown", wantReason: "全部密钥冷却中",
			wantStats: ModelKeyStats{Total: 2, Cooldown: 2},
		},
		{
			name: "临时禁用已到期算半开可用", bound: keys,
			bans:       bans(ModelKeyBan{KeyID: 1, Status: "temp_banned", BannedUntil: now - 1}),
			wantStatus: "active", wantStats: ModelKeyStats{Total: 2, Active: 2},
		},
		{
			name: "一禁用一冷却无活跃密钥", bound: keys,
			bans: bans(
				ModelKeyBan{KeyID: 1, Status: "perm_banned"},
				ModelKeyBan{KeyID: 2, Status: "temp_banned", BannedUntil: now + 60},
			),
			wantStatus: "no_key", wantReason: "无活跃密钥",
			wantStats: ModelKeyStats{Total: 2, Disabled: 1, Cooldown: 1},
		},
		{
			name: "绑定关系指向不存在的密钥视作无禁用", bound: []ApiKey{{ID: 9, Name: "k9"}}, bans: bans(),
			wantStatus: "active", wantStats: ModelKeyStats{Total: 1, Active: 1},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, reason, stats, failCount, _, lastError := ModelHealth(now, tt.bound, tt.bans)
			if status != tt.wantStatus {
				t.Errorf("status = %q, want %q", status, tt.wantStatus)
			}
			if reason != tt.wantReason {
				t.Errorf("reason = %q, want %q", reason, tt.wantReason)
			}
			if stats != tt.wantStats {
				t.Errorf("stats = %+v, want %+v", stats, tt.wantStats)
			}
			if failCount != tt.wantFail {
				t.Errorf("failCount = %d, want %d", failCount, tt.wantFail)
			}
			if lastError != tt.wantErr {
				t.Errorf("lastError = %q, want %q", lastError, tt.wantErr)
			}
		})
	}
}

// TestLoadModelHealthSnapshot 验证「模型→密钥」「模型→禁用」映射与提供商名解析。
func TestLoadModelHealthSnapshot(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	p1 := &Provider{Name: "zhipu", BaseURL: "https://a.invalid"}
	p2 := &Provider{Name: "openai", BaseURL: "https://b.invalid"}
	for _, p := range []*Provider{p1, p2} {
		if err := st.DB.Create(p).Error; err != nil {
			t.Fatal(err)
		}
	}
	m1 := &Model{ProviderID: p1.ID, Name: "glm", Type: "chat", Protocol: "completions"}
	m2 := &Model{ProviderID: p2.ID, Name: "gpt", Type: "chat", Protocol: "completions"}
	for _, m := range []*Model{m1, m2} {
		if err := st.DB.Create(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	k1 := &ApiKey{ProviderID: p1.ID, Name: "k1", KeyValue: "sk-1"}
	k2 := &ApiKey{ProviderID: p1.ID, Name: "k2", KeyValue: "sk-2"}
	k3 := &ApiKey{ProviderID: p2.ID, Name: "k3", KeyValue: "sk-3"}
	for _, k := range []*ApiKey{k1, k2, k3} {
		if err := st.DB.Create(k).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, mk := range []ModelKey{
		{ModelID: m1.ID, KeyID: k1.ID, Weight: 1},
		{ModelID: m1.ID, KeyID: k2.ID, Weight: 1},
		{ModelID: m2.ID, KeyID: k3.ID, Weight: 1},
	} {
		if err := st.DB.Create(&mk).Error; err != nil {
			t.Fatal(err)
		}
	}
	// m1 的两把密钥全禁用 → disabled；同时挂一条指向已解绑密钥的禁用行，不应影响 m1 统计
	for _, kid := range []int64{k1.ID, k2.ID} {
		if err := st.DB.Create(&ModelKeyBan{ModelID: m1.ID, KeyID: kid, Status: "perm_banned", FailCount: 3}).Error; err != nil {
			t.Fatal(err)
		}
	}

	snap, err := st.LoadModelHealth()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 || len(snap.Keys) != 3 {
		t.Fatalf("snapshot 规模不对: models=%d keys=%d", len(snap.Models), len(snap.Keys))
	}
	if got := len(snap.KeysByModel[m1.ID]); got != 2 {
		t.Fatalf("m1 应绑定 2 把密钥，实际 %d", got)
	}
	if got := len(snap.KeysByModel[m2.ID]); got != 1 {
		t.Fatalf("m2 应绑定 1 把密钥，实际 %d", got)
	}
	if snap.ProviderName(m1.ProviderID) != "zhipu" || snap.ProviderName(999) != "" {
		t.Fatalf("provider 名解析不对: %q / %q", snap.ProviderName(m1.ProviderID), snap.ProviderName(999))
	}

	status, _, stats, _, _, _ := snap.StatusOf(m1.ID)
	if status != "disabled" || stats.Disabled != 2 || stats.Total != 2 {
		t.Fatalf("m1 应为 disabled 且 2/2 禁用，实际 %s %+v", status, stats)
	}
	if status, _, _, _, _, _ := snap.StatusOf(m2.ID); status != "active" {
		t.Fatalf("m2 应为 active，实际 %s", status)
	}

	// 禁用行属于未绑定密钥时不参与统计
	if err := st.DB.Create(&ModelKeyBan{ModelID: m2.ID, KeyID: k1.ID, Status: "perm_banned"}).Error; err != nil {
		t.Fatal(err)
	}
	snap2, err := st.LoadModelHealth()
	if err != nil {
		t.Fatal(err)
	}
	if status, _, _, _, _, _ := snap2.StatusOf(m2.ID); status != "active" {
		t.Fatalf("未绑定密钥的禁用行不应影响模型状态，实际 %s", status)
	}
}

// TestOpenMigratesLegacyModelNotifiedStatus 验证老库补列：notified_status 补齐且既有行不丢。
func TestOpenMigratesLegacyModelNotifiedStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-model.db")
	raw, err := gorm.Open(sqlite.Open(path+"?_pragma=busy_timeout(5000)&mode=rwc"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if err := raw.Exec(`
CREATE TABLE model (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_id INTEGER NOT NULL,
  name TEXT NOT NULL,
  type TEXT NOT NULL DEFAULT 'chat',
  protocol TEXT NOT NULL DEFAULT 'completions',
  api_path TEXT NOT NULL DEFAULT '',
  body_override TEXT NOT NULL DEFAULT '',
  input_price REAL NOT NULL DEFAULT 0,
  cached_price REAL NOT NULL DEFAULT 0,
  output_price REAL NOT NULL DEFAULT 0,
  per_call_price REAL NOT NULL DEFAULT 0,
  billing_mode TEXT NOT NULL DEFAULT 'token',
  price_currency TEXT NOT NULL DEFAULT 'USD',
  status TEXT NOT NULL DEFAULT 'active',
  fail_count INTEGER NOT NULL DEFAULT 0,
  cooldown_until INTEGER NOT NULL DEFAULT 0,
  disable_reason TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at INTEGER,
  updated_at INTEGER
)`).Error; err != nil {
		t.Fatalf("create legacy model: %v", err)
	}
	if err := raw.Exec(`INSERT INTO model (provider_id, name, status) VALUES (1, 'glm-4.6', 'active')`).Error; err != nil {
		t.Fatalf("seed legacy model: %v", err)
	}
	sqlDB, err := raw.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if !st.DB.Migrator().HasColumn(&Model{}, "notified_status") {
		t.Fatal("column notified_status missing after Open")
	}
	var m Model
	if err := st.DB.Where("name = ?", "glm-4.6").First(&m).Error; err != nil {
		t.Fatalf("legacy row lost: %v", err)
	}
	if m.NotifiedStatus != "" {
		t.Errorf("notified_status 应默认为空串，实际 %q", m.NotifiedStatus)
	}
	// 补列后写入/清空都能正常工作
	if err := st.SetModelNotifiedStatus(m.ID, "disabled"); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.First(&m, m.ID).Error; err != nil {
		t.Fatal(err)
	}
	if m.NotifiedStatus != "disabled" {
		t.Fatalf("补列后写入失败: %q", m.NotifiedStatus)
	}
}

// TestLoadModelHealthIgnoresCrossProviderKeys 锁与路由选择一致的口径：跨提供商的密钥绑定
// 不算数（router.Selector 只收 key.ProviderID == model.ProviderID 的绑定）。少了这层过滤，
// 模型会被判成 active，而路由那边一个密钥都选不出来——健康页/通知与实际可用性相反。
func TestLoadModelHealthIgnoresCrossProviderKeys(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	pA := &Provider{Name: "a", BaseURL: "https://a.invalid"}
	pB := &Provider{Name: "b", BaseURL: "https://b.invalid"}
	for _, p := range []*Provider{pA, pB} {
		if err := st.DB.Create(p).Error; err != nil {
			t.Fatal(err)
		}
	}
	m := &Model{ProviderID: pA.ID, Name: "m", Type: "chat", Protocol: "completions"}
	if err := st.DB.Create(m).Error; err != nil {
		t.Fatal(err)
	}
	foreign := &ApiKey{ProviderID: pB.ID, Name: "foreign", KeyValue: "sk-x"}
	if err := st.DB.Create(foreign).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&ModelKey{ModelID: m.ID, KeyID: foreign.ID, Weight: 1}).Error; err != nil {
		t.Fatal(err)
	}

	snap, err := st.LoadModelHealthAt(1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(snap.KeysByModel[m.ID]); got != 0 {
		t.Fatalf("跨提供商绑定不应计入，实际 %d 把", got)
	}
	if status, _, _, _, _, _ := snap.StatusOf(m.ID); status != "no_key" {
		t.Fatalf("没有同提供商密钥的模型应为 no_key，实际 %s", status)
	}
}

// TestLoadModelHealthAtUsesInjectedClock 冷却到期与否只看传入的时刻。用真实时钟的话，
// 通知扫描注入的时钟与判定时钟不一致，cooldown 相关用例实际考的是「冷却已到期」。
func TestLoadModelHealthAtUsesInjectedClock(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	p := &Provider{Name: "p", BaseURL: "https://a.invalid"}
	if err := st.DB.Create(p).Error; err != nil {
		t.Fatal(err)
	}
	m := &Model{ProviderID: p.ID, Name: "m", Type: "chat", Protocol: "completions"}
	if err := st.DB.Create(m).Error; err != nil {
		t.Fatal(err)
	}
	k := &ApiKey{ProviderID: p.ID, Name: "k", KeyValue: "sk-1"}
	if err := st.DB.Create(k).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&ModelKey{ModelID: m.ID, KeyID: k.ID, Weight: 1}).Error; err != nil {
		t.Fatal(err)
	}
	const now = int64(1700000000)
	if err := st.DB.Create(&ModelKeyBan{
		ModelID: m.ID, KeyID: k.ID, Status: "temp_banned", BannedUntil: now + 60,
	}).Error; err != nil {
		t.Fatal(err)
	}

	statusAt := func(at int64) string {
		snap, err := st.LoadModelHealthAt(at)
		if err != nil {
			t.Fatal(err)
		}
		status, _, _, _, _, _ := snap.StatusOf(m.ID)
		return status
	}
	if got := statusAt(now); got != "cooldown" {
		t.Errorf("注入时钟在冷却期内: got %s, want cooldown", got)
	}
	if got := statusAt(now + 61); got != "active" {
		t.Errorf("注入时钟在冷却到期后: got %s, want active", got)
	}
}
