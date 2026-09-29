package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/cloudomni/omnigate/internal/store"
)

func seedNotif(t *testing.T, st *store.Store, typ string, readAt int64) *store.Notification {
	t.Helper()
	n := &store.Notification{
		Type: typ, Level: store.NotifyLevelWarning, Title: "t-" + typ,
		Body: "b", Subject: "vk:1",
	}
	if err := st.CreateNotification(n); err != nil {
		t.Fatal(err)
	}
	if readAt > 0 {
		if _, err := st.MarkNotificationRead(n.ID, store.NotificationScope{Admin: true}, store.NotifyAudienceAdmin, readAt); err != nil {
			t.Fatal(err)
		}
	}
	return n
}

// TestNotificationRoutesReachable 前端按固定路径调用；handler 单测全绿但路径写错时
// 只有这一层能发现。/read、/read-all、/unread-count 与 /{id} 同层共存是 chi 的静态
// 优先规则，正是需要验证的地方。
func TestNotificationRoutesReachable(t *testing.T) {
	s := notifyServer(t)
	router := s.Router()

	// 预置真实行：这样每个 id 路由都能命中数据返回 200，404 才等价于「没路由到」
	a := seedNotif(t, s.store, store.NotifyTypeQuotaWarn, 0)
	b := seedNotif(t, s.store, store.NotifyTypeQuotaExceeded, 0)
	c := seedNotif(t, s.store, store.NotifyTypeModelDisabled, 0)

	id := func(n *store.Notification) string { return strconv.FormatInt(n.ID, 10) }

	do := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}

	checks := []struct {
		name, method, path string
	}{
		{"列表", "GET", "/api/notifications"},
		{"未读数", "GET", "/api/notifications/unread-count"},
		{"单条已读", "POST", "/api/notifications/" + id(a) + "/read"},
		{"单条未读", "POST", "/api/notifications/" + id(a) + "/unread"},
		{"删除", "DELETE", "/api/notifications/" + id(c)},
		{"全部已读", "POST", "/api/notifications/read-all"},
		{"清空已读", "DELETE", "/api/notifications/read"},
	}
	for _, c := range checks {
		if w := do(c.method, c.path); w.Code != http.StatusOK {
			t.Errorf("%s: %s %s = %d: %s", c.name, c.method, c.path, w.Code, w.Body.String())
		}
	}
	_ = b
}

// TestNotificationRoutesRequireAuth 通知接口必须与管理面其他实体一样鉴权：
// 挂错到未鉴权分组会把内部事件（含密钥/模型名与错误信息）暴露出去。
func TestNotificationRoutesRequireAuth(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)
	seedNotif(t, st, store.NotifyTypeModelDisabled, 0)

	for _, path := range []string{
		"/api/notifications",
		"/api/notifications/unread-count",
	} {
		if rec := do(t, h, "GET", path, nil, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s 未鉴权应 401，实际 %d", path, rec.Code)
		}
		if rec := do(t, h, "GET", path, nil, "test-token"); rec.Code != http.StatusOK {
			t.Errorf("GET %s 带凭据应 200，实际 %d", path, rec.Code)
		}
	}
}

func TestListNotificationsPagingAndCounts(t *testing.T) {
	s := notifyServer(t)
	for i := 0; i < 25; i++ {
		seedNotif(t, s.store, store.NotifyTypeQuotaWarn, 0)
	}
	read := seedNotif(t, s.store, store.NotifyTypeQuotaExceeded, 100)

	// 每次请求都要新的 recorder：复用会把上一个响应体追加进来
	get := func(query string) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		s.listNotifications(w, httptest.NewRequest("GET", "/api/notifications"+query, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", query, w.Code, w.Body.String())
		}
		return decodeObj(t, w)
	}

	// 默认 size=20
	body := get("")
	if got := body["total"].(float64); got != 26 {
		t.Errorf("total = %v, want 26", got)
	}
	if got := body["unread"].(float64); got != 25 {
		t.Errorf("unread = %v, want 25", got)
	}
	items := body["items"].([]any)
	if len(items) != 20 {
		t.Fatalf("默认 size 应为 20，实际 %d", len(items))
	}
	// 倒序：第一条是最新那条（已读的超限），说明 ORDER BY id DESC 生效
	first := items[0].(map[string]any)
	if first["id"].(float64) != float64(read.ID) {
		t.Errorf("应按 id 倒序，首条 id = %v, want %d", first["id"], read.ID)
	}

	// 第二页
	if got := len(get("?page=2")["items"].([]any)); got != 6 {
		t.Fatalf("第二页应有 6 条，实际 %d", got)
	}

	// size 超上限回落到默认值（不报错、也不放任拉全表）
	if got := len(get("?size=500")["items"].([]any)); got != 20 {
		t.Fatalf("size=500 应回落为默认 20，实际 %d", got)
	}
	// page/size 非法值按默认处理
	if got := len(get("?page=0&size=-1")["items"].([]any)); got != 20 {
		t.Fatalf("非法分页参数应按默认处理，实际 %d", got)
	}
	// 大 size 在合法范围内应生效
	if got := len(get("?size=200")["items"].([]any)); got != 26 {
		t.Fatalf("size=200 应返回全部 26 条，实际 %d", got)
	}

	// 只看未读
	body = get("?unread=1&size=100")
	if got := body["total"].(float64); got != 25 {
		t.Errorf("未读 total = %v, want 25", got)
	}
	if got := body["unread"].(float64); got != 25 {
		t.Errorf("unread = %v, want 25", got)
	}
	// 空列表必须是 []，不是 null（前端直接 .map）
	if items, ok := body["items"].([]any); !ok || items == nil {
		t.Fatalf("items 必须是数组: %v", body["items"])
	}
}

func TestListNotificationsEmptyIsArray(t *testing.T) {
	s := notifyServer(t)
	w := httptest.NewRecorder()
	s.listNotifications(w, httptest.NewRequest("GET", "/api/notifications", nil))
	body := decodeObj(t, w)
	items, ok := body["items"].([]any)
	if !ok || items == nil || len(items) != 0 {
		t.Fatalf("空库 items 应为 []，实际 %v", body["items"])
	}
	if body["total"].(float64) != 0 || body["unread"].(float64) != 0 {
		t.Fatalf("空库计数应为 0: %v", body)
	}
}

func TestNotificationReadUnreadDeleteHandlers(t *testing.T) {
	s := notifyServer(t)
	n := seedNotif(t, s.store, store.NotifyTypeQuotaWarn, 0)
	id := strconv.FormatInt(n.ID, 10)

	// 已读
	w := httptest.NewRecorder()
	s.markNotificationRead(w, withURLParam(httptest.NewRequest("POST", "/api/notifications/"+id+"/read", nil), "id", id))
	if w.Code != http.StatusOK {
		t.Fatalf("已读 = %d: %s", w.Code, w.Body.String())
	}
	if body := decodeObj(t, w); body["id"].(float64) != float64(n.ID) || body["read_at"].(float64) == 0 {
		t.Fatalf("响应不对: %v", body)
	}
	var read store.NotificationRead
	if err := s.store.DB.Where("notification_id = ? AND audience = ?", n.ID, store.NotifyAudienceAdmin).First(&read).Error; err != nil {
		t.Fatal(err)
	}
	if read.ReadAt == 0 {
		t.Fatal("已读未落库")
	}

	// 未读：该受众的已读行必须被删掉
	w = httptest.NewRecorder()
	s.markNotificationUnread(w, withURLParam(httptest.NewRequest("POST", "/api/notifications/"+id+"/unread", nil), "id", id))
	if w.Code != http.StatusOK {
		t.Fatalf("未读 = %d: %s", w.Code, w.Body.String())
	}
	var left int64
	if err := s.store.DB.Model(&store.NotificationRead{}).Where("notification_id = ?", n.ID).Count(&left).Error; err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("标记未读未生效，已读行还在 %d 条", left)
	}

	// 不存在的 id → 404
	w = httptest.NewRecorder()
	s.markNotificationRead(w, withURLParam(httptest.NewRequest("POST", "/api/notifications/9999/read", nil), "id", "9999"))
	if w.Code != http.StatusNotFound {
		t.Fatalf("不存在 id 应 404，实际 %d", w.Code)
	}
	// 非法 id → 400
	w = httptest.NewRecorder()
	s.deleteNotification(w, withURLParam(httptest.NewRequest("DELETE", "/api/notifications/abc", nil), "id", "abc"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 id 应 400，实际 %d", w.Code)
	}

	// 删除
	w = httptest.NewRecorder()
	s.deleteNotification(w, withURLParam(httptest.NewRequest("DELETE", "/api/notifications/"+id, nil), "id", id))
	if w.Code != http.StatusOK {
		t.Fatalf("删除 = %d: %s", w.Code, w.Body.String())
	}
	if got := decodeObj(t, w)["deleted"].(float64); got != float64(n.ID) {
		t.Fatalf("deleted = %v, want %d", got, n.ID)
	}
	w = httptest.NewRecorder()
	s.deleteNotification(w, withURLParam(httptest.NewRequest("DELETE", "/api/notifications/"+id, nil), "id", id))
	if w.Code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，实际 %d", w.Code)
	}
}

func TestNotificationReadAllAndDeleteReadHandlers(t *testing.T) {
	s := notifyServer(t)
	seedNotif(t, s.store, store.NotifyTypeQuotaWarn, 0)
	seedNotif(t, s.store, store.NotifyTypeQuotaWarn, 0)
	seedNotif(t, s.store, store.NotifyTypeModelDisabled, 0)

	w := httptest.NewRecorder()
	s.markAllNotificationsRead(w, httptest.NewRequest("POST", "/api/notifications/read-all", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("全部已读 = %d: %s", w.Code, w.Body.String())
	}
	if got := decodeObj(t, w)["updated"].(float64); got != 3 {
		t.Fatalf("updated = %v, want 3", got)
	}
	if n, _ := s.store.CountUnreadNotifications(store.NotificationScope{Admin: true}, store.NotifyAudienceAdmin); n != 0 {
		t.Fatalf("未读数应为 0，实际 %d", n)
	}

	// 清空已读：全删
	w = httptest.NewRecorder()
	s.deleteReadNotifications(w, httptest.NewRequest("DELETE", "/api/notifications/read", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("清空已读 = %d: %s", w.Code, w.Body.String())
	}
	if got := decodeObj(t, w)["deleted"].(float64); got != 3 {
		t.Fatalf("deleted = %v, want 3", got)
	}
	if _, total, _ := s.store.ListNotifications(store.NotificationScope{Admin: true}, store.NotifyAudienceAdmin, false, 10, 0); total != 0 {
		t.Fatalf("清空后应无剩余，实际 %d", total)
	}
}

func TestUnreadNotificationCountHandler(t *testing.T) {
	s := notifyServer(t)
	seedNotif(t, s.store, store.NotifyTypeQuotaWarn, 0)
	seedNotif(t, s.store, store.NotifyTypeQuotaWarn, 0)
	seedNotif(t, s.store, store.NotifyTypeQuotaWarn, 500)

	w := httptest.NewRecorder()
	s.unreadNotificationCount(w, httptest.NewRequest("GET", "/api/notifications/unread-count", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if got := decodeObj(t, w)["unread"].(float64); got != 2 {
		t.Fatalf("unread = %v, want 2", got)
	}
}
