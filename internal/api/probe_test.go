package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/cloudomni/omnigate/internal/store"
)

func TestBansExposeProbeStateAndUpdateKeyClearsAutoBan(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)

	p := store.Provider{Name: "p1", BaseURL: "https://example.test"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := store.Model{ProviderID: p.ID, Name: "m1", Type: "chat"}
	if err := st.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	autoKey := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-auto"}
	st.DB.Create(&autoKey)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: autoKey.ID})
	st.DB.Create(&store.ModelKeyBan{
		ModelID: m.ID, KeyID: autoKey.ID, Status: "perm_banned",
		Origin: store.BanOriginAuto, LastError: "500", LastProbeOK: false,
	})
	manualKey := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-manual"}
	st.DB.Create(&manualKey)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: manualKey.ID})
	st.DB.Create(&store.ModelKeyBan{
		ModelID: m.ID, KeyID: manualKey.ID, Status: "perm_banned",
		Origin: store.BanOriginManual, BanReason: store.ManualBanReason,
	})

	loadBans := func() map[int64]modelKeyBanItem {
		t.Helper()
		rec := do(t, h, "GET", fmt.Sprintf("/api/models/%d/bans", m.ID), nil, "test-token")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET bans status = %d: %s", rec.Code, rec.Body.String())
		}
		var items []modelKeyBanItem
		if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
			t.Fatal(err)
		}
		out := map[int64]modelKeyBanItem{}
		for _, it := range items {
			out[it.KeyID] = it
		}
		return out
	}

	items := loadBans()
	if got := items[autoKey.ID]; got.Origin != store.BanOriginAuto || got.ProbeEligible || got.ProbeSkipReason != "disabled" {
		t.Fatalf("auto ban before enabling probe = %+v", got)
	}
	if got := items[manualKey.ID]; got.Origin != store.BanOriginManual || got.ProbeEligible || got.ProbeSkipReason != "manual" {
		t.Fatalf("manual ban = %+v", got)
	}

	rec := do(t, h, "PUT", "/api/settings", map[string]any{"probe.recover_enabled": true}, "test-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("enable probe status = %d: %s", rec.Code, rec.Body.String())
	}
	items = loadBans()
	if got := items[autoKey.ID]; !got.ProbeEligible || got.ProbeSkipReason != "" {
		t.Fatalf("auto ban after enabling probe = %+v", got)
	}
	if got := items[manualKey.ID]; got.ProbeEligible || got.ProbeSkipReason != "manual" {
		t.Fatalf("manual ban must stay manual = %+v", got)
	}

	// 换 key 值：旧值触发的自动禁用被清掉，手动禁用保留。
	rec = do(t, h, "PUT", fmt.Sprintf("/api/keys/%d", autoKey.ID), map[string]any{"key_value": "sk-auto-new"}, "test-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("update auto key status = %d: %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "PUT", fmt.Sprintf("/api/keys/%d", manualKey.ID), map[string]any{"key_value": "sk-manual-new"}, "test-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("update manual key status = %d: %s", rec.Code, rec.Body.String())
	}
	items = loadBans()
	if got, ok := items[autoKey.ID]; ok && got.Status == "perm_banned" {
		t.Fatalf("auto ban should be cleared after key change: %+v", got)
	}
	if got := items[manualKey.ID]; got.Status != "perm_banned" || got.Origin != store.BanOriginManual {
		t.Fatalf("manual ban must survive key change: %+v", got)
	}
}
