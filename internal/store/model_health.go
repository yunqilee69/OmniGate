package store

import "time"

// ModelKeyStats 模型绑定密钥的分布统计。
type ModelKeyStats struct {
	Total    int `json:"total"`
	Active   int `json:"active"`
	Cooldown int `json:"cooldown"`
	Disabled int `json:"disabled"`
}

// ModelHealth 由「绑定密钥 + 组合禁用行」聚合出模型真实可达性。
//
// 密钥级与模型级状态机已退役：禁用粒度仅为组合（bans: keyID → ban），所以模型的
// disabled 是个派生结论（全部绑定密钥都被永久禁用），没有单一写入点。判定逻辑集中
// 在这里，/api/health 与通知扫描共用，避免两处漂移。
//
// 返回模型状态、原因、密钥分布统计，以及聚合的连续失败数/最早冷却到期/最近错误。
func ModelHealth(now int64, boundKeys []ApiKey, bans map[int64]ModelKeyBan) (status, reason string, stats ModelKeyStats, failCount int, cooldownUntil int64, lastError string) {
	stats.Total = len(boundKeys)

	avail, cooling, banned := 0, 0, 0
	for _, k := range boundKeys {
		ban, ok := bans[k.ID]
		if !ok {
			avail++
			stats.Active++
			continue
		}
		if ban.FailCount > failCount {
			failCount = ban.FailCount
			lastError = ban.LastError
		}
		switch {
		case ban.Status == "perm_banned":
			banned++
			stats.Disabled++
		case ban.Status == "temp_banned" && ban.BannedUntil > now:
			cooling++
			stats.Cooldown++
			if cooldownUntil == 0 || ban.BannedUntil < cooldownUntil {
				cooldownUntil = ban.BannedUntil
			}
		default: // temp_banned 已到期 → 半开可用
			avail++
			stats.Active++
		}
	}

	switch {
	case len(boundKeys) == 0:
		status, reason = "no_key", "未绑定密钥"
	case avail > 0:
		status = "active"
	case banned == len(boundKeys):
		status, reason = "disabled", "全部密钥已禁用（组合禁用）"
	case cooling == len(boundKeys):
		status, reason = "cooldown", "全部密钥冷却中"
	default:
		status, reason = "no_key", "无活跃密钥"
	}
	return status, reason, stats, failCount, cooldownUntil, lastError
}

// ModelHealthSnapshot 一次性汇总所有模型的绑定关系与禁用行，供 /api/health 与通知扫描
// 共用，避免两处各写一套 5 条查询与「模型→密钥」「模型→禁用」两张映射的构造。
type ModelHealthSnapshot struct {
	Now         int64
	Models      []Model
	Keys        []ApiKey
	Providers   []Provider
	KeysByModel map[int64][]ApiKey
	BansByModel map[int64]map[int64]ModelKeyBan
}

// LoadModelHealth 加载全量模型健康判定所需的输入，用当前时间判定冷却是否到期。
func (s *Store) LoadModelHealth() (*ModelHealthSnapshot, error) {
	return s.LoadModelHealthAt(time.Now().Unix())
}

// LoadModelHealthAt 是 LoadModelHealth 的可注入时钟版本：冷却阶梯有 30s/1m/3m 三档，
// 判定结果完全依赖「现在几点」，调用方（通知扫描）必须能传自己的时钟，否则测试里
// 注入的时间与这里读到的真实时间对不上，cooldown 用例实际考的会是「冷却已到期」。
func (s *Store) LoadModelHealthAt(now int64) (*ModelHealthSnapshot, error) {
	snap := &ModelHealthSnapshot{
		Now:         now,
		KeysByModel: map[int64][]ApiKey{},
		BansByModel: map[int64]map[int64]ModelKeyBan{},
	}
	if err := s.DB.Order("id").Find(&snap.Models).Error; err != nil {
		return nil, err
	}
	if err := s.DB.Order("id").Find(&snap.Keys).Error; err != nil {
		return nil, err
	}
	if err := s.DB.Order("id").Find(&snap.Providers).Error; err != nil {
		return nil, err
	}

	var bans []ModelKeyBan
	if err := s.DB.Find(&bans).Error; err != nil {
		return nil, err
	}
	for _, b := range bans {
		m := snap.BansByModel[b.ModelID]
		if m == nil {
			m = map[int64]ModelKeyBan{}
			snap.BansByModel[b.ModelID] = m
		}
		m[b.KeyID] = b
	}

	var mks []ModelKey
	if err := s.DB.Find(&mks).Error; err != nil {
		return nil, err
	}
	keyByID := make(map[int64]ApiKey, len(snap.Keys))
	for _, k := range snap.Keys {
		keyByID[k.ID] = k
	}
	modelByID := make(map[int64]Model, len(snap.Models))
	for _, m := range snap.Models {
		modelByID[m.ID] = m
	}
	for _, mk := range mks {
		k, ok := keyByID[mk.KeyID]
		if !ok {
			continue
		}
		// 与路由选择同口径：跨提供商的密钥绑定不算数（router.Selector 也只收
		// key.ProviderID == model.ProviderID 的绑定），否则会得出「模型可用」而实际
		// 一个密钥都选不出来——两条路径的结论必须一致。
		if m, ok := modelByID[mk.ModelID]; !ok || k.ProviderID != m.ProviderID {
			continue
		}
		snap.KeysByModel[mk.ModelID] = append(snap.KeysByModel[mk.ModelID], k)
	}
	return snap, nil
}

// StatusOf 计算单个模型的派生健康态。
func (snap *ModelHealthSnapshot) StatusOf(modelID int64) (status, reason string, stats ModelKeyStats, failCount int, cooldownUntil int64, lastError string) {
	return ModelHealth(snap.Now, snap.KeysByModel[modelID], snap.BansByModel[modelID])
}

// ProviderName 返回提供商名（不存在时为空串）。
func (snap *ModelHealthSnapshot) ProviderName(id int64) string {
	for _, p := range snap.Providers {
		if p.ID == id {
			return p.Name
		}
	}
	return ""
}
