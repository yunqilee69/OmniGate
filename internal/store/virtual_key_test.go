package store

import (
	"errors"
	"os"
	"testing"
	"time"
)

func setupTestDB(t *testing.T) *Store {
	t.Helper()
	f, err := os.CreateTemp("", "omnigate-test-*.db")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestGenerateVKToken(t *testing.T) {
	token := GenerateVKToken()
	if len(token) != 35 {
		t.Errorf("token length = %d, want 35 (vk- + 16-byte hex): %s", len(token), token)
	}
	if token[:3] != "vk-" {
		t.Errorf("token should start with vk-: %s", token)
	}

	// 生成两个 token 应该不同
	token2 := GenerateVKToken()
	if token == token2 {
		t.Errorf("tokens should be unique")
	}
}

func TestVirtualKeyCRUD(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Create
	vk := &VirtualKey{
		Name:             "test-key",
		Status:           "active",
		RPHLimit:         100,
		ConcurrencyLimit: 4,
		DailyBudgetUSD:   10.0,
		AllowedRoutes:    `[1,2]`,
	}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if vk.ID == 0 {
		t.Error("id should be set")
	}
	if vk.KeyValue[:3] != "vk-" {
		t.Errorf("key_value should start with vk-: %s", vk.KeyValue)
	}

	// Get by value
	vk2, err := db.GetVirtualKeyByValue(vk.KeyValue)
	if err != nil {
		t.Fatalf("get by value failed: %v", err)
	}
	if vk2.Name != "test-key" {
		t.Errorf("name mismatch: %s", vk2.Name)
	}

	// Get by ID
	vk3, err := db.GetVirtualKey(vk.ID)
	if err != nil {
		t.Fatalf("get by id failed: %v", err)
	}
	if vk3.KeyValue != vk.KeyValue {
		t.Error("key_value mismatch")
	}

	// List
	all, err := db.ListVirtualKeys()
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if len(all) != 1 {
		t.Errorf("expected 1 key, got %d", len(all))
	}

	// Update
	vk.Name = "updated"
	vk.RPHLimit = 200
	if err := db.UpdateVirtualKey(vk); err != nil {
		t.Fatalf("update failed: %v", err)
	}

	vk4, _ := db.GetVirtualKey(vk.ID)
	if vk4.Name != "updated" || vk4.RPHLimit != 200 {
		t.Error("update not reflected")
	}

	// Delete
	if err := db.DeleteVirtualKey(vk.ID); err != nil {
		t.Fatalf("delete failed: %v", err)
	}

	_, err = db.GetVirtualKey(vk.ID)
	if err == nil {
		t.Error("should not find deleted key")
	}
}

func TestUpdateVirtualKeyPreservesUsedUSD(t *testing.T) {
	db := setupTestDB(t)
	vk := &VirtualKey{Name: "orig", Status: "active", RPHLimit: 10, DailyBudgetUSD: 5, DailyUsedUSD: 1.25, TotalRequests: 7, LastUsedAt: 100}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	if err := db.DB.Model(&VirtualKey{}).Where("id = ?", vk.ID).Updates(map[string]any{
		"daily_used_usd": 3.5, "total_requests": 9, "last_used_at": 200,
	}).Error; err != nil {
		t.Fatal(err)
	}
	stale := *vk
	stale.Name = "renamed"
	stale.DailyUsedUSD = 1.25
	stale.TotalRequests = 7
	stale.LastUsedAt = 100
	if err := db.UpdateVirtualKey(&stale); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetVirtualKey(vk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "renamed" {
		t.Fatalf("name not updated: %+v", got)
	}
	if got.DailyUsedUSD != 3.5 || got.TotalRequests != 9 || got.LastUsedAt != 200 {
		t.Fatalf("usage columns must survive config update: %+v", got)
	}
}

func TestResetVirtualKeyBudget(t *testing.T) {
	db := setupTestDB(t)
	vk := &VirtualKey{Name: "b", Status: "active", DailyUsedUSD: 4.2, MonthlyUsedUSD: 9, TotalRequests: 3}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	if err := db.ResetVirtualKeyBudget(vk.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetVirtualKey(vk.ID)
	if got.DailyUsedUSD != 0 || got.MonthlyUsedUSD != 0 {
		t.Fatalf("window usage want 0, got daily=%v monthly=%v", got.DailyUsedUSD, got.MonthlyUsedUSD)
	}
	if got.TotalRequests != 3 {
		t.Fatalf("reset-budget must not clear total_requests: %+v", got)
	}
}

func TestCheckVKAuth(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	vk := &VirtualKey{Name: "test", Status: "active"}
	db.CreateVirtualKey(vk)

	tests := []struct {
		name     string
		keyValue string
		wantErr  error
	}{
		{"valid", vk.KeyValue, nil},
		{"not found", "vk-invalid", ErrVKNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := db.CheckVKAuth(tt.keyValue)
			if err != tt.wantErr {
				t.Errorf("expected %v, got %v", tt.wantErr, err)
			}
		})
	}

	// Test disabled key
	vk.Status = "disabled"
	db.UpdateVirtualKey(vk)
	_, err := db.CheckVKAuth(vk.KeyValue)
	if err != ErrVKDisabled {
		t.Errorf("expected ErrVKDisabled, got %v", err)
	}
}

func TestCheckVKRouteAccess(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	tests := []struct {
		name          string
		allowedRoutes string
		checkRouteID  int64
		wantErr       error
	}{
		{"empty allows all", "", 1, nil},
		{"empty array allows all", "[]", 1, nil},
		{"route in list", `[1,2]`, 1, nil},
		{"route not in list", `[1,2]`, 3, ErrVKAccessDenied},
		{"direct model denied when allowlist set", `[1,2]`, 0, ErrVKAccessDenied},
		{"direct model allowed when unrestricted", "[]", 0, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vk := &VirtualKey{
				Name:          "test",
				Status:        "active",
				AllowedRoutes: tt.allowedRoutes,
			}
			db.CreateVirtualKey(vk)
			defer db.DeleteVirtualKey(vk.ID)

			err := db.CheckVKRouteAccess(vk, tt.checkRouteID)
			if err != tt.wantErr {
				t.Errorf("expected %v, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestCheckVKBudget(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	today := DayKey(time.Now().Unix())

	tests := []struct {
		name    string
		daily   float64
		monthly float64
		usedDay float64
		usedMon float64
		wantErr error
	}{
		{"no limit", 0, 0, 100, 100, nil},
		{"under both", 100, 500, 50, 200, nil},
		{"daily at budget", 100, 0, 100, 0, ErrVKBudgetDay},
		{"daily over", 100, 500, 150, 150, ErrVKBudgetDay},
		{"monthly at budget", 0, 100, 0, 100, ErrVKBudgetMonth},
		{"monthly over while daily ok", 200, 100, 50, 150, ErrVKBudgetMonth},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vk := &VirtualKey{
				Name: "test", Status: "active",
				DailyBudgetUSD: tt.daily, DailyUsedUSD: tt.usedDay, DailyWindow: today,
				MonthlyBudgetUSD: tt.monthly, MonthlyUsedUSD: tt.usedMon, MonthlyWindow: MonthKey(time.Now()),
			}
			db.CreateVirtualKey(vk)
			defer db.DeleteVirtualKey(vk.ID)

			err := db.CheckVKBudget(vk)
			if !errors.Is(err, tt.wantErr) || (tt.wantErr != nil && err != tt.wantErr) {
				t.Errorf("expected %v, got %v", tt.wantErr, err)
			}
		})
	}
}

// TestCheckVKBudgetRolloversStaleWindow 昨天用满的日限额不能挡住今天：
// 预检必须先把过期窗口归零再比较，并把归零后的用量写回调用方的快照。
func TestCheckVKBudgetRolloversStaleWindow(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	yesterday := DayKey(time.Now().Add(-48 * time.Hour).Unix())
	vk := &VirtualKey{
		Name: "stale", Status: "active",
		DailyBudgetUSD: 10, DailyUsedUSD: 10, DailyWindow: yesterday,
	}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	if err := db.CheckVKBudget(vk); err != nil {
		t.Fatalf("expired window must not reject, err=%v", err)
	}
	if vk.DailyUsedUSD != 0 {
		t.Fatalf("snapshot should show rolled-over usage, got %v", vk.DailyUsedUSD)
	}
	got, _ := db.GetVirtualKey(vk.ID)
	if got.DailyUsedUSD != 0 || got.DailyWindow != DayKey(time.Now().Unix()) {
		t.Fatalf("rollover must persist: %+v", got)
	}
}

// TestVKSpendScopesToKey 金额历史只计这把密钥的成功且非估算费用：
// 失败、估算、别的密钥都不能进图。日与月两种粒度都要落到当前窗口。
func TestVKSpendScopesToKey(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	now := time.Now()
	mine := &VirtualKey{Name: "mine", Status: "active"}
	other := &VirtualKey{Name: "other", Status: "active"}
	db.CreateVirtualKey(mine)
	db.CreateVirtualKey(other)

	rows := []RequestLog{
		{RequestID: "ok", VKID: mine.ID, Status: "success", Cost: 1.5, CreatedAt: now.Unix()},
		{RequestID: "again", VKID: mine.ID, Status: "success", Cost: 0.5, CreatedAt: now.Unix()},
		{RequestID: "fail", VKID: mine.ID, Status: "error", Cost: 9, CreatedAt: now.Unix()},
		{RequestID: "est", VKID: mine.ID, Status: "success", Cost: 7, TokensEstimated: true, CreatedAt: now.Unix()},
		{RequestID: "other", VKID: other.ID, Status: "success", Cost: 4, CreatedAt: now.Unix()},
	}
	for i := range rows {
		if err := db.DB.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local).Unix()
	daily, err := db.VKSpend(mine.ID, false, from, now.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if len(daily) != 1 || daily[0].Period != DayKey(now.Unix()) || daily[0].Cost != 2 {
		t.Fatalf("daily spend = %+v, want period %d cost 2", daily, DayKey(now.Unix()))
	}
	monthly, err := db.VKSpend(mine.ID, true, from, now.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if len(monthly) != 1 || monthly[0].Period != MonthKey(now) || monthly[0].Cost != 2 {
		t.Fatalf("monthly spend = %+v, want period %d cost 2", monthly, MonthKey(now))
	}
}

func TestCheckVKBudgetReloadsUsedUSD(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	today := DayKey(time.Now().Unix())
	vk := &VirtualKey{Name: "stale", Status: "active", DailyBudgetUSD: 10, DailyUsedUSD: 1, DailyWindow: today}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	if err := db.DB.Model(&VirtualKey{}).Where("id = ?", vk.ID).Update("daily_used_usd", 10).Error; err != nil {
		t.Fatal(err)
	}
	stale := &VirtualKey{ID: vk.ID, DailyBudgetUSD: 10, DailyUsedUSD: 1, DailyWindow: today}
	if err := db.CheckVKBudget(stale); err != ErrVKBudgetDay {
		t.Fatalf("stale snapshot must reload daily usage, err=%v", err)
	}
	if stale.DailyUsedUSD != 10 {
		t.Fatalf("daily usage should be copied onto snapshot, got %v", stale.DailyUsedUSD)
	}
}
