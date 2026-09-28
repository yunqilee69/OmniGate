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

func TestNotificationReadAndUnread(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	a := seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, "a")
	seedNotification(t, st, NotifyTypeQuotaExceeded, NotifyLevelError, "b")

	if n, err := st.CountUnreadNotifications(); err != nil || n != 2 {
		t.Fatalf("unread = %d, err = %v, want 2", n, err)
	}

	// 标记已读：read_at 落值，未读数减一
	n, err := st.MarkNotificationRead(a.ID, 1700000000)
	if err != nil || n != 1 {
		t.Fatalf("MarkNotificationRead = %d, %v", n, err)
	}
	if got, _ := st.CountUnreadNotifications(); got != 1 {
		t.Fatalf("unread = %d, want 1", got)
	}
	var row Notification
	if err := st.DB.First(&row, a.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.ReadAt != 1700000000 {
		t.Errorf("read_at = %d, want 1700000000", row.ReadAt)
	}

	// 标回未读：read_at 必须是 0。这里走的是 Updates(map) 而不是 struct，
	// 否则 GORM 会跳过带 default 标签字段的零值，标记未读静默失效。
	if n, err := st.MarkNotificationUnread(a.ID); err != nil || n != 1 {
		t.Fatalf("MarkNotificationUnread = %d, %v", n, err)
	}
	if err := st.DB.First(&row, a.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.ReadAt != 0 {
		t.Fatalf("read_at = %d, want 0（标记未读未生效）", row.ReadAt)
	}
	if got, _ := st.CountUnreadNotifications(); got != 2 {
		t.Fatalf("unread = %d, want 2", got)
	}

	// 不存在的 id：影响行数为 0，API 层据此报 404
	if n, err := st.MarkNotificationRead(9999, 1); err != nil || n != 0 {
		t.Fatalf("不存在的 id 应返回 0 行: n=%d err=%v", n, err)
	}
}

func TestNotificationMarkAllAndDeleteRead(t *testing.T) {
	st := setupTestDB(t)
	defer st.Close()

	a := seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, "a")
	b := seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, "b")
	seedNotification(t, st, NotifyTypeModelDisabled, NotifyLevelError, "c")

	if _, err := st.MarkNotificationRead(a.ID, 100); err != nil {
		t.Fatal(err)
	}
	// 全部已读：只吃仍在未读态的两条（a 的 read_at 已是 100，不匹配 read_at = 0）
	updated, err := st.MarkAllNotificationsRead(200)
	if err != nil || updated != 2 {
		t.Fatalf("MarkAllNotificationsRead = %d, %v, want 2", updated, err)
	}
	if got, _ := st.CountUnreadNotifications(); got != 0 {
		t.Fatalf("unread = %d, want 0", got)
	}

	// 删一条再验证「清空已读」只吃已读
	seedNotification(t, st, NotifyTypeQuotaWarn, NotifyLevelWarning, "d")
	deleted, err := st.DeleteReadNotifications()
	if err != nil || deleted != 3 {
		t.Fatalf("DeleteReadNotifications = %d, %v, want 3", deleted, err)
	}
	rows, total, err := st.ListNotifications(false, 10, 0)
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
	if _, err := st.MarkNotificationRead(ids[1], 1); err != nil {
		t.Fatal(err)
	}

	// 倒序：最新在前
	rows, total, err := st.ListNotifications(false, 3, 0)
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
	rows, _, err = st.ListNotifications(false, 3, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Title != "n2" || rows[1].Title != "n1" {
		t.Fatalf("第二页不对: %+v", titles(rows))
	}

	// 只看未读：total 与行数都不含已读那条
	rows, total, err = st.ListNotifications(true, 10, 0)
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

func titles(rows []Notification) []string {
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
	rows, total, err := st.ListNotifications(false, 100, 0)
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
		if _, err := st.MarkNotificationRead(n.ID, 1700000000); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := st.PruneNotifications(3); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.CountUnreadNotifications(); got != 2 {
		t.Errorf("剪枝后未读 = %d, want 2", got)
	}
	var read int64
	if err := st.DB.Model(&Notification{}).Where("read_at > 0").Count(&read).Error; err != nil {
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
	if got, _ := st.CountUnreadNotifications(); got != 2 {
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
