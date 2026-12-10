package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

// seedPortalFixture 建一个提供商 + 模型 + 逻辑路由（带目标与价格），返回路由 ID。
func seedPortalFixture(t *testing.T, st *store.Store) int64 {
	t.Helper()
	p := store.Provider{Name: "prov1", BaseURL: "https://up.example"}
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
		Name: "限制密钥", Status: "active", RPHLimit: 60, DailyBudgetUSD: 10,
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

// seedPortalLogPM 在指定 provider/model 下落一条请求日志，供用量聚合用例构造多目标数据。
func seedPortalLogPM(t *testing.T, st *store.Store, vkID int64, provider, model, reqID, status string, totalMs int64, tps float64) {
	t.Helper()
	row := store.RequestLog{
		CreatedAt: time.Now().Unix(), Status: status, Endpoint: "completions",
		Route: "rt1", Provider: provider, Model: model, VKID: vkID,
		RequestID: reqID, PromptTokens: 10, CompletionTokens: 20, Cost: 0.01, TotalMs: totalMs, Tps: tps,
	}
	if err := st.DB.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
}

// seedPortalTarget 追加一个提供商 + 模型并挂到已有路由上。
func seedPortalTarget(t *testing.T, st *store.Store, routeID int64, provider, model string, weight int) {
	t.Helper()
	p := store.Provider{Name: provider, BaseURL: "https://up.example"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := store.Model{
		ProviderID: p.ID, Name: model, Type: "chat", Protocol: "completions",
		BillingMode: "token", InputPrice: 1, OutputPrice: 2, PriceCurrency: "USD",
	}
	if err := st.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.RouteTarget{RouteID: routeID, ModelID: m.ID, Weight: weight}).Error; err != nil {
		t.Fatal(err)
	}
}

// TestPortalModelsUsageScopedToVK 锁模型广场卡片上的「我的用量」取数：
//
//  1. 必须只统计当前密钥自己的请求——按 provider/model 聚合时若漏掉 vk_id 条件，卡片会
//     显示别人的调用量与时延；
//  2. 同一路由下不同目标模型各自成组，不能混成一个数（否则提供商占比旁边挂的是全局延迟）；
//  3. 从未调用过的模型不带 usage，前端据此显示「暂无调用」而不是 0ms 的假数据。
func TestPortalModelsUsageScopedToVK(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)
	routeID := seedPortalFixture(t, st) // prov1/m1，权重 3
	seedPortalTarget(t, st, routeID, "prov2", "m2", 1)
	seedPortalTarget(t, st, routeID, "prov3", "m3", 1) // 全程无调用

	vkA := &store.VirtualKey{Name: "A", Status: "active", AllowedRoutes: "[]"}
	if err := st.CreateVirtualKey(vkA); err != nil {
		t.Fatal(err)
	}
	vkB := &store.VirtualKey{Name: "B", Status: "active", AllowedRoutes: "[]", KeyValue: "vk-bbbb"}
	if err := st.CreateVirtualKey(vkB); err != nil {
		t.Fatal(err)
	}

	seedPortalLogPM(t, st, vkA.ID, "prov1", "m1", "a1", "success", 100, 10)
	seedPortalLogPM(t, st, vkA.ID, "prov1", "m1", "a2", "error", 300, 0)
	// 客户端主动取消不算失败：卡片上的「失败」次数不能把它算进去。
	seedPortalLogPM(t, st, vkA.ID, "prov1", "m1", "a4", "canceled", 700, 0)
	seedPortalLogPM(t, st, vkA.ID, "prov2", "m2", "a3", "success", 500, 30)
	seedPortalLogPM(t, st, vkB.ID, "prov1", "m1", "b1", "success", 9000, 99)

	obj := decodeObj(t, doV1(t, h, "GET", "/portal/api/models", nil, vkA.KeyValue))
	routes, _ := obj["routes"].([]any)
	if len(routes) != 1 {
		t.Fatalf("routes = %v", obj["routes"])
	}
	targets, _ := routes[0].(map[string]any)["targets"].([]any)
	byKey := map[string]map[string]any{}
	for _, raw := range targets {
		m := raw.(map[string]any)
		byKey[m["provider_name"].(string)+"/"+m["model_name"].(string)] = m
	}
	if len(byKey) != 3 {
		t.Fatalf("targets = %v, want 3", routes[0].(map[string]any)["targets"])
	}

	u, _ := byKey["prov1/m1"]["usage"].(map[string]any)
	if u == nil {
		t.Fatalf("prov1/m1 缺 usage：%v", byKey["prov1/m1"])
	}
	if got, _ := u["total"].(float64); got != 3 {
		t.Errorf("prov1/m1 total = %v, want 3（含本密钥的取消请求，不含别人那条）", u["total"])
	}
	if got, _ := u["errors"].(float64); got != 1 {
		t.Errorf("prov1/m1 errors = %v, want 1（取消不算失败）", u["errors"])
	}
	if got, _ := u["avg_latency_ms"].(float64); got != 200 {
		t.Errorf("prov1/m1 avg_latency_ms = %v, want 200（取消的行不参与平均）", u["avg_latency_ms"])
	}
	if got, _ := u["avg_tps"].(float64); got != 10 {
		t.Errorf("prov1/m1 avg_tps = %v, want 10（tps<=0 的行不参与平均）", u["avg_tps"])
	}
	if u2, _ := byKey["prov2/m2"]["usage"].(map[string]any); u2 == nil {
		t.Error("prov2/m2 缺 usage（两个目标必须各自成组）")
	} else if got, _ := u2["total"].(float64); got != 1 {
		t.Errorf("prov2/m2 total = %v, want 1", u2["total"])
	}
	if _, ok := byKey["prov3/m3"]["usage"]; ok {
		t.Errorf("从未调用的 prov3/m3 不该带 usage：%v", byKey["prov3/m3"]["usage"])
	}

	// 直达模型同样带用量（口径与路由目标一致）。
	direct, _ := obj["direct"].([]any)
	seen := map[string]bool{}
	for _, raw := range direct {
		m := raw.(map[string]any)
		seen[m["id"].(string)] = true
		if m["id"] == "prov1/m1" {
			if _, ok := m["usage"]; !ok {
				t.Error("直达 prov1/m1 缺 usage")
			}
		}
	}
	for _, want := range []string{"prov1/m1", "prov2/m2", "prov3/m3"} {
		if !seen[want] {
			t.Errorf("direct 缺 %s：%v", want, direct)
		}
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

	// 路由 / 提供商 / 模型是精确匹配：对不上就空，不能把别人的或别的模型混进来。
	miss := doV1(t, h, "GET", "/portal/api/logs?route=other&provider=prov1&model=m1", nil, vkAToken)
	if miss.Code != http.StatusOK {
		t.Fatalf("filtered logs: %d %s", miss.Code, miss.Body.String())
	}
	if total, _ := decodeObj(t, miss)["total"].(float64); total != 0 {
		t.Errorf("mismatched route total = %v, want 0", total)
	}
	hit := doV1(t, h, "GET", "/portal/api/logs?route=rt1&provider=prov1&model=m1", nil, vkAToken)
	if hit.Code != http.StatusOK {
		t.Fatalf("matched logs: %d %s", hit.Code, hit.Body.String())
	}
	if total, _ := decodeObj(t, hit)["total"].(float64); total != 1 {
		t.Errorf("matched filter total = %v, want 1", total)
	}

	// 下拉只列自己日志里出现过的值，不能把别人的路由/提供商带出来。
	filters := decodeObj(t, doV1(t, h, "GET", "/portal/api/logs/filters", nil, vkAToken))
	gotRoutes, _ := filters["routes"].([]any)
	gotProviders, _ := filters["providers"].([]any)
	if len(gotRoutes) != 1 || gotRoutes[0] != "rt1" {
		t.Errorf("filter routes = %v, want [rt1]", gotRoutes)
	}
	if len(gotProviders) != 1 || gotProviders[0] != "prov1" {
		t.Errorf("filter providers = %v, want [prov1]", gotProviders)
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
		DailyBudgetUSD: 1, DailyUsedUSD: 5, DailyWindow: store.DayKey(time.Now().Unix()), RPHLimit: 1,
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

// TestPortalModelsExpandsExposedAllMcpTools 锁门户给 MCP 路由报的工具口径：
//
//  1. 目标未配白名单（暴露全部）时存储里名单是空的，门户要回填后端已同步的工具名——否则
//     卡片与详情会显示「0 个工具（全部）」这种自相矛盾的结果，而实际 tools/list 能问出一堆；
//  2. 多目标取并集且去重（同一工具挂在两个后端上只报一次）；
//  3. 补名单不能顺带把上游连接信息带出来（门户的收窄投影对 MCP 同样成立）。
func TestPortalModelsExpandsExposedAllMcpTools(t *testing.T) {
	h, st, vkToken := newTestServerWithStore(t)
	b1 := seedMCPBackendWithTools(t, st, "fs", []string{"read_file", "write_file"})
	b2 := seedMCPBackendWithTools(t, st, "web", []string{"search", "read_file"})

	rt := store.Route{Name: "tools", Endpoint: "mcp", Remark: "内部工具"}
	if err := st.DB.Create(&rt).Error; err != nil {
		t.Fatal(err)
	}
	// 目标一暴露全部（存储空串），目标二只放行 search。
	if err := st.DB.Create(&store.RouteMcpTarget{RouteID: rt.ID, MCPBackendID: b1.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.RouteMcpTarget{
		RouteID: rt.ID, MCPBackendID: b2.ID, ExposedToolsJSON: `["search"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}

	rec := doV1(t, h, "GET", "/portal/api/models", nil, vkToken)
	obj := decodeObj(t, rec)
	routes, _ := obj["routes"].([]any)
	if len(routes) != 1 {
		t.Fatalf("routes = %v, want 1", obj["routes"])
	}
	row := routes[0].(map[string]any)
	if row["exposed_all"] != true {
		t.Errorf("exposed_all = %v, want true", row["exposed_all"])
	}
	rawTools, _ := row["mcp_tools"].([]any)
	got := make([]string, 0, len(rawTools))
	var readFile map[string]any
	for _, n := range rawTools {
		tool, _ := n.(map[string]any)
		name, _ := tool["name"].(string)
		got = append(got, name)
		if name == "read_file" {
			readFile = tool
		}
	}
	slices.Sort(got)
	want := []string{"read_file", "search", "write_file"}
	if !slices.Equal(got, want) {
		t.Errorf("mcp_tools = %v, want %v", got, want)
	}
	// 种子把描述写成工具名、schema 写成 {"type":"object"}：门户要原样带上，列表才能展示。
	if readFile == nil || readFile["description"] != "read_file" {
		t.Errorf("read_file description = %v, want read_file", readFile)
	}
	schema, _ := readFile["input_schema"].(map[string]any)
	if schema["type"] != "object" {
		t.Errorf("read_file input_schema = %v, want type=object", readFile["input_schema"])
	}
	if raw := rec.Body.String(); strings.Contains(raw, b1.TargetURL) || strings.Contains(raw, b2.TargetURL) {
		t.Errorf("portal response leaked upstream url: %s", raw)
	}
}

// seedPortalBoundKey 给已有模型绑一把同提供商密钥。不绑密钥时 ModelHealth 是 no_key，
// 门户把它收成 disabled，测 active / cooldown 必须先有绑定。
func seedPortalBoundKey(t *testing.T, st *store.Store, modelID int64, name string) int64 {
	t.Helper()
	var m store.Model
	if err := st.DB.First(&m, modelID).Error; err != nil {
		t.Fatal(err)
	}
	k := store.ApiKey{ProviderID: m.ProviderID, Name: name, KeyValue: "sk-" + name}
	if err := st.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.ModelKey{ModelID: modelID, KeyID: k.ID, Weight: 1}).Error; err != nil {
		t.Fatal(err)
	}
	return k.ID
}

// TestPortalModelsStatus 锁广场三态与 ModelHealth 同口径，且只外发这三态：
// 有可用密钥 = active；绑定密钥全部冷却中 = cooldown；全部永久禁用、或根本没绑密钥 = disabled。
// 路由目标与直达模型都要带上，缺一处卡片和直达列表就会对不上。
func TestPortalModelsStatus(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)
	routeID := seedPortalFixture(t, st) // prov1/m1，未绑密钥 → disabled

	var m1 store.Model
	if err := st.DB.Where("name = ?", "m1").First(&m1).Error; err != nil {
		t.Fatal(err)
	}

	p2 := store.Provider{Name: "prov2", BaseURL: "https://up.example"}
	if err := st.DB.Create(&p2).Error; err != nil {
		t.Fatal(err)
	}
	mCool := store.Model{ProviderID: p2.ID, Name: "cooling", Type: "chat", Protocol: "completions", BillingMode: "token", PriceCurrency: "USD"}
	mDead := store.Model{ProviderID: p2.ID, Name: "banned", Type: "chat", Protocol: "completions", BillingMode: "token", PriceCurrency: "USD"}
	if err := st.DB.Create(&mCool).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&mDead).Error; err != nil {
		t.Fatal(err)
	}
	coolKey := seedPortalBoundKey(t, st, mCool.ID, "k-cool")
	deadKey := seedPortalBoundKey(t, st, mDead.ID, "k-dead")
	now := time.Now().Unix()
	if err := st.DB.Create(&store.ModelKeyBan{ModelID: mCool.ID, KeyID: coolKey, Status: "temp_banned", BannedUntil: now + 3600}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.ModelKeyBan{ModelID: mDead.ID, KeyID: deadKey, Status: "perm_banned"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, m := range []store.Model{mCool, mDead} {
		if err := st.DB.Create(&store.RouteTarget{RouteID: routeID, ModelID: m.ID, Weight: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}

	vk := &store.VirtualKey{Name: "看状态", Status: "active", AllowedRoutes: "[]"}
	if err := st.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	obj := decodeObj(t, doV1(t, h, "GET", "/portal/api/models", nil, vk.KeyValue))

	routes, _ := obj["routes"].([]any)
	targets, _ := routes[0].(map[string]any)["targets"].([]any)
	got := map[string]string{}
	for _, raw := range targets {
		m := raw.(map[string]any)
		got[m["model_name"].(string)] = m["status"].(string)
	}
	if got["m1"] != "disabled" || got["cooling"] != "cooldown" || got["banned"] != "disabled" {
		t.Errorf("route target status = %v, want m1=disabled cooling=cooldown banned=disabled", got)
	}

	direct, _ := obj["direct"].([]any)
	directStatus := map[string]string{}
	for _, raw := range direct {
		m := raw.(map[string]any)
		directStatus[m["id"].(string)] = m["status"].(string)
	}
	if directStatus["prov2/cooling"] != "cooldown" || directStatus["prov2/banned"] != "disabled" || directStatus["prov1/m1"] != "disabled" {
		t.Errorf("direct status = %v", directStatus)
	}

	// 再给 m1 绑一把没被禁的密钥：有一个能用，整条路由的这个目标就该是 active。
	seedPortalBoundKey(t, st, m1.ID, "k-live")
	obj = decodeObj(t, doV1(t, h, "GET", "/portal/api/models", nil, vk.KeyValue))
	routes, _ = obj["routes"].([]any)
	targets, _ = routes[0].(map[string]any)["targets"].([]any)
	for _, raw := range targets {
		m := raw.(map[string]any)
		if m["model_name"] == "m1" && m["status"] != "active" {
			t.Errorf("m1 with a live key: status = %v, want active", m["status"])
		}
	}
}

// TestPortalNotificationsReadOnly 门户铃铛只能读：标记已读、删除都不挂在 /portal/api 上，
// 否则密钥持有者能改掉管理员的通知。可见范围由 TestPortalNotificationsScopedToKey 锁定。
func TestPortalNotificationsReadOnly(t *testing.T) {
	h, st, vkToken := newTestServerWithStore(t)
	vk, err := st.GetVirtualKeyByValue(vkToken)
	if err != nil {
		t.Fatal(err)
	}
	// 配额通知的 subject 就是这把密钥，不依赖路由范围，适合验「只能读」。
	n := &store.Notification{Type: store.NotifyTypeQuotaWarn, Level: "warning", Title: "配额预警", Body: "已用 80%", Subject: fmt.Sprintf("vk:%d", vk.ID)}
	if err := st.CreateNotification(n); err != nil {
		t.Fatal(err)
	}

	list := doV1(t, h, "GET", "/portal/api/notifications", nil, vkToken)
	if list.Code != http.StatusOK {
		t.Fatalf("list: got %d: %s", list.Code, list.Body.String())
	}
	obj := decodeObj(t, list)
	if obj["unread"] != float64(1) || obj["total"] != float64(1) {
		t.Errorf("list = unread %v total %v, want 1/1", obj["unread"], obj["total"])
	}
	items, _ := obj["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["title"] != "配额预警" {
		t.Errorf("items = %v", items)
	}

	count := decodeObj(t, doV1(t, h, "GET", "/portal/api/notifications/unread-count", nil, vkToken))
	if count["unread"] != float64(1) {
		t.Errorf("unread-count = %v, want 1", count["unread"])
	}

	for _, c := range []struct {
		method, path string
	}{
		{"POST", fmt.Sprintf("/portal/api/notifications/%d/read", n.ID)},
		{"POST", "/portal/api/notifications/read-all"},
		{"DELETE", fmt.Sprintf("/portal/api/notifications/%d", n.ID)},
		{"DELETE", "/portal/api/notifications/read"},
	} {
		rec := doV1(t, h, c.method, c.path, nil, vkToken)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: got %d, want 404（门户不提供写入口）", c.method, c.path, rec.Code)
		}
	}
	still, err := st.CountUnreadNotifications(store.NotificationScope{Admin: true}, store.NotifyAudienceAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if still != 1 {
		t.Errorf("unread after rejected writes = %d, want 1", still)
	}
}

// TestPortalNotificationsScopedToKey 门户只看见与自己有关的通知：
// 别的密钥的配额、自己用不到的模型、渠道投递失败都不出现；
// 不限路由的密钥能看到全部路由用到的模型，受限密钥只看到白名单路由用到的。
// 管理台同一时刻仍看见全部。
func TestPortalNotificationsScopedToKey(t *testing.T) {
	h, st, openToken := newTestServerWithStore(t)
	openVK, err := st.GetVirtualKeyByValue(openToken)
	if err != nil {
		t.Fatal(err)
	}
	routeID := seedPortalFixture(t, st)
	var modelID int64
	if err := st.DB.Model(&store.RouteTarget{}).Where("route_id = ?", routeID).Pluck("model_id", &modelID).Error; err != nil {
		t.Fatal(err)
	}
	// 另一条路由指向另一个模型，受限密钥的白名单里没有它。
	p2 := store.Provider{Name: "prov2", BaseURL: "https://up2.example"}
	if err := st.DB.Create(&p2).Error; err != nil {
		t.Fatal(err)
	}
	m2 := store.Model{ProviderID: p2.ID, Name: "m2", Type: "chat", Protocol: "completions"}
	if err := st.DB.Create(&m2).Error; err != nil {
		t.Fatal(err)
	}
	rt2 := store.Route{Name: "rt2", Endpoint: "completions"}
	if err := st.DB.Create(&rt2).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.RouteTarget{RouteID: rt2.ID, ModelID: m2.ID, Weight: 1}).Error; err != nil {
		t.Fatal(err)
	}

	restricted := &store.VirtualKey{Name: "受限", Status: "active", AllowedRoutes: fmt.Sprintf("[%d]", routeID), KeyValue: "vk-scoped"}
	if err := st.CreateVirtualKey(restricted); err != nil {
		t.Fatal(err)
	}

	rows := []*store.Notification{
		{Type: store.NotifyTypeQuotaWarn, Level: "warning", Title: "自己的配额", Subject: fmt.Sprintf("vk:%d", restricted.ID)},
		{Type: store.NotifyTypeQuotaExceeded, Level: "error", Title: "别人的配额", Subject: fmt.Sprintf("vk:%d", openVK.ID)},
		{Type: store.NotifyTypeModelDisabled, Level: "error", Title: "用得到的模型", Subject: fmt.Sprintf("model:%d", modelID)},
		{Type: store.NotifyTypeModelRecovered, Level: "info", Title: "用不到的模型", Subject: fmt.Sprintf("model:%d", m2.ID)},
		{Type: store.NotifyTypeQuotaDeliveryFailed, Level: "warning", Title: "渠道失败", Subject: "channel:1"},
	}
	for _, n := range rows {
		if err := st.CreateNotification(n); err != nil {
			t.Fatal(err)
		}
	}

	titlesOf := func(token string) []string {
		t.Helper()
		rec := doV1(t, h, "GET", "/portal/api/notifications", nil, token)
		if rec.Code != http.StatusOK {
			t.Fatalf("list: got %d: %s", rec.Code, rec.Body.String())
		}
		obj := decodeObj(t, rec)
		items, _ := obj["items"].([]any)
		out := make([]string, 0, len(items))
		for _, raw := range items {
			out = append(out, raw.(map[string]any)["title"].(string))
		}
		return out
	}
	has := func(titles []string, want string) bool {
		return slices.Contains(titles, want)
	}

	got := titlesOf(restricted.KeyValue)
	if len(got) != 2 || !has(got, "自己的配额") || !has(got, "用得到的模型") {
		t.Fatalf("受限密钥应只看到自己的配额和白名单模型，实际 %v", got)
	}
	for _, hidden := range []string{"别人的配额", "用不到的模型", "渠道失败"} {
		if has(got, hidden) {
			t.Errorf("受限密钥不该看到 %q", hidden)
		}
	}

	// 不限路由：两条路由的模型都看得到，但别人的配额和渠道失败仍然不给。
	open := titlesOf(openToken)
	if !has(open, "别人的配额") || !has(open, "用得到的模型") || !has(open, "用不到的模型") {
		t.Fatalf("不限路由的密钥应看到自己的配额和全部模型，实际 %v", open)
	}
	if has(open, "自己的配额") || has(open, "渠道失败") {
		t.Fatalf("不限路由也不该看到别人的配额或渠道失败，实际 %v", open)
	}

	// 白名单损坏与模型广场同一口径：直接报错，不把「配置异常」渲染成「没有模型通知」。
	broken := &store.VirtualKey{Name: "损坏", Status: "active", AllowedRoutes: "not-json", KeyValue: "vk-broken"}
	if err := st.CreateVirtualKey(broken); err != nil {
		t.Fatal(err)
	}
	brokenRec := doV1(t, h, "GET", "/portal/api/notifications", nil, broken.KeyValue)
	if brokenRec.Code != http.StatusInternalServerError {
		t.Fatalf("白名单损坏应 500，实际 %d: %s", brokenRec.Code, brokenRec.Body.String())
	}

	// 管理台仍看见全部（含渠道失败）。
	admin := do(t, h, "GET", "/api/notifications?size=50", nil, "test-token")
	if admin.Code != http.StatusOK {
		t.Fatalf("admin list: got %d: %s", admin.Code, admin.Body.String())
	}
	adminObj := decodeObj(t, admin)
	if adminObj["total"].(float64) != 5 {
		t.Errorf("管理台 total = %v, want 6", adminObj["total"])
	}
}
