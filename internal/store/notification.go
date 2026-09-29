package store

import (
	"fmt"
	"strconv"
	"strings"

	"gorm.io/gorm"
)

// 站内通知的读写。
//
// 事实（notification）与已读（notification_read）分两张表：同一条事实同时出现在管理台
// 和多把密钥的门户里，各自的已读互不影响。受众取 "admin" 或 "vk:<id>"。
//
// 写已读走显式 SQL 而不是 Save 整行结构体：本项目已在 NotifyChannel.Enabled 上踩过
// GORM 跳过带 default 标签字段的零值。

// NotificationKeepRows 通知表保留条数上限。通知只由低频事件产生（模型不可用、配额跨档），
// 量级极小，用固定条数兜住增长即可，不单独开保留期配置。
const NotificationKeepRows = 500

// NotifyAudienceAdmin 管理台受众。门户受众由 VKAudience 生成。
const NotifyAudienceAdmin = "admin"

// VKAudience 一把密钥在门户里的已读受众。
func VKAudience(vkID int64) string { return fmt.Sprintf("vk:%d", vkID) }

// NotificationView 带上某个受众已读时刻的通知。ReadAt 为 0 表示该受众未读。
type NotificationView struct {
	Notification
	ReadAt int64 `json:"read_at" gorm:"column:read_at"`
}

// CreateNotification 追加一条通知（只增不改，系统产生）。
func (s *Store) CreateNotification(n *Notification) error {
	return s.DB.Create(n).Error
}

// NotificationScope 决定一个受众能看见哪些通知。
//
// Admin 为 true 时不过滤：管理台看见全部。否则只保留
//   - subject 为 "vk:<VKID>" 的配额类（独属于这把密钥），以及
//   - subject 为 "model:<id>" 且 id 落在 ModelIDs 里的模型健康类。
//
// ModelIDs 为空表示这把密钥用不到任何模型（白名单配错、或允许的路由都没有目标模型），
// 此时模型类一条都不给。渠道投递失败等其余类型只属于管理台，门户一律不给。
type NotificationScope struct {
	Admin    bool
	VKID     int64
	ModelIDs []int64
}

// scopeWhere 拼出该受众的可见条件，列名不带表前缀（调用方决定别名）。
// 管理台返回空串，调用方不加 WHERE。
func scopeWhere(scope NotificationScope) (string, []any) {
	if scope.Admin {
		return "", nil
	}
	vkSubject := VKAudience(scope.VKID)
	if len(scope.ModelIDs) == 0 {
		return "subject = ?", []any{vkSubject}
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(scope.ModelIDs)), ",")
	args := make([]any, 0, 1+len(scope.ModelIDs))
	args = append(args, vkSubject)
	for _, id := range scope.ModelIDs {
		args = append(args, fmt.Sprintf("model:%d", id))
	}
	return "subject = ? OR subject IN (" + placeholders + ")", args
}

// ListNotifications 按 id 倒序分页，只取 scope 内的行，并带上 audience 的已读时刻。
// unreadOnly 只取该受众未读的；返回当页行与符合条件的总数。
func (s *Store) ListNotifications(scope NotificationScope, audience string, unreadOnly bool, limit, offset int) ([]NotificationView, int64, error) {
	// count 与分页各自构造一次查询：GORM 的 finisher 会污染复用的 statement。
	total := int64(0)
	if err := s.notificationCount(scope, audience, unreadOnly).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []NotificationView
	err := s.notificationSelect(scope, audience, unreadOnly).
		Order("notification.id DESC").Limit(limit).Offset(offset).
		Scan(&rows).Error
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// CountUnreadNotifications 该受众在 scope 内的未读数，供顶栏角标轮询。
func (s *Store) CountUnreadNotifications(scope NotificationScope, audience string) (int64, error) {
	var n int64
	err := s.notificationCount(scope, audience, true).Count(&n).Error
	return n, err
}

// notificationCount 事实表上的计数。未读用相关子查询而不是 JOIN 后判 NULL，
// 这样 Count 不会因为连接把行数乘出来；三种方言都支持。
func (s *Store) notificationCount(scope NotificationScope, audience string, unreadOnly bool) *gorm.DB {
	q := s.DB.Model(&Notification{})
	if clause, args := scopeWhere(scope); clause != "" {
		q = q.Where(clause, args...)
	}
	if unreadOnly {
		q = q.Where(unreadExistsSQL(false), audience)
	}
	return q
}

// notificationSelect 事实表左连该受众的已读行，读不到则为 0。
func (s *Store) notificationSelect(scope NotificationScope, audience string, unreadOnly bool) *gorm.DB {
	q := s.DB.Table("notification").
		Select("notification.*, COALESCE(r.read_at, 0) AS read_at").
		Joins("LEFT JOIN notification_read r ON r.notification_id = notification.id AND r.audience = ?", audience)
	if clause, args := scopeWhere(scope); clause != "" {
		q = q.Where(clause, args...)
	}
	if unreadOnly {
		q = q.Where("r.notification_id IS NULL")
	}
	return q
}

// unreadExistsSQL 该受众有（或没有）已读行。列名不带表前缀，配合 Model(&Notification{}) 使用。
func unreadExistsSQL(exists bool) string {
	op := "NOT EXISTS"
	if exists {
		op = "EXISTS"
	}
	return op + " (SELECT 1 FROM notification_read r WHERE r.notification_id = notification.id AND r.audience = ?)"
}

// notificationInScope id 存在且落在 scope 内。
// false 且 err 为 nil 表示不存在或该受众看不见——对外统一 404，不泄露「有这条但你不能看」。
func (s *Store) notificationInScope(id int64, scope NotificationScope) (bool, error) {
	q := s.DB.Model(&Notification{}).Where("id = ?", id)
	if clause, args := scopeWhere(scope); clause != "" {
		q = q.Where(clause, args...)
	}
	var n int64
	if err := q.Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// MarkNotificationRead 为 audience 标记单条已读。
// 返回 0 表示 id 不存在或不在 scope 内（调用方据此 404）；重复标记也返回 1（幂等）。
func (s *Store) MarkNotificationRead(id int64, scope NotificationScope, audience string, at int64) (int64, error) {
	ok, err := s.notificationInScope(id, scope)
	if err != nil || !ok {
		return 0, err
	}
	prefix := s.dialect().ConflictUpdatePrefix([]string{"notification_id", "audience"})
	res := s.DB.Exec(
		"INSERT INTO notification_read (notification_id, audience, read_at) VALUES (?, ?, ?) "+
			prefix+"read_at = ?",
		id, audience, at, at)
	if res.Error != nil {
		return 0, res.Error
	}
	return 1, nil
}

// MarkNotificationUnread 为 audience 标记单条未读（删掉该受众的已读行）。
// 本来就未读也返回 1（幂等）；只有看不见才返回 0。
func (s *Store) MarkNotificationUnread(id int64, scope NotificationScope, audience string) (int64, error) {
	ok, err := s.notificationInScope(id, scope)
	if err != nil || !ok {
		return 0, err
	}
	res := s.DB.Where("notification_id = ? AND audience = ?", id, audience).Delete(&NotificationRead{})
	if res.Error != nil {
		return 0, res.Error
	}
	return 1, nil
}

// MarkAllNotificationsRead 把 scope 内该受众尚未读过的全部标已读，返回新标的条数。
func (s *Store) MarkAllNotificationsRead(scope NotificationScope, audience string, at int64) (int64, error) {
	where := unreadExistsSQL(false)
	args := []any{audience, at, audience}
	if clause, scopeArgs := scopeWhere(scope); clause != "" {
		where = "(" + clause + ") AND " + where
		args = append([]any{audience, at}, append(scopeArgs, audience)...)
	}
	// MySQL 拒绝 INSERT...SELECT 直接读同一张正在写的表，包一层派生表绕开。
	// SQLite / Postgres 对这层包装同样合法。
	res := s.DB.Exec(
		"INSERT INTO notification_read (notification_id, audience, read_at) "+
			"SELECT id, ?, ? FROM (SELECT id FROM notification WHERE "+where+") AS unread_ids",
		args...)
	return res.RowsAffected, res.Error
}

// DeleteNotification 删除单条事实及其全部受众的已读行。
// 删除是管理台动作（事实只有一份）；返回 0 表示 id 不存在。
func (s *Store) DeleteNotification(id int64) (int64, error) {
	return s.deleteNotifications([]int64{id})
}

// DeleteReadNotifications 删除 scope 内、且该受众已读的事实行（连带所有受众的已读行）。
// 管理台只删自己已读的，不会误删门户还没看过、而管理台也没读的通知。门户没有清空入口。
func (s *Store) DeleteReadNotifications(scope NotificationScope, audience string) (int64, error) {
	where := unreadExistsSQL(true)
	args := []any{audience}
	if clause, scopeArgs := scopeWhere(scope); clause != "" {
		where = "(" + clause + ") AND " + where
		args = append(scopeArgs, args...)
	}
	var ids []int64
	if err := s.DB.Model(&Notification{}).Where(where, args...).Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	return s.deleteNotifications(ids)
}

// deleteNotifications 删事实行并清掉它们的全部已读行。空列表是空操作。
func (s *Store) deleteNotifications(ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tx := s.DB.Begin()
	if err := tx.Where("notification_id IN ?", ids).Delete(&NotificationRead{}).Error; err != nil {
		tx.Rollback()
		return 0, err
	}
	res := tx.Where("id IN ?", ids).Delete(&Notification{})
	if res.Error != nil {
		tx.Rollback()
		return 0, res.Error
	}
	if err := tx.Commit().Error; err != nil {
		return 0, err
	}
	return res.RowsAffected, nil
}

// PruneNotifications 剪枝：已读与未读各自保留最新 keep 条。通知由低频事件产生，量级极小，
// 用固定条数上限兜住增长，不给它单独开一个保留期配置。
//
// 「已读」按管理台口径：管理台是全量受众，它读过的才算已读。门户的已读不参与分类，
// 否则一把密钥把旧通知标读会改变全局的剪枝窗口。
//
// 已读与未读分开计数，是因为按总行数一刀切会让未读通知被更新的已读通知挤出窗口后静默消失：
// 用户刚打开抽屉前，一条还没看的告警就被清掉了。分开后未读只有在自身积压超过 keep 时才会
// 丢最旧的几条（上限 2×keep 行，量级依旧可忽略）。
//
// 不用 NOT IN (SELECT ... LIMIT n)：MySQL 明确不支持 IN/ALL/ANY/SOME 子查询里带 LIMIT。
// 先取出该类别第 keep 新的 id（行数不足时扫出 nil，即无需剪枝），再删比它更旧的行。
// id 唯一，不存在并列问题。
func (s *Store) PruneNotifications(keep int) (int64, error) {
	if keep <= 0 {
		return 0, nil
	}
	classes := []string{
		unreadExistsSQL(true),
		unreadExistsSQL(false),
	}
	var deleted int64
	for _, class := range classes {
		// 先取一列再看长度：Pluck 进 *int64 时，没有行并不会把它留成 nil。
		var cutoff []int64
		err := s.DB.Model(&Notification{}).Where(class, NotifyAudienceAdmin).
			Order("id DESC").Offset(keep-1).Limit(1).Pluck("id", &cutoff).Error
		if err != nil {
			return deleted, err
		}
		if len(cutoff) == 0 {
			continue
		}
		var ids []int64
		if err := s.DB.Model(&Notification{}).
			Where(class+" AND id < ?", NotifyAudienceAdmin, cutoff[0]).
			Pluck("id", &ids).Error; err != nil {
			return deleted, err
		}
		n, err := s.deleteNotifications(ids)
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	return deleted, nil
}

// ModelsReachableByRoutes 这些路由（含其兜底模型）实际会用到的模型 id。
// 路由被删、或目标行被删之后，模型不再可达，返回里就没有它——门户据此不再展示它的健康通知。
func (s *Store) ModelsReachableByRoutes(routeIDs []int64) ([]int64, error) {
	if len(routeIDs) == 0 {
		return nil, nil
	}
	seen := map[int64]struct{}{}
	var targetIDs []int64
	if err := s.DB.Model(&RouteTarget{}).Where("route_id IN ?", routeIDs).Pluck("model_id", &targetIDs).Error; err != nil {
		return nil, err
	}
	for _, id := range targetIDs {
		seen[id] = struct{}{}
	}
	var fallbacks []int64
	if err := s.DB.Model(&Route{}).Where("id IN ? AND fallback_model_id > 0", routeIDs).
		Pluck("fallback_model_id", &fallbacks).Error; err != nil {
		return nil, err
	}
	for _, id := range fallbacks {
		seen[id] = struct{}{}
	}
	out := make([]int64, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	return out, nil
}

// ParseVKSubject 解析 "vk:<id>"。不是该形式返回 0, false。
func ParseVKSubject(subject string) (int64, bool) {
	rest, ok := strings.CutPrefix(subject, "vk:")
	if !ok || rest == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// migrateNotificationReads 把旧版 notification.read_at 搬到管理台受众的已读行，然后删掉该列。
//
// 已读拆表之前，read_at 是事实行上的一列，只表达「管理台读过没有」（门户当时没有自己的已读）。
// GORM AutoMigrate 只加列不删列，所以升级后这列还在；不搬的话管理员已读过的通知会全部重新变未读。
// 列已经不在（新库，或已经迁过）时直接返回。
//
// 不能用 Migrator().HasColumn / DropColumn：那两个只认结构体上还在的字段，而 ReadAt
// 正是从 Notification 上拆掉的，问它们永远得到「没有这列」。
func (s *Store) migrateNotificationReads() error {
	exists, err := s.notificationColumnExists("read_at")
	if err != nil || !exists {
		return err
	}
	prefix := s.dialect().ConflictIgnoreTail([]string{"notification_id", "audience"})
	// 不包派生表：SQLite 3.41 会把 ON CONFLICT 解析成子查询的一部分而报语法错误。
	// 源表与目标表不同，MySQL 的「同表读写」限制在这里也不触发。
	err = s.DB.Exec(
		"INSERT INTO notification_read (notification_id, audience, read_at) "+
			"SELECT id, ?, read_at FROM notification WHERE read_at > 0 "+
			prefix,
		NotifyAudienceAdmin).Error
	if err != nil {
		return err
	}
	return s.DB.Exec("ALTER TABLE notification DROP COLUMN read_at").Error
}

// notificationColumnExists 事实表上是否还有这个列。三种方言各查各的系统目录。
func (s *Store) notificationColumnExists(column string) (bool, error) {
	var n int64
	var q string
	switch {
	case s.dialect().IsSQLite():
		q = `SELECT COUNT(*) FROM pragma_table_info('notification') WHERE name = ?`
	case s.dialect().IsMySQL():
		q = `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = DATABASE() AND table_name = 'notification' AND column_name = ?`
	default:
		q = `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = 'notification' AND column_name = ?`
	}
	if err := s.DB.Raw(q, column).Scan(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// SetModelNotifiedStatus 记录模型的通知去重态（"" 或 "disabled"）。
func (s *Store) SetModelNotifiedStatus(modelID int64, status string) error {
	return s.DB.Model(&Model{}).Where("id = ?", modelID).Updates(map[string]any{"notified_status": status}).Error
}
