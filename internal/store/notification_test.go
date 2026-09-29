package store

import (
	"testing"
)

func seedNotification(t *testing.T, st *Store, typ, level, title string) *Notification {
	t.Helper()
	n := &Notification{Type: typ, Level: level, Title: title, Body: "body", Subject: "vk:1"}
	if err := st.CreateNotification(n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 存储层单测默认以管理台受众操作：它看得见全部事实。门户范围另有专门用例。
var adminScope = NotificationScope{Admin: true}

func TestNotificationReadAndUnread(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	a := seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, "a")
	seedNotification(t, st, NotifyTypeQuotaExceeded, NotifyLevelError, "b")

	if n, err := st.CountUnreadNotifications(adminScope, NotifyAudienceAdmin); err != nil || n != 2 {
		t.Fatalf("unread = %d, err = %v, want 2", n, err)
	}

	// 标记已读：已读时刻落在 notification_read，事实行不动，未读数减一
	n, err := st.MarkNotificationRead(a.ID, adminScope, NotifyAudienceAdmin, 1700000000)
	if err != nil || n != 1 {
		t.Fatalf("MarkNotificationRead = %d, %v", n, err)
	}
	if got, _ := st.CountUnreadNotifications(adminScope, NotifyAudienceAdmin); got != 1 {
		t.Fatalf("unread = %d, want 1", got)
	}
	var read NotificationRead
	if err := st.DB.Where("notification_id = ? AND audience = ?", a.ID, NotifyAudienceAdmin).First(&read).Error; err != nil {
		t.Fatal(err)
	}
	if read.ReadAt != 1700000000 {
		t.Errorf("read_at = %d, want 1700000000", read.ReadAt)
	}

	// 标回未读：删掉该受众的已读行。重复标记也必须生效，不能因为「写零值被跳过」而留着。
	if n, err := st.MarkNotificationUnread(a.ID, adminScope, NotifyAudienceAdmin); err != nil || n != 1 {
		t.Fatalf("MarkNotificationUnread = %d, %v", n, err)
	}
	var left int64
	if err := st.DB.Model(&NotificationRead{}).Where("notification_id = ?", a.ID).Count(&left).Error; err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("已读行还在 %d 条，标记未读未生效", left)
	}
	if got, _ := st.CountUnreadNotifications(adminScope, NotifyAudienceAdmin); got != 2 {
		t.Fatalf("unread = %d, want 2", got)
	}

	// 不存在的 id：影响行数为 0，API 层据此报 404
	if n, err := st.MarkNotificationRead(9999, adminScope, NotifyAudienceAdmin, 1); err != nil || n != 0 {
		t.Fatalf("不存在的 id 应返回 0 行: n=%d err=%v", n, err)
	}
}

func TestNotificationMarkAllAndDeleteRead(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	a := seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, "a")
	b := seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, "b")
	seedNotification(t, st, NotifyTypeModelDisabled, NotifyLevelError, "c")

	if _, err := st.MarkNotificationRead(a.ID, adminScope, NotifyAudienceAdmin, 100); err != nil {
		t.Fatal(err)
	}
	// 全部已读：只吃仍在未读态的两条（a 已有已读行，不重复插入）
	updated, err := st.MarkAllNotificationsRead(adminScope, NotifyAudienceAdmin, 200)
	if err != nil || updated != 2 {
		t.Fatalf("MarkAllNotificationsRead = %d, %v, want 2", updated, err)
	}
	if got, _ := st.CountUnreadNotifications(adminScope, NotifyAudienceAdmin); got != 0 {
		t.Fatalf("unread = %d, want 0", got)
	}

	// 删一条再验证「清空已读」只吃已读
	seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, "d")
	deleted, err := st.DeleteReadNotifications(adminScope, NotifyAudienceAdmin)
	if err != nil || deleted != 3 {
		t.Fatalf("DeleteReadNotifications = %d, %v, want 3", deleted, err)
	}
	rows, total, err := st.ListNotifications(adminScope, NotifyAudienceAdmin, false, 10, 0)
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("剩余 total=%d len=%d err=%v, want 1", total, len(rows), err)
	}
	if rows[0].Title != "d" {
		t.Fatalf("未读的那条应被保留，实际 %q", rows[0].Title)
	}
	if _, err := st.DeleteNotification(b.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.DeleteNotification(9999); got != 0 {
		t.Fatalf("删除不存在的 id 应返回 0 行，got %d", got)
	}
}

func TestNotificationListOrderAndPaging(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	var ids []int64
	for _, title := range []string{"n1", "n2", "n3", "n4", "n5"} {
		ids = append(ids, seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, title).ID)
	}
	// 把 n2 标为已读，用于验证 unread 过滤
	if _, err := st.MarkNotificationRead(ids[1], adminScope, NotifyAudienceAdmin, 1); err != nil {
		t.Fatal(err)
	}

	// 倒序：最新在前
	rows, total, err := st.ListNotifications(adminScope, NotifyAudienceAdmin, false, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 5 {
		t.Fatalf("total = %d, want 5", total)
	}
	if len(rows) != 3 || rows[0].Title != "n5" || rows[1].Title != "n4" || rows[2].Title != "n3" {
		t.Fatalf("首页应是最新 3 条且倒序: %+v", titles(rows))
	}

	// 第二页
	rows, _, err = st.ListNotifications(adminScope, NotifyAudienceAdmin, false, 3, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Title != "n2" || rows[1].Title != "n1" {
		t.Fatalf("第二页不对: %+v", titles(rows))
	}

	// 只看未读：total 与行数都不含已读那条
	rows, total, err = st.ListNotifications(adminScope, NotifyAudienceAdmin, true, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 || len(rows) != 4 {
		t.Fatalf("unread 过滤后 total=%d len=%d, want 4", total, len(rows))
	}
	for _, r := range rows {
		if r.ReadAt != 0 {
			t.Fatalf("unread 过滤漏出已读行: %+v", r)
		}
	}
}

func titles(rows []NotificationView) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Title)
	}
	return out
}

func TestPruneNotificationsKeepsNewest(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	var lastID int64
	for i := 0; i < 10; i++ {
		lastID = seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, "n").ID
	}

	deleted, err := st.PruneNotifications(4)
	if err != nil || deleted != 6 {
		t.Fatalf("PruneNotifications = %d, %v, want 6", deleted, err)
	}
	rows, total, err := st.ListNotifications(adminScope, NotifyAudienceAdmin, false, 100, 0)
	if err != nil || total != 4 || len(rows) != 4 {
		t.Fatalf("prune 后 total=%d len=%d err=%v, want 4", total, len(rows), err)
	}
	if rows[0].ID != lastID {
		t.Fatalf("应保留最新那条 id=%d，实际 %d", lastID, rows[0].ID)
	}
	// 数量未超上限时不动
	if n, err := st.PruneNotifications(4); err != nil || n != 0 {
		t.Fatalf("未超上限不应删除: n=%d err=%v", n, err)
	}
	// keep <= 0 视为不剪枝（防御性）
	if n, err := st.PruneNotifications(0); err != nil || n != 0 {
		t.Fatalf("keep=0 应跳过: n=%d err=%v", n, err)
	}
}

func TestSetModelNotifiedStatus(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	p := &Provider{Name: "p", BaseURL: "https://x.invalid"}
	if err := st.DB.Create(p).Error; err != nil {
		t.Fatal(err)
	}
	m := &Model{ProviderID: p.ID, Name: "m", Type: "chat", Protocol: "completions"}
	if err := st.DB.Create(m).Error; err != nil {
		t.Fatal(err)
	}

	if err := st.SetModelNotifiedStatus(m.ID, "disabled"); err != nil {
		t.Fatal(err)
	}
	var got Model
	if err := st.DB.First(&got, m.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.NotifiedStatus != "disabled" {
		t.Fatalf("notified_status = %q, want disabled", got.NotifiedStatus)
	}
	// 清空（恢复后重新武装）：空串必须真的写回去
	if err := st.SetModelNotifiedStatus(m.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.First(&got, m.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.NotifiedStatus != "" {
		t.Fatalf("notified_status = %q, want ''", got.NotifiedStatus)
	}
}

// TestPruneNotificationsKeepsUnread 锁定剪枝不会吞掉未读：2 条较早的未读后面跟 4 条已读，
// keep=3 时按总行数一刀切会把两条未读全挤出去，用户还没打开抽屉就没了。
func TestPruneNotificationsKeepsUnread(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	for _, title := range []string{"unread-1", "unread-2"} {
		seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, title)
	}
	for _, title := range []string{"read-1", "read-2", "read-3", "read-4"} {
		n := seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, title)
		if _, err := st.MarkNotificationRead(n.ID, adminScope, NotifyAudienceAdmin, 1700000000); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := st.PruneNotifications(3); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.CountUnreadNotifications(adminScope, NotifyAudienceAdmin); got != 2 {
		t.Errorf("剪枝后未读 = %d, want 2", got)
	}
	var read int64
	if err := st.DB.Model(&NotificationRead{}).Where("audience = ?", NotifyAudienceAdmin).Count(&read).Error; err != nil {
		t.Fatal(err)
	}
	if read != 3 {
		t.Errorf("已读剩 %d 条, want 3", read)
	}
}

// TestPruneNotificationsBoundsUnread 未读也受同一个上限约束：长期不读不会让表无限增长，
// 丢的只是最旧的那几条。
func TestPruneNotificationsBoundsUnread(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	for _, title := range []string{"u1", "u2", "u3", "u4", "u5"} {
		seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, title)
	}
	if _, err := st.PruneNotifications(2); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.CountUnreadNotifications(adminScope, NotifyAudienceAdmin); got != 2 {
		t.Fatalf("未读 = %d, want 2", got)
	}
	var titles []string
	if err := st.DB.Model(&Notification{}).Order("id").Pluck("title", &titles).Error; err != nil {
		t.Fatal(err)
	}
	if len(titles) != 2 || titles[0] != "u4" || titles[1] != "u5" {
		t.Errorf("保留的应是最新两条，实际 %v", titles)
	}
}

// TestNotificationScopeIsolatesAudiences 锁定门户的可见范围与已读隔离：
// 配额通知只给对应密钥，模型通知只给能用到该模型的密钥，渠道投递失败只给管理台；
// 一把密钥标已读不影响管理台，也不影响另一把密钥。
func TestNotificationScopeIsolatesAudiences(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	own := &Notification{Type: NotifyTypeQuotaWarn, Level: NotifyLevelWarning, Title: "own", Subject: "vk:7"}
	other := &Notification{Type: NotifyTypeQuotaExceeded, Level: NotifyLevelError, Title: "other", Subject: "vk:8"}
	reachable := &Notification{Type: NotifyTypeModelDisabled, Level: NotifyLevelError, Title: "model-in", Subject: "model:3"}
	unreachable := &Notification{Type: NotifyTypeModelRecovered, Level: NotifyLevelInfo, Title: "model-out", Subject: "model:9"}
	channel := &Notification{Type: NotifyTypeQuotaDeliveryFailed, Level: NotifyLevelWarning, Title: "channel", Subject: "channel:1"}
	for _, n := range []*Notification{own, other, reachable, unreachable, channel} {
		if err := st.CreateNotification(n); err != nil {
			t.Fatal(err)
		}
	}

	vkScope := NotificationScope{VKID: 7, ModelIDs: []int64{3}}
	vkAud := VKAudience(7)
	rows, total, err := st.ListNotifications(vkScope, vkAud, false, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("门户应只看到自己的配额 + 可达模型，total=%d len=%d titles=%v", total, len(rows), titles(rows))
	}
	got := map[string]bool{}
	for _, r := range rows {
		got[r.Title] = true
		if r.ReadAt != 0 {
			t.Fatalf("新通知对门户应是未读: %+v", r)
		}
	}
	if !got["own"] || !got["model-in"] {
		t.Fatalf("门户看到的不对: %v", titles(rows))
	}

	// 密钥标已读：只动自己的已读行。管理台与另一把密钥的未读数不变。
	if n, err := st.MarkNotificationRead(own.ID, vkScope, vkAud, 50); err != nil || n != 1 {
		t.Fatalf("门户标记已读 = %d, %v", n, err)
	}
	if n, err := st.MarkNotificationRead(other.ID, vkScope, vkAud, 50); err != nil || n != 0 {
		t.Fatalf("门户不能标记别人的配额通知: n=%d err=%v", n, err)
	}
	if n, err := st.MarkNotificationRead(channel.ID, vkScope, vkAud, 50); err != nil || n != 0 {
		t.Fatalf("门户不能标记渠道通知: n=%d err=%v", n, err)
	}
	if got, _ := st.CountUnreadNotifications(vkScope, vkAud); got != 1 {
		t.Fatalf("门户未读 = %d, want 1", got)
	}
	if got, _ := st.CountUnreadNotifications(adminScope, NotifyAudienceAdmin); got != 5 {
		t.Fatalf("管理台未读 = %d, want 5（不受门户已读影响）", got)
	}
	otherScope := NotificationScope{VKID: 8}
	if got, _ := st.CountUnreadNotifications(otherScope, VKAudience(8)); got != 1 {
		t.Fatalf("另一把密钥未读 = %d, want 1", got)
	}

	// 不限模型（ModelIDs 为空）时，模型类一条都不给，只剩自己的配额。
	none, total, err := st.ListNotifications(NotificationScope{VKID: 7}, vkAud, false, 10, 0)
	if err != nil || total != 1 || none[0].Title != "own" {
		t.Fatalf("无可达模型时应只剩自己的配额: total=%d rows=%v err=%v", total, titles(none), err)
	}
}

func TestModelsReachableByRoutes(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	p := &Provider{Name: "p", BaseURL: "https://x.invalid"}
	if err := st.DB.Create(p).Error; err != nil {
		t.Fatal(err)
	}
	mk := func(name string) int64 {
		t.Helper()
		m := &Model{ProviderID: p.ID, Name: name, Type: "chat", Protocol: "completions"}
		if err := st.DB.Create(m).Error; err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	target := mk("target")
	fallback := mk("fallback")
	mk("unrelated")

	rt := &Route{Name: "rt", Endpoint: "completions", FallbackModelID: fallback}
	if err := st.DB.Create(rt).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&RouteTarget{RouteID: rt.ID, ModelID: target, Weight: 1}).Error; err != nil {
		t.Fatal(err)
	}

	got, err := st.ModelsReachableByRoutes([]int64{rt.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !containsID(got, target) || !containsID(got, fallback) {
		t.Fatalf("可达模型 = %v, want target %d 与 fallback %d", got, target, fallback)
	}
	empty, err := st.ModelsReachableByRoutes(nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("空路由列表应返回空: %v %v", empty, err)
	}
}

// TestMigrateNotificationReads 旧库的 read_at 在事实行上。升级后必须变成管理台的已读行，
// 并且列被删掉；再打开一次不能把已读行重复插入或报错。
func TestMigrateNotificationReads(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	if err := st.DB.Exec("ALTER TABLE notification ADD COLUMN read_at INTEGER NOT NULL DEFAULT 0").Error; err != nil {
		t.Fatal(err)
	}
	read := &Notification{Type: NotifyTypeQuotaWarn, Level: NotifyLevelWarning, Title: "read", Subject: "vk:1"}
	unread := &Notification{Type: NotifyTypeModelDisabled, Level: NotifyLevelError, Title: "unread", Subject: "model:2"}
	for _, n := range []*Notification{read, unread} {
		if err := st.CreateNotification(n); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DB.Exec("UPDATE notification SET read_at = ? WHERE id = ?", 1700000000, read.ID).Error; err != nil {
		t.Fatal(err)
	}

	if err := st.migrateNotificationReads(); err != nil {
		t.Fatal(err)
	}
	exists, err := st.notificationColumnExists("read_at")
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("迁移后 read_at 列应被删除")
	}
	var rows []NotificationRead
	if err := st.DB.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].NotificationID != read.ID || rows[0].Audience != NotifyAudienceAdmin || rows[0].ReadAt != 1700000000 {
		t.Fatalf("已读行 = %+v, want 管理台受众的一条", rows)
	}
	if got, _ := st.CountUnreadNotifications(adminScope, NotifyAudienceAdmin); got != 1 {
		t.Fatalf("迁移后未读 = %d, want 1", got)
	}

	// 幂等：列已不在，再跑一次什么都不做。
	if err := st.migrateNotificationReads(); err != nil {
		t.Fatal(err)
	}
	var again int64
	if err := st.DB.Model(&NotificationRead{}).Count(&again).Error; err != nil {
		t.Fatal(err)
	}
	if again != 1 {
		t.Fatalf("重复迁移后已读行 = %d, want 1", again)
	}
}

func containsID(ids []int64, want int64) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}
