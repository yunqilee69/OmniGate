package store

// Notification 站内通知的读写。
//
// 写操作一律走 Updates(map)，不用 Updates(struct)：本表 read_at 的合法值包含 0
// （标记未读就是把 0 写回去），而 GORM 对带 default 标签的字段会跳过零值。
// 同样的坑本项目已在 NotifyChannel.Enabled 上踩过一次。

// NotificationKeepRows 通知表保留条数上限。通知只由低频事件产生（模型不可用、配额跨档），
// 量级极小，用固定条数兜住增长即可，不单独开保留期配置。
const NotificationKeepRows = 500

// CreateNotification 追加一条通知（只增不改，系统产生）。
func (s *Store) CreateNotification(n *Notification) error {
	return s.DB.Create(n).Error
}

// ListNotifications 按 id 倒序分页。unreadOnly 只取未读；返回当页行与符合条件的总数。
func (s *Store) ListNotifications(unreadOnly bool, limit, offset int) ([]Notification, int64, error) {
	// count 与分页各自构造一次查询：GORM 的 finisher 会污染复用的 statement。
	total := int64(0)
	countQ := s.DB.Model(&Notification{})
	if unreadOnly {
		countQ = countQ.Where("read_at = 0")
	}
	if err := countQ.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	listQ := s.DB.Model(&Notification{})
	if unreadOnly {
		listQ = listQ.Where("read_at = 0")
	}
	var rows []Notification
	if err := listQ.Order("id DESC").Limit(limit).Offset(offset).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// CountUnreadNotifications 未读数，供顶栏角标轮询。
func (s *Store) CountUnreadNotifications() (int64, error) {
	var n int64
	err := s.DB.Model(&Notification{}).Where("read_at = 0").Count(&n).Error
	return n, err
}

// MarkNotificationRead 标记单条已读，返回影响行数（0 表示 id 不存在）。
func (s *Store) MarkNotificationRead(id int64, at int64) (int64, error) {
	res := s.DB.Model(&Notification{}).Where("id = ?", id).Updates(map[string]any{"read_at": at})
	return res.RowsAffected, res.Error
}

// MarkNotificationUnread 标记单条未读。
func (s *Store) MarkNotificationUnread(id int64) (int64, error) {
	res := s.DB.Model(&Notification{}).Where("id = ?", id).Updates(map[string]any{"read_at": 0})
	return res.RowsAffected, res.Error
}

// MarkAllNotificationsRead 全部标记已读，返回影响行数。
func (s *Store) MarkAllNotificationsRead(at int64) (int64, error) {
	res := s.DB.Model(&Notification{}).Where("read_at = 0").Updates(map[string]any{"read_at": at})
	return res.RowsAffected, res.Error
}

// DeleteNotification 删除单条，返回影响行数。
func (s *Store) DeleteNotification(id int64) (int64, error) {
	res := s.DB.Where("id = ?", id).Delete(&Notification{})
	return res.RowsAffected, res.Error
}

// DeleteReadNotifications 清空已读通知（未读不动）。
func (s *Store) DeleteReadNotifications() (int64, error) {
	res := s.DB.Where("read_at > 0").Delete(&Notification{})
	return res.RowsAffected, res.Error
}

// PruneNotifications 剪枝：已读与未读各自保留最新 keep 条。通知由低频事件产生，量级极小，
// 用固定条数上限兜住增长，不给它单独开一个保留期配置。
//
// 已读与未读分开计数，是因为按总行数一刀切会让未读通知被更新的已读通知挤出窗口后静默消失：
// 用户刚打开抽屉前，一条还没看的告警就被清掉了。分开后未读只有在自身积压超过 keep 时才会
// 丢最旧的几条（上限 2×keep 行，量级依旧可忽略）。
//
// 不用 NOT IN (SELECT ... LIMIT n)：MySQL 明确不支持 IN/ALL/ANY/SOME 子查询里带 LIMIT，
// 改用「取该类别第 keep 新的 id，再删比它更旧的行」——行数不足 keep 时子查询返回 NULL，
// id < NULL 不匹配任何行，恰好就是「无需剪枝」。id 唯一，不存在并列问题。
func (s *Store) PruneNotifications(keep int) (int64, error) {
	if keep <= 0 {
		return 0, nil
	}
	var deleted int64
	for _, class := range []string{"read_at > 0", "read_at = 0"} {
		res := s.DB.Exec(
			"DELETE FROM notification WHERE "+class+
				" AND id < (SELECT id FROM notification WHERE "+class+" ORDER BY id DESC LIMIT 1 OFFSET ?)", keep-1)
		if res.Error != nil {
			return deleted, res.Error
		}
		deleted += res.RowsAffected
	}
	return deleted, nil
}

// SetModelNotifiedStatus 记录模型的通知去重态（” 或 'disabled'）。
func (s *Store) SetModelNotifiedStatus(modelID int64, status string) error {
	return s.DB.Model(&Model{}).Where("id = ?", modelID).Updates(map[string]any{"notified_status": status}).Error
}
