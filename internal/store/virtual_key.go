package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"gorm.io/gorm"
)

var (
	ErrVKNotFound       = errors.New("virtual key not found")
	ErrVKDisabled       = errors.New("virtual key disabled")
	ErrVKBudgetExceeded = errors.New("budget exceeded")
	ErrVKAccessDenied   = errors.New("route not allowed")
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
// 用量列（used_usd / total_requests / last_used_at）由 SettleRequest 原子累加，
// 全行 Save 会用过期快照盖掉并发结算。Updates(struct) 会跳过零值（status=active、
// rpm_limit=0、total_budget=0 都写不进去），所以只写调用方已改的非空列。
//
// 配额上限或预警阈值变化时顺带把告警档位归零（重新武装）：这两个值是档位判定的输入，
// 改了它们意味着「按新标准重新看」，旧的已通知档位不该继续压制后续通知——否则提额后
// 再次爬过阈值时会静默不提醒。只改名称/状态/授权则不重置，避免无谓重发。
func (s *Store) UpdateVirtualKey(vk *VirtualKey) error {
	updates := map[string]any{
		"name":               vk.Name,
		"status":             vk.Status,
		"rpm_limit":          vk.RPMLimit,
		"total_budget_usd":   vk.TotalBudgetUSD,
		"allowed_routes":     vk.AllowedRoutes,
		"warn_threshold_pct": vk.WarnThresholdPct,
	}
	var old VirtualKey
	if err := s.DB.Select("total_budget_usd", "warn_threshold_pct").First(&old, vk.ID).Error; err != nil ||
		old.TotalBudgetUSD != vk.TotalBudgetUSD || old.WarnThresholdPct != vk.WarnThresholdPct {
		// 读旧行失败说明状态未知，保守重置（宁可多发一次，不可漏发）。
		updates["notified_level"] = 0
		updates["notified_at"] = 0
	}
	return s.DB.Model(&VirtualKey{}).Where("id = ?", vk.ID).Updates(updates).Error
}

// ResetVirtualKeyBudget 把 used_usd 置 0，并重新武装告警档位。
// 单独写这几列，避免全行 Save 覆盖并发结算。
func (s *Store) ResetVirtualKeyBudget(id int64) error {
	return s.DB.Model(&VirtualKey{}).Where("id = ?", id).Updates(map[string]any{
		"used_usd":       0,
		"notified_level": 0,
		"notified_at":    0,
	}).Error
}

// ListVirtualKeysWithBudget 返回配置了总额度（>0）的虚拟密钥，供配额告警扫描使用。
// 无限额的密钥不参与告警，扫描时直接过滤可省去逐行判断。
func (s *Store) ListVirtualKeysWithBudget() ([]VirtualKey, error) {
	var vks []VirtualKey
	if err := s.DB.Where("total_budget_usd > 0").Order("id ASC").Find(&vks).Error; err != nil {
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

// CheckVKBudget 检查虚拟 key 配额是否足够（预检查，不扣费）。
// 必须读库：请求入口注入的 vk 快照不含并发扣费后的 used_usd。
// 读到的最新 used_usd / total_budget 写回 vk，供调用方写响应头。
func (s *Store) CheckVKBudget(vk *VirtualKey) error {
	if vk == nil {
		return ErrVKNotFound
	}
	fresh, err := s.GetVirtualKey(vk.ID)
	if err != nil {
		return err
	}
	vk.UsedUSD = fresh.UsedUSD
	vk.TotalBudgetUSD = fresh.TotalBudgetUSD
	if fresh.TotalBudgetUSD == 0 {
		return nil // 0=不限制
	}
	if fresh.UsedUSD >= fresh.TotalBudgetUSD {
		return ErrVKBudgetExceeded
	}
	return nil
}

// normalizeVKAllowedRoutes 历史版本经 API 层把 allowed_routes 写成路由名数组，
// 而校验层按 ID 数组解析，配置了限制的 VK 必然在请求时报 invalid allowed_routes。
// 本迁移把名称统一改写为 ID 数组（数字字符串按 ID 保留，未知名剔除），
// 非数组内容保持原样交由请求时校验报错。幂等：能解析为 []int64 的行直接跳过。
func normalizeVKAllowedRoutes(db *gorm.DB) error {
	var vks []VirtualKey
	if err := db.Find(&vks).Error; err != nil {
		return err
	}
	if len(vks) == 0 {
		return nil
	}
	var routes []Route
	if err := db.Find(&routes).Error; err != nil {
		return err
	}
	byName := make(map[string]int64, len(routes))
	for _, rt := range routes {
		byName[rt.Name] = rt.ID
	}
	for i := range vks {
		vk := &vks[i]
		if vk.AllowedRoutes == "" || vk.AllowedRoutes == "[]" {
			continue
		}
		var ids []int64
		if json.Unmarshal([]byte(vk.AllowedRoutes), &ids) == nil {
			continue
		}
		var names []string
		if json.Unmarshal([]byte(vk.AllowedRoutes), &names) != nil {
			continue
		}
		out := make([]int64, 0, len(names))
		for _, n := range names {
			if id, ok := byName[n]; ok {
				out = append(out, id)
				continue
			}
			// 旧数据可能以数字字符串形式存 ID
			if id, err := strconv.ParseInt(n, 10, 64); err == nil {
				out = append(out, id)
			}
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if err := db.Model(&VirtualKey{}).Where("id = ?", vk.ID).Update("allowed_routes", string(b)).Error; err != nil {
			return err
		}
	}
	return nil
}
