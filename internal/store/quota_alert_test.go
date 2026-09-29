package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestEffectiveWarnPct(t *testing.T) {
	tests := []struct {
		name      string
		vkPct     int
		globalPct int
		want      int
	}{
		{"per-key overrides global", 90, 80, 90},
		{"zero inherits global", 0, 75, 75},
		{"zero inherits default when global unset", 0, 0, DefaultWarnPct},
		{"negative global falls back to default", 0, -1, DefaultWarnPct},
		{"per-key wins over unset global", 60, 0, 60},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vk := &VirtualKey{WarnThresholdPct: tt.vkPct}
			if got := EffectiveWarnPct(vk, tt.globalPct); got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}

	if got := EffectiveWarnPct(nil, 0); got != DefaultWarnPct {
		t.Errorf("nil vk: got %d, want %d", got, DefaultWarnPct)
	}
}

func TestAlertLevelOf(t *testing.T) {
	tests := []struct {
		name  string
		used  float64
		total float64
		warn  int
		want  int
	}{
		{"unlimited budget stays normal", 100, 0, 80, AlertLevelOK},
		{"no usage", 0, 10, 80, AlertLevelOK},
		{"below threshold", 7.9, 10, 80, AlertLevelOK},
		{"exactly at threshold", 8, 10, 80, AlertLevelWarn},
		{"above threshold", 9.5, 10, 80, AlertLevelWarn},
		{"exactly at budget", 10, 10, 80, AlertLevelExceeded},
		{"above budget", 12, 10, 80, AlertLevelExceeded},
		// 浮点累加常见的 9.999… 情形按预警处理，与 CheckVKBudget 的 >= 口径一致：
		// 硬限此时并未触发，通知说「超限」就是误报。
		{"float noise just under budget", 9.999999999999998, 10, 80, AlertLevelWarn},
		{"custom threshold boundary", 5, 10, 50, AlertLevelWarn},
		{"custom threshold not reached", 4.99, 10, 50, AlertLevelOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vk := &VirtualKey{DailyUsedUSD: tt.used, DailyBudgetUSD: tt.total, DailyWindow: DayKey(time.Now().Unix())}
			if got := AlertLevelOf(vk, tt.warn); got != tt.want {
				t.Errorf("AlertLevelOf(%v/%v, %d) = %d, want %d", tt.used, tt.total, tt.warn, got, tt.want)
			}
		})
	}
	if got := AlertLevelOf(nil, 80); got != AlertLevelOK {
		t.Errorf("nil vk: got %d, want %d", got, AlertLevelOK)
	}
}

// TestAlertLevelMatchesBudgetGate 锁定档位判定与硬限判定同口径：
// 报超限当且仅当 CheckVKBudget 会拒绝请求，否则告警文案会与实际放行行为打架。
func TestAlertLevelMatchesBudgetGate(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	used := []float64{0, 7.9, 8, 9.999999999999998, 10, 12}
	for _, u := range used {
		today := DayKey(time.Now().Unix())
		vk := &VirtualKey{Name: "gate", Status: "active", DailyBudgetUSD: 10, DailyUsedUSD: u, DailyWindow: today}
		if err := db.CreateVirtualKey(vk); err != nil {
			t.Fatal(err)
		}
		reported := AlertLevelOf(vk, 80) == AlertLevelExceeded
		rejected := errors.Is(db.CheckVKBudget(vk), ErrVKBudgetExceeded)
		if reported != rejected {
			t.Errorf("used=%v: AlertLevelOf 报超限=%v 但 CheckVKBudget 拒绝=%v", u, reported, rejected)
		}
		db.DeleteVirtualKey(vk.ID)
	}
}

func TestListVirtualKeysWithBudget(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	rows := []VirtualKey{
		{Name: "limited", DailyBudgetUSD: 10},
		{Name: "unlimited"},
		{Name: "negative", DailyBudgetUSD: -1},
	}
	for i := range rows {
		if err := db.CreateVirtualKey(&rows[i]); err != nil {
			t.Fatal(err)
		}
	}

	got, err := db.ListVirtualKeysWithBudget()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "limited" {
		t.Fatalf("want only limited key, got %+v", got)
	}
}

func TestSetVKNotifiedLevel(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	vk := &VirtualKey{Name: "n", DailyBudgetUSD: 10}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	if err := db.SetVKNotifiedLevel(vk.ID, AlertLevelExceeded, 1700000000); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetVirtualKey(vk.ID)
	if got.NotifiedLevel != AlertLevelExceeded || got.NotifiedAt != 1700000000 {
		t.Fatalf("notified state not persisted: %+v", got)
	}

	// 归零必须写进去（Updates(map) 不会被零值跳过）
	if err := db.SetVKNotifiedLevel(vk.ID, AlertLevelOK, 0); err != nil {
		t.Fatal(err)
	}
	got, _ = db.GetVirtualKey(vk.ID)
	if got.NotifiedLevel != 0 || got.NotifiedAt != 0 {
		t.Fatalf("notified state not cleared: %+v", got)
	}
}

// TestUpdateVirtualKeyRearmsAlertState 覆盖「提额/改阈值后重新武装」：
// 配额或阈值变化时已通知档位归零，只改名称/状态/授权时保持不变。
func TestUpdateVirtualKeyRearmsAlertState(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(vk *VirtualKey)
		wantLevel int
	}{
		{"raise daily budget rearms", func(vk *VirtualKey) { vk.DailyBudgetUSD = 20 }, 0},
		{"lower daily budget rearms", func(vk *VirtualKey) { vk.DailyBudgetUSD = 5 }, 0},
		{"raise monthly budget rearms", func(vk *VirtualKey) { vk.MonthlyBudgetUSD = 30 }, 0},
		{"change threshold rearms", func(vk *VirtualKey) { vk.WarnThresholdPct = 90 }, 0},
		{"rename keeps state", func(vk *VirtualKey) { vk.Name = "renamed" }, AlertLevelExceeded},
		{"disable keeps state", func(vk *VirtualKey) { vk.Status = "disabled" }, AlertLevelExceeded},
		{"rph change keeps state", func(vk *VirtualKey) { vk.RPHLimit = 5 }, AlertLevelExceeded},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := setupTestDB(t)
			defer db.Close()

			vk := &VirtualKey{Name: "base", Status: "active", DailyBudgetUSD: 10, DailyUsedUSD: 10, DailyWindow: DayKey(time.Now().Unix())}
			if err := db.CreateVirtualKey(vk); err != nil {
				t.Fatal(err)
			}
			if err := db.SetVKNotifiedLevel(vk.ID, AlertLevelExceeded, 1700000000); err != nil {
				t.Fatal(err)
			}

			tt.mutate(vk)
			if err := db.UpdateVirtualKey(vk); err != nil {
				t.Fatal(err)
			}

			got, err := db.GetVirtualKey(vk.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.NotifiedLevel != tt.wantLevel {
				t.Errorf("NotifiedLevel = %d, want %d (%+v)", got.NotifiedLevel, tt.wantLevel, got)
			}
			if tt.wantLevel == 0 && got.NotifiedAt != 0 {
				t.Errorf("NotifiedAt should be cleared too, got %d", got.NotifiedAt)
			}
			if tt.wantLevel != 0 && got.NotifiedAt != 1700000000 {
				t.Errorf("NotifiedAt should survive, got %d", got.NotifiedAt)
			}
		})
	}
}

func TestUpdateVirtualKeyPersistsWarnThresholdPct(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	vk := &VirtualKey{Name: "t", Status: "active", DailyBudgetUSD: 10, WarnThresholdPct: 95}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetVirtualKey(vk.ID)
	if got.WarnThresholdPct != 95 {
		t.Fatalf("warn_threshold_pct want 95, got %d", got.WarnThresholdPct)
	}

	got.WarnThresholdPct = 0 // 回到继承全局
	if err := db.UpdateVirtualKey(got); err != nil {
		t.Fatal(err)
	}
	again, _ := db.GetVirtualKey(vk.ID)
	if again.WarnThresholdPct != 0 {
		t.Fatalf("warn_threshold_pct want 0 after update, got %d", again.WarnThresholdPct)
	}
}

func TestResetVirtualKeyBudgetClearsAlertState(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	vk := &VirtualKey{Name: "r", Status: "active", DailyBudgetUSD: 10, DailyUsedUSD: 10, MonthlyUsedUSD: 10, TotalRequests: 3}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	if err := db.SetVKNotifiedLevel(vk.ID, AlertLevelExceeded, 1700000000); err != nil {
		t.Fatal(err)
	}
	if err := db.ResetVirtualKeyBudget(vk.ID); err != nil {
		t.Fatal(err)
	}

	got, _ := db.GetVirtualKey(vk.ID)
	if got.DailyUsedUSD != 0 || got.MonthlyUsedUSD != 0 {
		t.Errorf("window usage want 0, got daily=%v monthly=%v", got.DailyUsedUSD, got.MonthlyUsedUSD)
	}
	if got.NotifiedLevel != 0 || got.NotifiedAt != 0 {
		t.Errorf("alert state must be re-armed on reset: %+v", got)
	}
	if got.TotalRequests != 3 {
		t.Errorf("reset-budget must not clear total_requests: %+v", got)
	}
}

func TestNotifyChannelCRUD(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	enabled := &NotifyChannel{Name: "ops", Type: "feishu", URL: "https://example.com/hook", Enabled: true}
	disabled := &NotifyChannel{Name: "muted", Type: "webhook", URL: "https://example.com/b", Enabled: false}
	for _, ch := range []*NotifyChannel{enabled, disabled} {
		if err := db.CreateNotifyChannel(ch); err != nil {
			t.Fatal(err)
		}
	}

	all, err := db.ListNotifyChannels()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("list want 2, got %d", len(all))
	}

	onlyEnabled, err := db.ListEnabledNotifyChannels()
	if err != nil {
		t.Fatal(err)
	}
	if len(onlyEnabled) != 1 || onlyEnabled[0].Name != "ops" {
		t.Fatalf("enabled filter wrong: %+v", onlyEnabled)
	}

	// 更新配置不应抹掉最近投递结果
	if err := db.TouchNotifyChannelResult(enabled.ID, "ok", "", 1700000000); err != nil {
		t.Fatal(err)
	}
	enabled.Name = "ops-renamed"
	enabled.Enabled = false
	if err := db.UpdateNotifyChannel(enabled); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetNotifyChannel(enabled.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "ops-renamed" || got.Enabled {
		t.Errorf("config not updated: %+v", got)
	}
	if got.LastStatus != "ok" || got.LastSentAt != 1700000000 {
		t.Errorf("delivery result must survive config update: %+v", got)
	}

	if err := db.DeleteNotifyChannel(disabled.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetNotifyChannel(disabled.ID); err == nil {
		t.Error("channel should be gone")
	}
}

// TestOpenMigratesLegacyVirtualKeyAlertState 验证老库补列：三列补齐且既有行不丢。
func TestOpenMigratesLegacyVirtualKeyAlertState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-vk.db")
	raw, err := gorm.Open(sqlite.Open(path+"?_pragma=busy_timeout(5000)&mode=rwc"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if err := raw.Exec(`
CREATE TABLE virtual_key (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  key_value TEXT NOT NULL,
  name TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active',
  rpm_limit INTEGER NOT NULL DEFAULT 0,
  total_budget_usd REAL NOT NULL DEFAULT 0,
  used_usd REAL NOT NULL DEFAULT 0,
  allowed_routes TEXT NOT NULL DEFAULT '',
  total_requests INTEGER NOT NULL DEFAULT 0,
  last_used_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER,
  updated_at INTEGER
)`).Error; err != nil {
		t.Fatalf("create legacy virtual_key: %v", err)
	}
	if err := raw.Exec(`INSERT INTO virtual_key (key_value, name, total_budget_usd, used_usd)
		VALUES ('vk-legacy', 'legacy', 10, 4)`).Error; err != nil {
		t.Fatalf("seed legacy vk: %v", err)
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

	for _, col := range []string{
		"warn_threshold_pct", "notified_level", "notified_at",
		"rph_limit", "concurrency_limit",
		"daily_budget_usd", "daily_used_usd", "daily_window",
		"monthly_budget_usd", "monthly_used_usd", "monthly_window",
	} {
		if !st.DB.Migrator().HasColumn(&VirtualKey{}, col) {
			t.Fatalf("column %s missing after Open", col)
		}
	}

	var vk VirtualKey
	if err := st.DB.Where("name = ?", "legacy").First(&vk).Error; err != nil {
		t.Fatalf("legacy row lost: %v", err)
	}
	if vk.DailyBudgetUSD != 0 || vk.DailyUsedUSD != 0 {
		t.Errorf("legacy values must survive: %+v", vk)
	}
	if vk.WarnThresholdPct != 0 || vk.NotifiedLevel != 0 || vk.NotifiedAt != 0 {
		t.Errorf("new columns must default to 0: %+v", vk)
	}
}

// TestRearmInheritedQuotaAlerts 全局阈值上调后，只有「继承全局」的密钥需要重新武装：
// 带自身阈值的密钥不受影响，不该被白白清掉去重态（会重复提醒）。
func TestRearmInheritedQuotaAlerts(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	inherited := &VirtualKey{Name: "inherited", DailyBudgetUSD: 10, WarnThresholdPct: 0}
	own := &VirtualKey{Name: "own", DailyBudgetUSD: 10, WarnThresholdPct: 50}
	clean := &VirtualKey{Name: "clean", DailyBudgetUSD: 10, WarnThresholdPct: 0}
	for _, vk := range []*VirtualKey{inherited, own, clean} {
		if err := db.CreateVirtualKey(vk); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetVKNotifiedLevel(inherited.ID, AlertLevelWarn, 1700000000); err != nil {
		t.Fatal(err)
	}
	if err := db.SetVKNotifiedLevel(own.ID, AlertLevelWarn, 1700000000); err != nil {
		t.Fatal(err)
	}

	if err := db.RearmInheritedQuotaAlerts(); err != nil {
		t.Fatal(err)
	}

	got, _ := db.GetVirtualKey(inherited.ID)
	if got.NotifiedLevel != 0 || got.NotifiedAt != 0 {
		t.Errorf("继承全局阈值的密钥应被重新武装: %+v", got)
	}
	got, _ = db.GetVirtualKey(own.ID)
	if got.NotifiedLevel != AlertLevelWarn {
		t.Errorf("自带阈值的密钥不该被清（会重复提醒）: %+v", got)
	}
	got, _ = db.GetVirtualKey(clean.ID)
	if got.NotifiedLevel != 0 {
		t.Errorf("从未通知过的密钥保持 0: %+v", got)
	}
}

// TestSetVKNotifiedLevelIfGuardsStaleRead 锁定「只覆盖读到的那份值」的 CAS 语义：
// 扫描期间管理员提额触发了重新武装，扫描不能再拿陈旧的档位把去重态写回去。
func TestSetVKNotifiedLevelIfGuardsStaleRead(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	vk := &VirtualKey{Name: "n", DailyBudgetUSD: 10, Status: "active"}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	// 扫描读到的快照：已通知到超限档，时间 t1
	if err := db.SetVKNotifiedLevel(vk.ID, AlertLevelExceeded, 1700000000); err != nil {
		t.Fatal(err)
	}

	// 没被打断时正常推进
	ok, err := db.SetVKNotifiedLevelIf(vk.ID, AlertLevelExceeded, 1700000000, AlertLevelExceeded, 1700000060)
	if err != nil || !ok {
		t.Fatalf("无并发改写时应写入成功: ok=%v err=%v", ok, err)
	}
	got, _ := db.GetVirtualKey(vk.ID)
	if got.NotifiedAt != 1700000060 {
		t.Fatalf("notified_at = %d, want 1700000060", got.NotifiedAt)
	}

	// 模拟扫描期间的重新武装：值被改成 (0,0)，扫描仍持旧读数 → 必须落空
	if err := db.SetVKNotifiedLevel(vk.ID, AlertLevelOK, 0); err != nil {
		t.Fatal(err)
	}
	ok, err = db.SetVKNotifiedLevelIf(vk.ID, AlertLevelExceeded, 1700000060, AlertLevelExceeded, 1700000120)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("去重态已被并发改写，陈旧写入必须落空")
	}
	got, _ = db.GetVirtualKey(vk.ID)
	if got.NotifiedLevel != AlertLevelOK || got.NotifiedAt != 0 {
		t.Fatalf("重新武装的结果被覆盖: %+v", got)
	}
}
