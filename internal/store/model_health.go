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

// LoadModelHealth 加载全量模型健康判定所需的输入。
func (s *Store) LoadModelHealth() (*ModelHealthSnapshot, error) {
	snap := &ModelHealthSnapshot{
		Now:         time.Now().Unix(),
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
	for _, mk := range mks {
		if k, ok := keyByID[mk.KeyID]; ok {
			snap.KeysByModel[mk.ModelID] = append(snap.KeysByModel[mk.ModelID], k)
		}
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
