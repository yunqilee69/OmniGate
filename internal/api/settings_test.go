package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudomni/omnigate/internal/store"
)

// 全局预警阈值上调后必须重新武装「继承全局阈值」的密钥。派生档位会随阈值上调而下降，
// 而这个下降刻意不落库；不重新武装的话，已通知档位会继续压制后续通知，密钥再次越过
// 阈值时永久静默。
func TestPutSettingsRearmsQuotaAlertsOnWarnPctRaise(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)
	s := New(db, rt, AdminAuth{}, nil, nil)

	inherited := &store.VirtualKey{Name: "inherited", Status: "active", TotalBudgetUSD: 10, WarnThresholdPct: 0}
	own := &store.VirtualKey{Name: "own", Status: "active", TotalBudgetUSD: 10, WarnThresholdPct: 50}
	for _, vk := range []*store.VirtualKey{inherited, own} {
		if err := db.CreateVirtualKey(vk); err != nil {
			t.Fatal(err)
		}
		if err := db.SetVKNotifiedLevel(vk.ID, store.AlertLevelWarn, 1700000000); err != nil {
			t.Fatal(err)
		}
	}

	// 默认 quota.warn_pct = 80，上调到 95。
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"quota.warn_pct":95}`))
	s.putSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body.String())
	}

	got, _ := db.GetVirtualKey(inherited.ID)
	if got.NotifiedLevel != 0 || got.NotifiedAt != 0 {
		t.Errorf("继承全局阈值的密钥应被重新武装: %+v", got)
	}
	got, _ = db.GetVirtualKey(own.ID)
	if got.NotifiedLevel != store.AlertLevelWarn {
		t.Errorf("自带阈值的密钥不受全局阈值影响，不该被清（会重复提醒）: %+v", got)
	}
}

// 下调阈值不需要（也不应）重新武装：派生档位只会上升或持平，会自然触发通知。
func TestPutSettingsKeepsQuotaAlertsOnWarnPctLower(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)
	s := New(db, rt, AdminAuth{}, nil, nil)

	vk := &store.VirtualKey{Name: "inherited", Status: "active", TotalBudgetUSD: 10, WarnThresholdPct: 0}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	if err := db.SetVKNotifiedLevel(vk.ID, store.AlertLevelWarn, 1700000000); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"quota.warn_pct":60}`))
	s.putSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body.String())
	}

	got, _ := db.GetVirtualKey(vk.ID)
	if got.NotifiedLevel != store.AlertLevelWarn || got.NotifiedAt != 1700000000 {
		t.Errorf("下调阈值不应重新武装: %+v", got)
	}
}
