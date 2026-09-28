package store

// ListNotifyChannels 列出全部通知渠道（最近创建的在前）。
func (s *Store) ListNotifyChannels() ([]NotifyChannel, error) {
	var chs []NotifyChannel
	if err := s.DB.Order("created_at DESC, id DESC").Find(&chs).Error; err != nil {
		return nil, err
	}
	return chs, nil
}

// ListEnabledNotifyChannels 列出启用的通知渠道，即告警的实际投递目标。
func (s *Store) ListEnabledNotifyChannels() ([]NotifyChannel, error) {
	var chs []NotifyChannel
	if err := s.DB.Where("enabled = ?", true).Order("id ASC").Find(&chs).Error; err != nil {
		return nil, err
	}
	return chs, nil
}

// GetNotifyChannel 按 ID 查询通知渠道。
func (s *Store) GetNotifyChannel(id int64) (*NotifyChannel, error) {
	var ch NotifyChannel
	if err := s.DB.First(&ch, id).Error; err != nil {
		return nil, err
	}
	return &ch, nil
}

// CreateNotifyChannel 创建通知渠道。Enabled 由调用方显式赋值（模型上没有 SQL 默认值，
// 见 NotifyChannel 注释），因此关闭状态能被如实写入。
func (s *Store) CreateNotifyChannel(ch *NotifyChannel) error {
	return s.DB.Create(ch).Error
}

// UpdateNotifyChannel 更新渠道配置。投递结果列（last_*）由投递路径单独写，
// 不在这里覆盖，否则编辑一次渠道就会把「最近一次发送是否成功」抹掉。
func (s *Store) UpdateNotifyChannel(ch *NotifyChannel) error {
	return s.DB.Model(&NotifyChannel{}).Where("id = ?", ch.ID).Updates(map[string]any{
		"name":    ch.Name,
		"type":    ch.Type,
		"url":     ch.URL,
		"secret":  ch.Secret,
		"headers": ch.Headers,
		"enabled": ch.Enabled,
	}).Error
}

// DeleteNotifyChannel 删除通知渠道。
func (s *Store) DeleteNotifyChannel(id int64) error {
	return s.DB.Delete(&NotifyChannel{}, id).Error
}

// TouchNotifyChannelResult 记录最近一次投递结果，供管理台判断告警是否真的发出去了。
func (s *Store) TouchNotifyChannelResult(id int64, status, errMsg string, at int64) error {
	return s.DB.Model(&NotifyChannel{}).Where("id = ?", id).Updates(map[string]any{
		"last_status":  status,
		"last_error":   errMsg,
		"last_sent_at": at,
	}).Error
}
