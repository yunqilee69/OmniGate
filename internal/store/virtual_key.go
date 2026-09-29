package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var (
	ErrVKNotFound       = errors.New("virtual key not found")
	ErrVKDisabled       = errors.New("virtual key disabled")
	ErrVKBudgetExceeded = errors.New("budget exceeded")
	// ErrVKBudgetDay / ErrVKBudgetMonth 区分是哪个窗口拒绝的，供响应头与错误文案使用。
	// 两者都可被 errors.Is 成 ErrVKBudgetExceeded，调用方按「超额」统一处理即可。
	ErrVKBudgetDay    = fmt.Errorf("%w: daily", ErrVKBudgetExceeded)
	ErrVKBudgetMonth  = fmt.Errorf("%w: monthly", ErrVKBudgetExceeded)
	ErrVKAccessDenied = errors.New("route not allowed")
)

// GenerateVKToken 生成 vk- 前缀的随机 token（16 字节 hex，128 bit 熵，总长 35 字符）。
func GenerateVKToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return "vk-" + hex.EncodeToString(b)
}

// CreateVirtualKey 创建虚拟 key。
func (s *Store) CreateVirtualKey(vk *VirtualKey) error {
	if vk.KeyValue == "" {
		vk.KeyValue = GenerateVKToken()
	}
	return s.DB.Create(vk).Error
}

// GetVirtualKeyByValue 根据 key_value 查询虚拟 key。
func (s *Store) GetVirtualKeyByValue(keyValue string) (*VirtualKey, error) {
	var vk VirtualKey
	if err := s.DB.Where("key_value = ?", keyValue).First(&vk).Error; err != nil {
		return nil, err
	}
	return &vk, nil
}

// GetVirtualKey 根据 ID 查询虚拟 key。
func (s *Store) GetVirtualKey(id int64) (*VirtualKey, error) {
	var vk VirtualKey
	if err := s.DB.First(&vk, id).Error; err != nil {
		return nil, err
	}
	return &vk, nil
}

// ListVirtualKeys 列出所有虚拟 key。
func (s *Store) ListVirtualKeys() ([]VirtualKey, error) {
	var vks []VirtualKey
	if err := s.DB.Order("created_at DESC").Find(&vks).Error; err != nil {
		return nil, err
	}
	return vks, nil
}

// UpdateVirtualKey 更新虚拟 key 的配置字段。
// 用量列（daily_used_usd / monthly_used_usd / 窗口键 / total_requests / last_used_at）
// 由 SettleRequest 原子累加，全行 Save 会用过期快照盖掉并发结算。Updates(struct) 会跳过
// 零值（status=active、限额=0 都写不进去），所以只写调用方已改的非空列。
//
// 日限额、月限额或预警阈值变化时顺带把告警档位归零（重新武装）：这三个值是档位判定的
// 输入，改了它们意味着「按新标准重新看」，旧的已通知档位不该继续压制后续通知——否则提额后
// 再次爬过阈值时会静默不提醒。只改名称/状态/授权/限流则不重置，避免无谓重发。
func (s *Store) UpdateVirtualKey(vk *VirtualKey) error {
	updates := map[string]any{
		"name":               vk.Name,
		"status":             vk.Status,
		"rph_limit":          vk.RPHLimit,
		"concurrency_limit":  vk.ConcurrencyLimit,
		"daily_budget_usd":   vk.DailyBudgetUSD,
		"monthly_budget_usd": vk.MonthlyBudgetUSD,
		"allowed_routes":     vk.AllowedRoutes,
		"warn_threshold_pct": vk.WarnThresholdPct,
	}
	var old VirtualKey
	if err := s.DB.Select("daily_budget_usd", "monthly_budget_usd", "warn_threshold_pct").First(&old, vk.ID).Error; err != nil ||
		old.DailyBudgetUSD != vk.DailyBudgetUSD || old.MonthlyBudgetUSD != vk.MonthlyBudgetUSD ||
		old.WarnThresholdPct != vk.WarnThresholdPct {
		// 读旧行失败说明状态未知，保守重置（宁可多发一次，不可漏发）。
		updates["notified_level"] = 0
		updates["notified_at"] = 0
	}
	return s.DB.Model(&VirtualKey{}).Where("id = ?", vk.ID).Updates(updates).Error
}

// ResetVirtualKeyBudget 把当日与当月已用金额置 0，并重新武装告警档位。
// 窗口键保留：重置的是用量，不是把密钥当成「从未入账」。
// 单独写这几列，避免全行 Save 覆盖并发结算。
func (s *Store) ResetVirtualKeyBudget(id int64) error {
	return s.DB.Model(&VirtualKey{}).Where("id = ?", id).Updates(map[string]any{
		"daily_used_usd":   0,
		"monthly_used_usd": 0,
		"notified_level":   0,
		"notified_at":      0,
	}).Error
}

// ListVirtualKeysWithBudget 返回配置了日限额或月限额的虚拟密钥，供配额告警扫描使用。
// 两个窗口都不限额的密钥不参与告警，扫描时直接过滤可省去逐行判断。
func (s *Store) ListVirtualKeysWithBudget() ([]VirtualKey, error) {
	var vks []VirtualKey
	if err := s.DB.Where("daily_budget_usd > 0 OR monthly_budget_usd > 0").Order("id ASC").Find(&vks).Error; err != nil {
		return nil, err
	}
	return vks, nil
}

// SetVKNotifiedLevel 记录密钥已通知到的档位与时间。仅在投递成功后调用，
// 因此投递全失败时档位不推进，下个扫描周期会自然重试。
func (s *Store) SetVKNotifiedLevel(id int64, level int, at int64) error {
	return s.DB.Model(&VirtualKey{}).Where("id = ?", id).Updates(map[string]any{
		"notified_level": level,
		"notified_at":    at,
	}).Error
}

// SetVKNotifiedLevelIf 记录去重档位，但只在库里的值仍等于扫描开始时读到的那份
// （expectLevel/expectAt）时才写。
//
// 存在的理由是一次真实的丢更新：扫描读到 notified_level=2 → 管理员在此期间提额，
// 重新武装把它归零 → 扫描回写 2，该密钥再次越线时被这枚陈旧的 2 永久压住、永不通知。
// 用「读到什么就只覆盖什么」做 CAS，就不需要给表加版本列：三条重新武装路径
// （UpdateVirtualKey / ResetVirtualKeyBudget / RearmInheritedQuotaAlerts）都会把
// 这一对值改掉，任何一种都足以让这里的写入落空。返回 false 表示已被并发改写（本次
// 通知仍已落库，只是不推进去重态，下轮按需重发）。
func (s *Store) SetVKNotifiedLevelIf(id int64, expectLevel int, expectAt int64, level int, at int64) (bool, error) {
	res := s.DB.Model(&VirtualKey{}).
		Where("id = ? AND notified_level = ? AND notified_at = ?", id, expectLevel, expectAt).
		Updates(map[string]any{"notified_level": level, "notified_at": at})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// RearmInheritedQuotaAlerts 把「继承全局阈值」的密钥的告警去重态归零（重新武装）。
//
// 全局 quota.warn_pct 与密钥自身的 warn_threshold_pct 都是档位判定的输入，但重新武装
// 原本只发生在 UpdateVirtualKey（单密钥配额/阈值变化）与重置预算两处。全局阈值上调会让
// 派生档位下降，且这个下降刻意不写库——不在此处归零，已通知档位就会继续压制后续通知，
// 该密钥再次爬过阈值时永久静默。只上调需要处理：下调时派生档位上升，会自然触发通知。
//
// 带自身阈值的密钥不受全局影响，跳过以免白白重发一次。
func (s *Store) RearmInheritedQuotaAlerts() error {
	return s.DB.Model(&VirtualKey{}).
		Where("warn_threshold_pct <= 0 AND notified_level > 0").
		Updates(map[string]any{"notified_level": 0, "notified_at": 0}).Error
}

// DeleteVirtualKey 删除虚拟 key。
func (s *Store) DeleteVirtualKey(id int64) error {
	return s.DB.Delete(&VirtualKey{}, id).Error
}

// CheckVKAuth 检查虚拟 key 是否有效、是否禁用。
func (s *Store) CheckVKAuth(keyValue string) (*VirtualKey, error) {
	vk, err := s.GetVirtualKeyByValue(keyValue)
	if err != nil {
		return nil, ErrVKNotFound
	}
	if vk.Status != "active" {
		return nil, ErrVKDisabled
	}
	return vk, nil
}

// CheckVKRouteAccess 检查虚拟 key 是否允许访问指定路由。
func (s *Store) CheckVKRouteAccess(vk *VirtualKey, routeID int64) error {
	if vk.AllowedRoutes == "" {
		return nil // 空=全部允许
	}
	var allowed []int64
	if err := json.Unmarshal([]byte(vk.AllowedRoutes), &allowed); err != nil {
		return fmt.Errorf("invalid allowed_routes: %w", err)
	}
	if len(allowed) == 0 {
		return nil // 空数组=全部允许
	}
	for _, id := range allowed {
		if id == routeID {
			return nil
		}
	}
	return ErrVKAccessDenied
}

// CheckVKBudget 检查虚拟 key 的日限额与月限额是否已用满（预检查，不扣费）。
// 必须读库：请求入口注入的 vk 快照不含并发扣费后的已用金额。
// 过期窗口的已用金额在这里清掉再比较——否则昨天用满的额度会让今天的第一个请求 402。
// 清零与判定读的是同一行：先条件更新把过期窗口归零，再读回最新值写到 vk 上供响应头使用。
func (s *Store) CheckVKBudget(vk *VirtualKey) error {
	if vk == nil {
		return ErrVKNotFound
	}
	now := time.Now()
	day, month := DayKey(now.Unix()), MonthKey(now)
	if err := s.rolloverVKWindows(vk.ID, day, month); err != nil {
		return err
	}
	fresh, err := s.GetVirtualKey(vk.ID)
	if err != nil {
		return err
	}
	vk.DailyUsedUSD = fresh.DailyUsedUSD
	vk.DailyBudgetUSD = fresh.DailyBudgetUSD
	vk.DailyWindow = fresh.DailyWindow
	vk.MonthlyUsedUSD = fresh.MonthlyUsedUSD
	vk.MonthlyBudgetUSD = fresh.MonthlyBudgetUSD
	vk.MonthlyWindow = fresh.MonthlyWindow
	if fresh.DailyBudgetUSD > 0 && fresh.DailyUsedUSD >= fresh.DailyBudgetUSD {
		return ErrVKBudgetDay
	}
	if fresh.MonthlyBudgetUSD > 0 && fresh.MonthlyUsedUSD >= fresh.MonthlyBudgetUSD {
		return ErrVKBudgetMonth
	}
	return nil
}

// VKSpendPoint 一把密钥在一个自然日或自然月里的成功费用。
// Period 为 yyyymmdd（日）或 yyyymm（月），与 DayKey / MonthKey 同口径。
type VKSpendPoint struct {
	Period int64   `json:"period"`
	Cost   float64 `json:"cost"`
}

// VKSpend 按本地自然日或自然月汇总一把密钥的费用。
//
// 口径与结算入账一致：只计成功且 token 不是估算值的请求。日聚合表没有 vk_id，
// 这里必须走原始 request_log，否则会把别的密钥的消耗算进来。
// 窗口按进程本地时区取，与统计页的日历日对齐。
func (s *Store) VKSpend(vkID int64, monthly bool, from, to int64) ([]VKSpendPoint, error) {
	d := dialectOf(s.DB)
	bucket := d.LocalDayExpr("created_at")
	if monthly {
		bucket = d.LocalMonthExpr("created_at")
	}
	var points []VKSpendPoint
	err := s.DB.Raw(
		"SELECT "+bucket+" AS period, COALESCE(SUM(cost), 0) AS cost FROM request_log "+
			"WHERE vk_id = ? AND status = 'success' AND tokens_estimated = ? "+
			"AND created_at >= ? AND created_at <= ? GROUP BY period ORDER BY period",
		append(append([]any{}, d.LocalCalendarArgs()...), vkID, false, from, to)...,
	).Scan(&points).Error
	return points, err
}

// rolloverVKWindows 把窗口键不是当前日/月的已用金额归零。
// 窗口键为 0 表示从未入账，用量本就是 0，不需要写。
func (s *Store) rolloverVKWindows(id, day, month int64) error {
	if err := s.DB.Model(&VirtualKey{}).
		Where("id = ? AND daily_window <> 0 AND daily_window <> ?", id, day).
		Updates(map[string]any{"daily_used_usd": 0, "daily_window": day}).Error; err != nil {
		return err
	}
	return s.DB.Model(&VirtualKey{}).
		Where("id = ? AND monthly_window <> 0 AND monthly_window <> ?", id, month).
		Updates(map[string]any{"monthly_used_usd": 0, "monthly_window": month}).Error
}
