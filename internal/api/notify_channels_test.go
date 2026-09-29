package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/store"
)

// newTestRuntime 用测试库构建运行层配置管理器（默认值即可：quota.warn_pct=80）。
func newTestRuntime(t *testing.T, db *store.Store) *config.RuntimeManager {
	t.Helper()
	rt, err := config.NewRuntimeManager(db)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

// notifyServer 用路由表构建一个最小 Server，只挂通知渠道端点。
func notifyServer(t *testing.T) *Server {
	t.Helper()
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)
	return New(db, rt, AdminAuth{}, nil, nil)
}

func decodeInto(t *testing.T, body []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
}

func TestNotifyChannelCRUDHandlers(t *testing.T) {
	s := notifyServer(t)

	// 创建
	createBody := `{"name":"ops","type":"feishu","url":"https://open.feishu.cn/hook","secret":"sec",` +
		`"headers":"{\"X-A\":\"1\"}","enabled":false}`
	w := httptest.NewRecorder()
	s.createNotifyChannel(w, httptest.NewRequest("POST", "/api/notify-channels", strings.NewReader(createBody)))
	if w.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", w.Code, w.Body.String())
	}
	var created store.NotifyChannel
	decodeInto(t, w.Body.Bytes(), &created)
	if created.ID == 0 || created.Name != "ops" {
		t.Fatalf("created = %+v", created)
	}
	// enabled:false 必须如实落库（GORM 带 default 标签的零值跳过问题）
	if created.Enabled {
		t.Error("创建时 enabled=false 被静默改成 true")
	}
	if created.Headers != `{"X-A":"1"}` {
		t.Errorf("headers 未规范化: %q", created.Headers)
	}

	// 列表
	w = httptest.NewRecorder()
	s.listNotifyChannels(w, httptest.NewRequest("GET", "/api/notify-channels", nil))
	var list []store.NotifyChannel
	decodeInto(t, w.Body.Bytes(), &list)
	if len(list) != 1 {
		t.Fatalf("list = %+v", list)
	}

	// 更新
	updBody := `{"name":"ops-2","enabled":true,"headers":""}`
	w = httptest.NewRecorder()
	r := withURLParam(httptest.NewRequest("PUT", "/api/notify-channels/1", strings.NewReader(updBody)), "id", "1")
	s.updateNotifyChannel(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", w.Code, w.Body.String())
	}
	var updated store.NotifyChannel
	decodeInto(t, w.Body.Bytes(), &updated)
	if updated.Name != "ops-2" || !updated.Enabled || updated.Headers != "" {
		t.Fatalf("updated = %+v", updated)
	}
	// 未提交的字段保持原值
	if updated.Type != "feishu" || updated.Secret != "sec" || updated.URL != created.URL {
		t.Errorf("未提交字段被改: %+v", updated)
	}

	// 删除
	w = httptest.NewRecorder()
	r = withURLParam(httptest.NewRequest("DELETE", "/api/notify-channels/1", nil), "id", "1")
	s.deleteNotifyChannel(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("delete status = %d", w.Code)
	}
	if _, err := s.store.GetNotifyChannel(created.ID); err == nil {
		t.Error("渠道应已删除")
	}
}

// TestNotifyChannelRoutesReachable 走真实路由表验证路径，而不是直接调 handler。
// 前端按固定路径调用：handler 单测全绿但路径写错时，只有这一层能发现。
func TestNotifyChannelRoutesReachable(t *testing.T) {
	s := notifyServer(t)
	router := s.Router()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, rd))
		return w
	}

	// 未保存草稿的测试路径
	if w := do("POST", "/api/notify-channels/test",
		`{"type":"webhook","url":"`+upstream.URL+`"}`); w.Code != http.StatusOK {
		t.Fatalf("POST /api/notify-channels/test = %d: %s", w.Code, w.Body.String())
	}

	// 创建
	w := do("POST", "/api/notify-channels", `{"name":"ch","type":"webhook","url":"`+upstream.URL+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/notify-channels = %d: %s", w.Code, w.Body.String())
	}
	var created store.NotifyChannel
	decodeInto(t, w.Body.Bytes(), &created)
	id := strconv.FormatInt(created.ID, 10)

	// 列表 / 已保存渠道的测试 / 更新 / 删除
	if w := do("GET", "/api/notify-channels", ""); w.Code != http.StatusOK {
		t.Errorf("GET /api/notify-channels = %d", w.Code)
	}
	if w := do("POST", "/api/notify-channels/"+id+"/test", ""); w.Code != http.StatusOK {
		t.Errorf("POST /api/notify-channels/{id}/test = %d: %s", w.Code, w.Body.String())
	}
	if w := do("PUT", "/api/notify-channels/"+id, `{"name":"ch2"}`); w.Code != http.StatusOK {
		t.Errorf("PUT /api/notify-channels/{id} = %d: %s", w.Code, w.Body.String())
	}
	if w := do("DELETE", "/api/notify-channels/"+id, ""); w.Code != http.StatusOK {
		t.Errorf("DELETE /api/notify-channels/{id} = %d", w.Code)
	}
}

func TestNotifyChannelValidation(t *testing.T) {
	s := notifyServer(t)

	tests := []struct {
		name string
		body string
	}{
		{"缺名称", `{"type":"webhook","url":"https://x.com"}`},
		{"未知类型", `{"name":"a","type":"email","url":"https://x.com"}`},
		{"缺 url", `{"name":"a","type":"webhook"}`},
		{"相对 url", `{"name":"a","type":"webhook","url":"/hook"}`},
		{"非 http scheme", `{"name":"a","type":"webhook","url":"ftp://x.com/h"}`},
		{"headers 不是对象", `{"name":"a","type":"webhook","url":"https://x.com","headers":"[\"a\"]"}`},
		{"空 body", ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.createNotifyChannel(w, httptest.NewRequest("POST", "/api/notify-channels", strings.NewReader(tt.body)))
			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400: %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestUpdateNotifyChannelNotFound(t *testing.T) {
	s := notifyServer(t)
	w := httptest.NewRecorder()
	r := withURLParam(httptest.NewRequest("PUT", "/api/notify-channels/999", strings.NewReader(`{"name":"x"}`)), "id", "999")
	s.updateNotifyChannel(w, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

// TestProbeNotifyChannelDraft 未保存草稿的发送测试：直接打上游并返回结构化结果。
func TestProbeNotifyChannelDraft(t *testing.T) {
	s := notifyServer(t)

	var gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		gotBody = b.String()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	body, _ := json.Marshal(map[string]any{"type": "webhook", "url": upstream.URL})
	w := httptest.NewRecorder()
	s.testNotifyChannel(w, httptest.NewRequest("POST", "/api/notify-channels/probe", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var res map[string]any
	decodeInto(t, w.Body.Bytes(), &res)
	if res["ok"] != true {
		t.Fatalf("probe 结果 = %+v", res)
	}
	if !strings.Contains(gotBody, "示例密钥") {
		t.Errorf("样例消息未送达: %s", gotBody)
	}

	// 非法配置应在发请求前就被拒
	w = httptest.NewRecorder()
	s.testNotifyChannel(w, httptest.NewRequest("POST", "/api/notify-channels/probe",
		strings.NewReader(`{"type":"webhook","url":"nope"}`)))
	if w.Code != http.StatusBadRequest {
		t.Errorf("非法 url 应 400, got %d", w.Code)
	}
}

// TestProbeSavedNotifyChannelRecordsResult 已保存渠道的测试结果要落到渠道行上，
// 这样管理台「最近结果」反映的正是刚点过的那一次。
func TestProbeSavedNotifyChannelRecordsResult(t *testing.T) {
	s := notifyServer(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("nope"))
	}))
	defer upstream.Close()

	ch := &store.NotifyChannel{Name: "bad", Type: "webhook", URL: upstream.URL, Enabled: true}
	if err := s.store.CreateNotifyChannel(ch); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	r := withURLParam(httptest.NewRequest("POST", "/api/notify-channels/1/probe", nil), "id", "1")
	s.testSavedNotifyChannel(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var res map[string]any
	decodeInto(t, w.Body.Bytes(), &res)
	if res["ok"] != false || res["error"] == "" {
		t.Fatalf("失败结果不完整: %+v", res)
	}

	got, err := s.store.GetNotifyChannel(ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastStatus != "error" || got.LastError == "" || got.LastSentAt == 0 {
		t.Fatalf("渠道未记录测试结果: %+v", got)
	}
}

// TestVirtualKeyResponseDerivedAlertFields 覆盖管理台展示所依赖的派生档位：
// 全局阈值可被密钥覆盖，档位随用量实时推导，且提额后立刻回到正常。
func TestVirtualKeyResponseDerivedAlertFields(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })

	// 全局阈值 80%
	rt := newTestRuntime(t, db)
	h := NewVirtualKeyHandler(db, func() int { return rt.Snapshot().QuotaWarnPct })

	today := store.DayKey(time.Now().Unix())
	vk := &store.VirtualKey{Name: "team-a", Status: "active", DailyBudgetUSD: 10, DailyUsedUSD: 10, DailyWindow: today}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}

	resp := h.toVKResponse(vk, false)
	if resp.EffectiveWarnPct != store.DefaultWarnPct {
		t.Errorf("effective_warn_pct = %d, want %d", resp.EffectiveWarnPct, store.DefaultWarnPct)
	}
	if resp.AlertLevel != store.AlertLevelExceeded {
		t.Errorf("alert_level = %d, want 超限", resp.AlertLevel)
	}

	// 每密钥阈值覆盖生效
	vk.WarnThresholdPct = 95
	if resp := h.toVKResponse(vk, false); resp.EffectiveWarnPct != 95 {
		t.Errorf("effective_warn_pct = %d, want 95", resp.EffectiveWarnPct)
	}

	// 提额后派生档位立刻回落（不需要等扫描），而已通知档位是另一回事：
	// 它由写路径维护，不受「只是改了内存里的额度」影响。两者独立正是设计意图。
	if err := db.SetVKNotifiedLevel(vk.ID, store.AlertLevelExceeded, 1700000000); err != nil {
		t.Fatal(err)
	}
	fresh, err := db.GetVirtualKey(vk.ID)
	if err != nil {
		t.Fatal(err)
	}
	fresh.DailyBudgetUSD = 20 // 10/20 = 50%
	resp = h.toVKResponse(fresh, false)
	if resp.AlertLevel != store.AlertLevelOK {
		t.Errorf("提额后 alert_level = %d, want 0", resp.AlertLevel)
	}
	if resp.NotifiedLevel != store.AlertLevelExceeded {
		t.Errorf("notified_level = %d, want %d", resp.NotifiedLevel, store.AlertLevelExceeded)
	}
}

// TestVirtualKeyUpdateResponseReflectsReArm PUT 的响应必须反映落库后的状态：
// 改配额会重新武装告警档位，若响应还拿改动前的内存快照，会报出已被清除的 notified_level。
func TestVirtualKeyUpdateResponseReflectsReArm(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	h := NewVirtualKeyHandler(db, nil)

	today := store.DayKey(time.Now().Unix())
	vk := &store.VirtualKey{Name: "team-a", Status: "active", DailyBudgetUSD: 10, DailyUsedUSD: 10, DailyWindow: today}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	if err := db.SetVKNotifiedLevel(vk.ID, store.AlertLevelExceeded, 1700000000); err != nil {
		t.Fatal(err)
	}
	vkID := strconv.FormatInt(vk.ID, 10)

	// 提额：派生档位回落，且已通知档位被重新武装
	w := httptest.NewRecorder()
	r := withURLParam(httptest.NewRequest("PUT", "/api/virtual-keys/"+vkID,
		strings.NewReader(`{"daily_budget":20}`)), "id", vkID)
	h.Update(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var resp VirtualKeyResponse
	decodeInto(t, w.Body.Bytes(), &resp)
	if resp.AlertLevel != store.AlertLevelOK {
		t.Errorf("alert_level = %d, want 0（10/20 = 50%%）", resp.AlertLevel)
	}
	if resp.NotifiedLevel != store.AlertLevelOK {
		t.Errorf("响应里的 notified_level = %d, want 0（已重新武装）", resp.NotifiedLevel)
	}

	// 只改名称不应重新武装
	if err := db.SetVKNotifiedLevel(vk.ID, store.AlertLevelWarn, 1700000000); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	r = withURLParam(httptest.NewRequest("PUT", "/api/virtual-keys/"+vkID,
		strings.NewReader(`{"name":"renamed"}`)), "id", vkID)
	h.Update(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	decodeInto(t, w.Body.Bytes(), &resp)
	if resp.Name != "renamed" {
		t.Errorf("name = %q", resp.Name)
	}
	if resp.NotifiedLevel != store.AlertLevelWarn {
		t.Errorf("只改名称不应重置档位，notified_level = %d, want %d",
			resp.NotifiedLevel, store.AlertLevelWarn)
	}
}

func TestResetBudgetResponseReflectsReArm(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	h := NewVirtualKeyHandler(db, nil)

	today := store.DayKey(time.Now().Unix())
	vk := &store.VirtualKey{Name: "team-a", Status: "active", DailyBudgetUSD: 10, DailyUsedUSD: 10, DailyWindow: today}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	if err := db.SetVKNotifiedLevel(vk.ID, store.AlertLevelExceeded, 1700000000); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	r := withURLParam(httptest.NewRequest("POST", "/api/virtual-keys/x/reset-budget", nil),
		"id", strconv.FormatInt(vk.ID, 10))
	h.ResetBudget(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var resp VirtualKeyResponse
	decodeInto(t, w.Body.Bytes(), &resp)
	if resp.DailyUsed != 0 || resp.MonthlyUsed != 0 || resp.NotifiedLevel != store.AlertLevelOK || resp.AlertLevel != store.AlertLevelOK {
		t.Errorf("重置预算后应清空用量并重新武装: %+v", resp)
	}
}

// TestVirtualKeyWarnThresholdValidation 阈值只接受 0（继承）或 1..99。
func TestVirtualKeyWarnThresholdValidation(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	h := NewVirtualKeyHandler(db, nil)

	tests := []struct {
		name     string
		req      string
		wantCode int
	}{
		{"0 继承", `{"name":"a","warn_threshold_pct":0}`, http.StatusOK},
		{"50 合法", `{"name":"b","warn_threshold_pct":50}`, http.StatusOK},
		{"99 合法", `{"name":"c","warn_threshold_pct":99}`, http.StatusOK},
		{"100 拒绝（超限不用阈值表达）", `{"name":"d","warn_threshold_pct":100}`, http.StatusBadRequest},
		{"负数拒绝", `{"name":"e","warn_threshold_pct":-1}`, http.StatusBadRequest},
		{"101 拒绝", `{"name":"f","warn_threshold_pct":101}`, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.Create(w, httptest.NewRequest("POST", "/api/virtual-keys", strings.NewReader(tt.req)))
			if w.Code != tt.wantCode {
				t.Errorf("status = %d, want %d: %s", w.Code, tt.wantCode, w.Body.String())
			}
		})
	}

	// 更新路径同样校验
	vk := &store.VirtualKey{Name: "upd", Status: "active", DailyBudgetUSD: 10}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	vkID := strconv.FormatInt(vk.ID, 10)

	w := httptest.NewRecorder()
	r := withURLParam(httptest.NewRequest("PUT", "/api/virtual-keys/"+vkID,
		strings.NewReader(`{"warn_threshold_pct":120}`)), "id", vkID)
	h.Update(w, r)
	if w.Code != http.StatusBadRequest {
		t.Errorf("update status = %d, want 400", w.Code)
	}

	w = httptest.NewRecorder()
	r = withURLParam(httptest.NewRequest("PUT", "/api/virtual-keys/"+vkID,
		strings.NewReader(`{"warn_threshold_pct":60}`)), "id", vkID)
	h.Update(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", w.Code, w.Body.String())
	}
	got, _ := db.GetVirtualKey(vk.ID)
	if got.WarnThresholdPct != 60 {
		t.Errorf("warn_threshold_pct not persisted: %+v", got)
	}
}
