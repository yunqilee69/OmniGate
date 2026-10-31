package store

import "gorm.io/gorm"

// 自动恢复的候选模式。
const (
	ProbeModeBannedAny    = "banned_any"
	ProbeModeDisabledOnly = "disabled_only"
)

// ProbeCandidate 是一条可参与定时探测的「模型 × 密钥」禁用组合。
// 只取恢复所需的最小字段，避免在循环里反复查模型/密钥。
type ProbeCandidate struct {
	BanID          int64  `gorm:"column:ban_id"`
	ModelID        int64  `gorm:"column:model_id"`
	KeyID          int64  `gorm:"column:key_id"`
	ModelName      string `gorm:"column:model_name"`
	ModelType      string `gorm:"column:model_type"`
	LastError      string `gorm:"column:last_error"`
	FailCount      int    `gorm:"column:fail_count"`
	ProbeFailCount int    `gorm:"column:probe_fail_count"`
	LastProbeAt    int64  `gorm:"column:last_probe_at"`
	NextProbeAt    int64  `gorm:"column:next_probe_at"`
}

// ListProbeCandidates 返回当前可以探测的自动禁用组合。
//
// 只选 origin=auto（手动禁用永不自动恢复）；要求 model_key 绑定仍在、密钥与模型同提供商
// （与 router.Selector / ModelHealth 同口径）；类型的空值按 chat 处理；租约未过期。
// 认证类错误默认排除：401/403 不会自愈，高频重试还可能触发上游风控。
func (s *Store) ListProbeCandidates(now int64, types []string, includeAuth bool) ([]ProbeCandidate, error) {
	if len(types) == 0 {
		return nil, nil
	}
	q := s.DB.Table("model_key_ban AS b").
		Select(`b.id AS ban_id, b.model_id, b.key_id, b.last_error,
			b.fail_count, b.probe_fail_count, b.last_probe_at, b.next_probe_at,
			m.name AS model_name, m.type AS model_type`).
		Joins("JOIN model m ON m.id = b.model_id").
		Joins("JOIN api_key k ON k.id = b.key_id").
		Joins("JOIN model_key mk ON mk.model_id = b.model_id AND mk.key_id = b.key_id").
		Where("b.status = ? AND b.origin = ?", "perm_banned", BanOriginAuto).
		Where("k.provider_id = m.provider_id").
		Where("b.probe_lease_until <= ?", now).
		Where("COALESCE(NULLIF(m.type, ''), 'chat') IN ?", types)
	if !includeAuth {
		q = q.Where("b.last_error <> ? AND b.last_error <> ?", "401", "403")
	}
	out := []ProbeCandidate{}
	if err := q.Order("b.next_probe_at, b.id").Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// ClaimProbeLease 抢占某个组合的探测租约。多实例共享库时保证同一组合同一时间只被一个实例探测。
// 返回 true 表示抢到；租约到期后其他实例可重新抢占。
func (s *Store) ClaimProbeLease(banID, now, until int64) (bool, error) {
	res := s.DB.Model(&ModelKeyBan{}).
		Where("id = ? AND status = ? AND origin = ? AND probe_lease_until <= ?",
			banID, "perm_banned", BanOriginAuto, now).
		Update("probe_lease_until", until)
	return res.RowsAffected == 1, res.Error
}

// ReleaseProbeLease 主动释放租约（探测成功但 CAS 删除落空、或进程准备退出时）。
// 不限定 origin：即使探测期间行被改成手动禁用，清掉租约也无害。
func (s *Store) ReleaseProbeLease(banID int64) error {
	return s.DB.Model(&ModelKeyBan{}).Where("id = ?", banID).
		Update("probe_lease_until", 0).Error
}

// UpdateProbeFailure 记录一次探测失败并推进退避。
//
// 只写探测字段：status / banned_until / ban_reason / fail_count / last_error 都不动，
// 因此探测失败不会延长或加重真实流量产生的禁用。
func (s *Store) UpdateProbeFailure(banID, at int64, errMsg string, nextAt int64) error {
	return s.DB.Model(&ModelKeyBan{}).
		Where("id = ? AND status = ? AND origin = ?", banID, "perm_banned", BanOriginAuto).
		Updates(map[string]any{
			"last_probe_at":     at,
			"last_probe_ok":     false,
			"last_probe_error":  errMsg,
			"probe_fail_count":  gorm.Expr("probe_fail_count + 1"),
			"next_probe_at":     nextAt,
			"probe_lease_until": 0,
		}).Error
}

// migrateBanOrigin 把旧版手动禁用的行回填为 origin=manual。
//
// 旧版没有 origin 列，手动禁用与自动归因都写 perm_banned；手动路径的 reason 是固定文案，
// 据此回填。迁移必须幂等：只改仍是 auto 的行。
func (s *Store) migrateBanOrigin() error {
	return s.DB.Model(&ModelKeyBan{}).
		Where("ban_reason = ? AND origin <> ?", ManualBanReason, BanOriginManual).
		Update("origin", BanOriginManual).Error
}
