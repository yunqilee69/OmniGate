package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

// seedPortalFixture 建一个提供商 + 模型 + 逻辑路由（带目标与价格），返回路由 ID。
func seedPortalFixture(t *testing.T, st *store.Store) int64 {
	t.Helper()
	p := store.Provider{Name: "prov1", BaseURL: "https://up.example", Protocol: "openai"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := store.Model{
		ProviderID: p.ID, Name: "m1", Type: "chat", Protocol: "completions",
		BillingMode: "token", InputPrice: 1.5, CachedPrice: 0.5, OutputPrice: 2.5, PriceCurrency: "USD",
	}
	if err := st.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	rt := store.Route{Name: "rt1", Endpoint: "completions", Remark: "主路由"}
	if err := st.DB.Create(&rt).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 3}).Error; err != nil {
		t.Fatal(err)
	}
	return rt.ID
}

func seedPortalLog(t *testing.T, st *store.Store, vkID int64, model, reqID string) {
	t.Helper()
	row := store.RequestLog{
		CreatedAt: time.Now().Unix(), Status: "success", Endpoint: "completions",
		Route: "rt1", Provider: "prov1", Model: model, KeyID: 0, VKID: vkID,
		RequestID: reqID, PromptTokens: 10, CompletionTokens: 20, Cost: 0.01,
	}
	if err := st.DB.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
}

// TestPortalAuthAndRouting 锁两件事：门户必须带有效虚拟密钥；/portal/api/* 不被
// /portal/* 的 SPA 兜底吞掉（否则会返回 HTML 而非 JSON）。
func TestPortalAuthAndRouting(t *testing.T) {
	h, _, vkToken := newTestServerWithStore(t)

	unauth := doV1(t, h, "GET", "/portal/api/me", nil, "")
	if unauth.Code != http.StatusUnauthorized {
		t.Errorf("no auth: got %d, want 401", unauth.Code)
	}

	authed := doV1(t, h, "GET", "/portal/api/me", nil, vkToken)
	if authed.Code != http.StatusOK {
		t.Fatalf("authed: got %d: %s", authed.Code, authed.Body.String())
	}
	if ct := authed.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("portal API shadowed by SPA handler: content-type %q", ct)
	}

	// SPA 深链仍由静态兜底返回 HTML。
	spa := doV1(t, h, "GET", "/portal/dashboard", nil, "")
	if ct := spa.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("portal SPA route: content-type %q, want text/html", ct)
	}

	// 组内未知路径给 JSON 404，而不是回退成 index.html。
	missing := doV1(t, h, "GET", "/portal/api/nope", nil, vkToken)
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Header().Get("Content-Type"), "application/json") {
		t.Errorf("unknown portal endpoint: %d %q", missing.Code, missing.Header().Get("Content-Type"))
	}
}

func TestPortalMeMasksKeyAndNamesRoutes(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)
	routeID := seedPortalFixture(t, st)

	vk := &store.VirtualKey{
		Name: "限制密钥", Status: "active", RPMLimit: 60, TotalBudgetUSD: 10,
		AllowedRoutes: fmt.Sprintf("[%d]", routeID),
	}
	if err := st.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}

	rec := doV1(t, h, "GET", "/portal/api/me", nil, vk.KeyValue)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	obj := decodeObj(t, rec)

	if kv, _ := obj["key_value"].(string); kv == vk.KeyValue {
		t.Errorf("portal must not echo the full key value")
	}
	if name, _ := obj["name"].(string); name != "限制密钥" {
		t.Errorf("name = %v", obj["name"])
	}
	routes, _ := obj["allowed_routes"].([]any)
	if len(routes) != 1 || routes[0] != "rt1" {
		t.Errorf("allowed_routes = %v, want [rt1]", obj["allowed_routes"])
	}
	if _, ok := obj["alert_level"]; !ok {
		t.Error("alert_level missing")
	}
}

func TestPortalModelsRespectsAllowlist(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)
	routeID := seedPortalFixture(t, st)

	restricted := &store.VirtualKey{Name: "受限", Status: "active", AllowedRoutes: fmt.Sprintf("[%d]", routeID)}
	if err := st.CreateVirtualKey(restricted); err != nil {
		t.Fatal(err)
	}
	rec := doV1(t, h, "GET", "/portal/api/models", nil, restricted.KeyValue)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	obj := decodeObj(t, rec)
	if obj["restricted"] != true {
		t.Errorf("restricted = %v, want true", obj["restricted"])
	}
	routes, _ := obj["routes"].([]any)
	if len(routes) != 1 {
		t.Fatalf("routes = %v, want exactly the allowed route", obj["routes"])
	}
	direct, _ := obj["direct"].([]any)
	if len(direct) != 0 {
		t.Errorf("restricted key must not list direct provider/model ids, got %v", direct)
	}
	// 路由目标带价格，供终端用户看到计费。
	rt := routes[0].(map[string]any)
	targets, _ := rt["targets"].([]any)
	if len(targets) != 1 {
		t.Fatalf("targets = %v", rt["targets"])
	}
	if _, ok := targets[0].(map[string]any)["input_price"]; !ok {
		t.Errorf("target missing prices: %v", targets[0])
	}

	// 不限路由：逻辑路由 + 直达 id 都列出。
	open := &store.VirtualKey{Name: "不限", Status: "active", AllowedRoutes: "[]"}
	if err := st.CreateVirtualKey(open); err != nil {
		t.Fatal(err)
	}
	rec = doV1(t, h, "GET", "/portal/api/models", nil, open.KeyValue)
	obj = decodeObj(t, rec)
	if obj["restricted"] != false {
		t.Errorf("restricted = %v, want false", obj["restricted"])
	}
	direct, _ = obj["direct"].([]any)
	if len(direct) != 1 || direct[0].(map[string]any)["id"] != "prov1/m1" {
		t.Errorf("direct = %v, want [prov1/m1]", direct)
	}
}

func TestPortalStatsScopedToVK(t *testing.T) {
	h, st, vkAToken := newTestServerWithStore(t)

	var vkA store.VirtualKey
	if err := st.DB.Where("key_value = ?", vkAToken).First(&vkA).Error; err != nil {
		t.Fatal(err)
	}
	vkB := &store.VirtualKey{Name: "B", Status: "active", AllowedRoutes: "[]", KeyValue: "vk-bbbb"}
	if err := st.CreateVirtualKey(vkB); err != nil {
		t.Fatal(err)
	}

	seedPortalLog(t, st, vkA.ID, "m1", "req-a1")
	seedPortalLog(t, st, vkA.ID, "m1", "req-a2")
	seedPortalLog(t, st, vkB.ID, "m2", "req-b1")

	rec := doV1(t, h, "GET", "/portal/api/stats/overview", nil, vkAToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("overview: %d %s", rec.Code, rec.Body.String())
	}
	obj := decodeObj(t, rec)
	if total, _ := obj["total"].(float64); total != 2 {
		t.Errorf("overview total = %v, want 2 (only own requests)", obj["total"])
	}

	rec = doV1(t, h, "GET", "/portal/api/stats/breakdown?dim=model", nil, vkAToken)
	arr := decodeArr(t, rec)
	if len(arr) != 1 {
		t.Fatalf("breakdown = %v, want only own model", arr)
	}
	if dim := arr[0].(map[string]any)["dim"]; dim != "prov1/m1" {
		t.Errorf("breakdown dim = %v, want prov1/m1", dim)
	}

	// key 维度会暴露上游密钥身份，门户必须拒绝。
	rec = doV1(t, h, "GET", "/portal/api/stats/breakdown?dim=key", nil, vkAToken)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("dim=key: got %d, want 400", rec.Code)
	}
}

// TestPortalStatsIgnoresQueryVKID 锁两件靠代码阅读看不出来的事：
//
//  1. 按密钥过滤只能由鉴权上下文注入——查询串里的 vk_id 一律不生效，否则任何持钥人
//     都能塞上别人的 id 去查别人的用量；
//  2. 按密钥统计必须绕开日聚合表（request_log_daily 没有 vk_id 列）。区间覆盖整天且
//     聚合表有数据时若误走 rollup，会把全部密钥的用量算到当前密钥头上。
//
// 做法是在聚合表里放一个明显偏大的 Total：管理面同一区间必须读到它（证明 rollup 通道
// 确实可用、本用例不是空转），门户则必须读到原始表里自己的 2 条。
func TestPortalStatsIgnoresQueryVKID(t *testing.T) {
	h, st, vkAToken := newTestServerWithStore(t)
	var vkA store.VirtualKey
	if err := st.DB.Where("key_value = ?", vkAToken).First(&vkA).Error; err != nil {
		t.Fatal(err)
	}
	vkB := &store.VirtualKey{Name: "B", Status: "active", AllowedRoutes: "[]", KeyValue: "vk-bbbb"}
	if err := st.CreateVirtualKey(vkB); err != nil {
		t.Fatal(err)
	}
	seedPortalLog(t, st, vkA.ID, "m1", "req-a1")
	seedPortalLog(t, st, vkA.ID, "m1", "req-a2")
	seedPortalLog(t, st, vkB.ID, "m2", "req-b1")

	if err := st.DB.Create(&store.RequestLogDaily{
		Day: store.DayKey(time.Now().Unix()), Route: "rt1", Model: "prov1/m1",
		Provider: "prov1", Status: "success", Total: 99,
	}).Error; err != nil {
		t.Fatal(err)
	}

	q := "?" + todayQuery()
	admin := decodeObj(t, do(t, h, "GET", "/api/stats/overview"+q, nil, "test-token"))
	if total, _ := admin["total"].(float64); total != 99 {
		t.Fatalf("管理面 total = %v, want 99——rollup 通道没生效，本用例证明不了任何事", admin["total"])
	}

	stolen := fmt.Sprintf("&vk_id=%d", vkB.ID)
	rec := doV1(t, h, "GET", "/portal/api/stats/overview"+q+stolen, nil, vkAToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("portal overview: %d %s", rec.Code, rec.Body.String())
	}
	if total, _ := decodeObj(t, rec)["total"].(float64); total != 2 {
		t.Errorf("门户 total = %v, want 2（既不可被 vk_id 参数改写，也不可走 rollup）", total)
	}

	rec = doV1(t, h, "GET", "/portal/api/stats/breakdown"+q+stolen+"&dim=route", nil, vkAToken)
	for _, it := range decodeArr(t, rec) {
		if n, _ := it.(map[string]any)["total"].(float64); n == 99 {
			t.Errorf("按密钥的 breakdown 走了 rollup：%v", it)
		}
	}
}

func TestPortalLogsScopedAndProjected(t *testing.T) {
	h, st, vkAToken := newTestServerWithStore(t)
	var vkA store.VirtualKey
	if err := st.DB.Where("key_value = ?", vkAToken).First(&vkA).Error; err != nil {
		t.Fatal(err)
	}
	vkB := &store.VirtualKey{Name: "B", Status: "active", AllowedRoutes: "[]", KeyValue: "vk-bbbb"}
	if err := st.CreateVirtualKey(vkB); err != nil {
		t.Fatal(err)
	}
	seedPortalLog(t, st, vkA.ID, "m1", "req-a1")
	seedPortalLog(t, st, vkB.ID, "m2", "req-b1")

	rec := doV1(t, h, "GET", "/portal/api/logs", nil, vkAToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("logs: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, leaked := range []string{"key_name", "key_value_masked", "vk_name", "key_id"} {
		if strings.Contains(body, leaked) {
			t.Errorf("portal logs leaked upstream key field %q: %s", leaked, body)
		}
	}
	obj := decodeObj(t, rec)
	if total, _ := obj["total"].(float64); total != 1 {
		t.Errorf("logs total = %v, want 1", obj["total"])
	}
	items, _ := obj["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["request_id"] != "req-a1" {
		t.Errorf("items = %v, want only req-a1", items)
	}
}

func TestPortalDisabledKeyRejected(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)
	vk := &store.VirtualKey{Name: "停用", Status: "disabled", AllowedRoutes: "[]", KeyValue: "vk-disabled1"}
	if err := st.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	rec := doV1(t, h, "GET", "/portal/api/me", nil, vk.KeyValue)
	if rec.Code != http.StatusForbidden {
		t.Errorf("disabled key: got %d, want 403", rec.Code)
	}
}

// 门户路由上只挂了 VK 鉴权，没有限流/配额中间件：超额或限流时用户仍要能看自己的用量。
func TestPortalNotBlockedByBudgetOrRateLimit(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)
	vk := &store.VirtualKey{
		Name: "超额", Status: "active", AllowedRoutes: "[]",
		TotalBudgetUSD: 1, UsedUSD: 5, RPMLimit: 1,
	}
	if err := st.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		rec := doV1(t, h, "GET", "/portal/api/me", nil, vk.KeyValue)
		if rec.Code != http.StatusOK {
			t.Fatalf("call %d: got %d, want 200 (%s)", i, rec.Code, rec.Body.String())
		}
	}
}
