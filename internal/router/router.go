// Package router 实现请求的两级选择：路由目标模型加权随机，模型绑定密钥按权重分配
// （等权时轮询，不等权时加权随机）。
package router

import (
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/cloudomni/omnigate/internal/store"
)

// Attempt 是一次转发尝试的完整物理位置。
type Attempt struct {
	Model    store.Model
	Provider store.Provider
	Key      store.ApiKey
}

// Combo 模型×密钥组合。重试排除按组合而不是按 key_id：
// 同一把 key 绑到路由里多个模型时，失败一跳仍可换模型再试。
type Combo struct {
	ModelID int64
	KeyID   int64
}

func (a Attempt) Combo() Combo {
	return Combo{ModelID: a.Model.ID, KeyID: a.Key.ID}
}

// Snapshot 是请求开始时一次性读入的路由视图；请求期间不再变化（快照语义）。
type Snapshot struct {
	Route      store.Route
	Targets    []store.RouteTarget
	Models     map[int64]store.Model
	Providers  map[int64]store.Provider
	Keys       map[int64][]store.ApiKey // modelID → 绑定密钥
	KeyWeights map[int64]map[int64]int  // modelID → keyID → 绑定权重（缺失或非正按 1）
	Weights    map[int64]int
}

// Selector 加权选择器；轮询游标按模型全局共享，另维护会话亲和记忆（会话 → 上次成功模型）。
type Selector struct {
	db    *store.Store
	rr    sync.Map
	affMu sync.Mutex
	aff   map[string]affinityEntry
}

// affinityCap 亲和表容量上限。写满时先清过期条目，仍满则整体重置——
// 亲和是尽力而为的短期记忆，随时可由后续请求重建，不值得引入复杂淘汰结构。
const affinityCap = 1 << 16

type affinityEntry struct {
	modelID  int64
	expireAt int64
}

func NewSelector(db *store.Store) *Selector {
	return &Selector{db: db, aff: map[string]affinityEntry{}}
}

func (s *Selector) LoadSnapshot(routeName string) (*Snapshot, bool, error) {
	var route store.Route
	err := s.db.DB.Preload("Targets").Where("name = ?", routeName).First(&route).Error
	if err == nil {
		return s.snapshotFromRoute(route)
	}
	if err != gorm.ErrRecordNotFound {
		return nil, false, err
	}
	return s.loadSnapshotByProviderModel(routeName)
}

func (s *Selector) snapshotFromRoute(route store.Route) (*Snapshot, bool, error) {
	snap := &Snapshot{
		Route: route, Targets: route.Targets,
		Models: map[int64]store.Model{}, Providers: map[int64]store.Provider{},
		Keys: map[int64][]store.ApiKey{}, KeyWeights: map[int64]map[int64]int{}, Weights: map[int64]int{},
	}
	modelIDs := make([]int64, 0, len(route.Targets))
	for _, t := range route.Targets {
		modelIDs = append(modelIDs, t.ModelID)
		snap.Weights[t.ModelID] = t.Weight
	}
	if len(modelIDs) == 0 {
		return snap, true, nil
	}
	var models []store.Model
	if err := s.db.DB.Where("id IN ?", modelIDs).Find(&models).Error; err != nil {
		return nil, false, err
	}
	providerIDs := make([]int64, 0, len(models))
	for _, m := range models {
		if m.Type == "" {
			m.Type = "chat" // 迁移前的旧行没有 type 列值，按 chat 处理
		}
		snap.Models[m.ID] = m
		providerIDs = append(providerIDs, m.ProviderID)
	}
	var providers []store.Provider
	if len(providerIDs) > 0 {
		if err := s.db.DB.Where("id IN ?", providerIDs).Find(&providers).Error; err != nil {
			return nil, false, err
		}
	}
	for _, p := range providers {
		snap.Providers[p.ID] = p
	}
	if err := loadModelKeys(s.db.DB, snap, modelIDs); err != nil {
		return nil, false, err
	}
	return snap, true, nil
}

// SplitProviderModel 仅用第一个 / 分割：提供商名不含 /，模型名可以含 /（openrouter 风格）。
func SplitProviderModel(name string) (provider, model string, ok bool) {
	i := strings.IndexByte(name, '/')
	if i <= 0 || i == len(name)-1 {
		return "", "", false
	}
	return name[:i], name[i+1:], true
}

// loadSnapshotByProviderModel 在逻辑路由未命中时，按 provider/model 直达物理模型。
// 合成快照 Route.ID=0（VK 白名单按路由 ID 校验时，受限 key 会拒绝直达）；
// Endpoint 跟模型 protocol 对齐，供 /v1/messages|/v1/responses 做端点匹配。
func (s *Selector) loadSnapshotByProviderModel(name string) (*Snapshot, bool, error) {
	provName, modelName, ok := SplitProviderModel(name)
	if !ok {
		return nil, false, nil
	}
	var p store.Provider
	err := s.db.DB.Where("name = ?", provName).First(&p).Error
	if err == gorm.ErrRecordNotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var m store.Model
	err = s.db.DB.Where("provider_id = ? AND name = ?", p.ID, modelName).First(&m).Error
	if err == gorm.ErrRecordNotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if m.Type == "" {
		m.Type = "chat"
	}
	endpoint := m.Protocol
	if endpoint == "" {
		endpoint = "completions"
	}
	snap := &Snapshot{
		Route:      store.Route{Name: name, Endpoint: endpoint},
		Models:     map[int64]store.Model{m.ID: m},
		Providers:  map[int64]store.Provider{p.ID: p},
		Keys:       map[int64][]store.ApiKey{},
		KeyWeights: map[int64]map[int64]int{},
		Weights:    map[int64]int{m.ID: 1},
		Targets:    []store.RouteTarget{{ModelID: m.ID, Weight: 1}},
	}
	if err := loadModelKeys(s.db.DB, snap, []int64{m.ID}); err != nil {
		return nil, false, err
	}
	return snap, true, nil
}

// loadModelKeys 载入模型 × 密钥绑定；防御性过滤掉与模型不同提供商的 key。
func loadModelKeys(db *gorm.DB, snap *Snapshot, modelIDs []int64) error {
	var mks []store.ModelKey
	if err := db.Where("model_id IN ?", modelIDs).Order("key_id").Find(&mks).Error; err != nil {
		return err
	}
	keyIDs := make([]int64, 0, len(mks))
	for _, mk := range mks {
		keyIDs = append(keyIDs, mk.KeyID)
	}
	if len(keyIDs) == 0 {
		return nil
	}
	var keys []store.ApiKey
	if err := db.Where("id IN ?", keyIDs).Order("id").Find(&keys).Error; err != nil {
		return err
	}
	keyByID := map[int64]store.ApiKey{}
	for _, k := range keys {
		keyByID[k.ID] = k
	}
	if snap.KeyWeights == nil {
		snap.KeyWeights = map[int64]map[int64]int{}
	}
	for _, mk := range mks {
		m, ok := snap.Models[mk.ModelID]
		if !ok {
			continue
		}
		if k, ok := keyByID[mk.KeyID]; ok && k.ProviderID == m.ProviderID {
			snap.Keys[mk.ModelID] = append(snap.Keys[mk.ModelID], k)
			if snap.KeyWeights[mk.ModelID] == nil {
				snap.KeyWeights[mk.ModelID] = map[int64]int{}
			}
			snap.KeyWeights[mk.ModelID][k.ID] = normalizeWeight(mk.Weight)
		}
	}
	return nil
}

func normalizeWeight(w int) int {
	if w <= 0 {
		return 1
	}
	return w
}

func (s *Selector) availableKeys(modelID int64, keys []store.ApiKey, tried map[Combo]bool, now time.Time) []store.ApiKey {
	out := make([]store.ApiKey, 0, len(keys))
	// 批量加载本模型全部组合禁用，避免逐 key 查询。过期 temp_banned 保留记录（半开放行），
	// 由后续成功删除或失败累加 fail_count——不在此清理，否则半开探测失败会丢失阶梯计数。
	banByKey := map[int64]store.ModelKeyBan{}
	var bans []store.ModelKeyBan
	if err := s.db.DB.Where("model_id = ?", modelID).Find(&bans).Error; err == nil {
		for _, b := range bans {
			banByKey[b.KeyID] = b
		}
	}
	for _, k := range keys {
		if tried[Combo{ModelID: modelID, KeyID: k.ID}] {
			continue
		}
		if b, ok := banByKey[k.ID]; ok {
			if b.Status == "perm_banned" || (b.Status == "temp_banned" && b.BannedUntil > now.Unix()) {
				continue // 组合被禁用，跳过
			}
		}
		out = append(out, k)
	}
	return out
}

func (s *Selector) nextRR(modelID int64, n int) int {
	v, _ := s.rr.LoadOrStore(modelID, new(atomic.Uint64))
	return int(v.(*atomic.Uint64).Add(1) % uint64(n))
}

func weightedPick(weights []int) int {
	total := 0
	for _, w := range weights {
		total += w
	}
	if total <= 0 {
		return 0
	}
	r := rand.IntN(total)
	for i, w := range weights {
		if r < w {
			return i
		}
		r -= w
	}
	return len(weights) - 1
}

func keyWeight(snap *Snapshot, modelID, keyID int64) int {
	if snap == nil || snap.KeyWeights == nil {
		return 1
	}
	return normalizeWeight(snap.KeyWeights[modelID][keyID])
}

func (s *Selector) pickKey(snap *Snapshot, modelID int64, keys []store.ApiKey) store.ApiKey {
	if len(keys) == 1 {
		return keys[0]
	}
	weights := make([]int, len(keys))
	uniform := true
	first := keyWeight(snap, modelID, keys[0].ID)
	for i, k := range keys {
		w := keyWeight(snap, modelID, k.ID)
		weights[i] = w
		if w != first {
			uniform = false
		}
	}
	if uniform {
		return keys[s.nextRR(modelID, len(keys))]
	}
	return keys[weightedPick(weights)]
}

func modelTypeOf(m store.Model) string {
	if m.Type == "" {
		return "chat"
	}
	return m.Type
}

func (s *Selector) modelEligible(snap *Snapshot, m store.Model, wantType string) bool {
	if modelTypeOf(m) != wantType {
		return false
	}
	// 协议过滤：原生直通端点（messages/responses）只挑同协议模型；
	// completions 端点走适配器转换，任意协议模型都可承接。
	if e := snap.Route.Endpoint; e == "messages" || e == "responses" {
		if m.Protocol != e {
			return false
		}
	}
	_, hasProvider := snap.Providers[m.ProviderID]
	return hasProvider
}

func (s *Selector) eligibleModels(snap *Snapshot, tried map[Combo]bool, now time.Time, wantType string, skip map[int64]bool) []store.Model {
	var out []store.Model
	for _, t := range snap.Targets {
		if skip[t.ModelID] {
			continue
		}
		m, ok := snap.Models[t.ModelID]
		if !ok || !s.modelEligible(snap, m, wantType) {
			continue
		}
		if len(s.availableKeys(m.ID, snap.Keys[m.ID], tried, now)) == 0 {
			continue
		}
		out = append(out, m)
	}
	return out
}

func (s *Selector) pickModel(snap *Snapshot, tried map[Combo]bool, now time.Time, preferModel int64, wantType string, skip map[int64]bool) (store.Model, bool) {
	cands := s.eligibleModels(snap, tried, now, wantType, skip)
	if len(cands) == 0 {
		return store.Model{}, false
	}
	if preferModel != 0 {
		for _, m := range cands {
			if m.ID == preferModel {
				return m, true
			}
		}
	}
	weights := make([]int, len(cands))
	for i, m := range cands {
		w := snap.Weights[m.ID]
		if w <= 0 {
			w = 1
		}
		weights[i] = w
	}
	return cands[weightedPick(weights)], true
}

// Pick 在排除 tried 中模型×密钥组合的候选集内做两级选择（模型加权 → 模型内密钥），并只挑
// chat 类型后端（embeddings/rerank/image 模型绝不承接 chat 请求；空 type 视为 chat 兼容旧数据）。
// 原生直通端点（路由 endpoint 为 messages/responses）在此叠加协议过滤：直通无转换，只挑同协议模型。
// preferModel 为会话亲和的首选模型（0 表示无）：可用时直接锁定，不可用时无感落入加权路径。
func (s *Selector) Pick(snap *Snapshot, tried map[Combo]bool, now time.Time, preferModel int64) (Attempt, bool) {
	return s.pick(snap, tried, now, preferModel, "chat", nil)
}

// PickTyped 在两级选择上叠加模型类型过滤（embedding/rerank/image 端点只挑同类型后端）。
func (s *Selector) PickTyped(snap *Snapshot, tried map[Combo]bool, now time.Time, wantType string) (Attempt, bool) {
	return s.pick(snap, tried, now, 0, wantType, nil)
}

// PickModel 选出一个尚未耗尽的路由模型（按路由权重；preferModel 可用时锁定）。
// skip 中的模型不再参与本请求后续 hop。
func (s *Selector) PickModel(snap *Snapshot, tried map[Combo]bool, now time.Time, preferModel int64, skip map[int64]bool) (store.Model, bool) {
	return s.pickModel(snap, tried, now, preferModel, "chat", skip)
}

// PickModelTyped 与 PickModel 相同，叠加模型类型过滤。
func (s *Selector) PickModelTyped(snap *Snapshot, tried map[Combo]bool, now time.Time, wantType string, skip map[int64]bool) (store.Model, bool) {
	return s.pickModel(snap, tried, now, 0, wantType, skip)
}

// PickKey 在指定模型内选一把尚未尝试且未被禁用的密钥：等权轮询，不等权加权随机。
func (s *Selector) PickKey(snap *Snapshot, model store.Model, tried map[Combo]bool, now time.Time) (Attempt, bool) {
	p, ok := snap.Providers[model.ProviderID]
	if !ok {
		return Attempt{}, false
	}
	ks := s.availableKeys(model.ID, snap.Keys[model.ID], tried, now)
	if len(ks) == 0 {
		return Attempt{}, false
	}
	return Attempt{Model: model, Provider: p, Key: s.pickKey(snap, model.ID, ks)}, true
}

func (s *Selector) pick(snap *Snapshot, tried map[Combo]bool, now time.Time, preferModel int64, wantType string, skip map[int64]bool) (Attempt, bool) {
	m, ok := s.pickModel(snap, tried, now, preferModel, wantType, skip)
	if !ok {
		return Attempt{}, false
	}
	return s.PickKey(snap, m, tried, now)
}

// PickFallback 根据指定的 modelID 选择可用的 key，用于兜底模型。
// 密钥选择语义与 Pick 第二级一致：等权轮询，不等权加权随机。
func (s *Selector) PickFallback(modelID int64, now time.Time) (Attempt, bool) {
	if modelID == 0 {
		return Attempt{}, false
	}
	snap, found, err := s.LoadSnapshotByModel(modelID)
	if err != nil || !found {
		return Attempt{}, false
	}
	return s.PickForModel(snap, now)
}

// Affinity 返回会话上次成功落地的模型；过期条目惰性删除。
func (s *Selector) Affinity(key string, now time.Time) (int64, bool) {
	s.affMu.Lock()
	defer s.affMu.Unlock()
	e, ok := s.aff[key]
	if !ok {
		return 0, false
	}
	if e.expireAt <= now.Unix() {
		delete(s.aff, key)
		return 0, false
	}
	return e.modelID, true
}

// SetAffinity 记录会话 → 模型映射，刷新 TTL。
func (s *Selector) SetAffinity(key string, modelID int64, ttl time.Duration, now time.Time) {
	if ttl <= 0 {
		return
	}
	s.affMu.Lock()
	defer s.affMu.Unlock()
	if len(s.aff) >= affinityCap {
		if !s.sweepExpiredLocked(now) {
			s.evictHalf()
		}
	}
	s.aff[key] = affinityEntry{modelID: modelID, expireAt: now.Add(ttl).Unix()}
}

func (s *Selector) evictHalf() {
	// 亲和是尽力而为：满容时随机删一半，避免持锁做 O(n log n) 全量排序。
	n := len(s.aff)
	if n == 0 {
		return
	}
	evictCount := n / 2
	keys := make([]string, 0, evictCount)
	i := 0
	for k := range s.aff {
		if len(keys) < evictCount {
			keys = append(keys, k)
		} else {
			j := rand.IntN(i + 1)
			if j < evictCount {
				keys[j] = k
			}
		}
		i++
		if i == n {
			break
		}
	}
	for _, k := range keys {
		delete(s.aff, k)
	}
}

func (s *Selector) sweepExpiredLocked(now time.Time) bool {
	swept := false
	for k, e := range s.aff {
		if e.expireAt <= now.Unix() {
			delete(s.aff, k)
			swept = true
		}
	}
	return swept
}

// LoadSnapshotByModel 为探测场景构建单模型视图（模型+提供商+绑定密钥）。
func (s *Selector) LoadSnapshotByModel(modelID int64) (*Snapshot, bool, error) {
	var m store.Model
	err := s.db.DB.First(&m, modelID).Error
	if err == gorm.ErrRecordNotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if m.Type == "" {
		m.Type = "chat" // 迁移前的旧行没有 type 列值，按 chat 处理
	}
	var provider store.Provider
	if err := s.db.DB.First(&provider, m.ProviderID).Error; err != nil {
		return nil, false, err
	}
	snap := &Snapshot{
		Models:     map[int64]store.Model{m.ID: m},
		Providers:  map[int64]store.Provider{provider.ID: provider},
		Keys:       map[int64][]store.ApiKey{},
		KeyWeights: map[int64]map[int64]int{},
		Weights:    map[int64]int{m.ID: 1},
		Targets:    []store.RouteTarget{{ModelID: m.ID, Weight: 1}},
	}
	if err := loadModelKeys(s.db.DB, snap, []int64{m.ID}); err != nil {
		return nil, false, err
	}
	return snap, true, nil
}

// PickForModel 在单模型快照内选 key（探测/兜底用；语义与 Pick 第二级一致）。
func (s *Selector) PickForModel(snap *Snapshot, now time.Time) (Attempt, bool) {
	if snap == nil || len(snap.Targets) == 0 {
		return Attempt{}, false
	}
	m, ok := snap.Models[snap.Targets[0].ModelID]
	if !ok {
		return Attempt{}, false
	}
	return s.PickKey(snap, m, nil, now)
}

// BackendStatus 用于 all_backends_unavailable 错误详情。
type BackendStatus struct {
	Model      string `json:"model"`
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
	RetryAfter int64  `json:"retry_after_s,omitempty"`
}

func (s *Selector) BackendStatuses(snap *Snapshot, now time.Time) []BackendStatus {
	out := make([]BackendStatus, 0, len(snap.Targets))
	for _, t := range snap.Targets {
		m, ok := snap.Models[t.ModelID]
		if !ok {
			continue
		}
		bs := BackendStatus{Model: m.Name, Status: "active"}
		keys := snap.Keys[m.ID]
		if len(keys) == 0 {
			bs.Status = "no_available_key"
			bs.Reason = "未绑定密钥"
		} else if len(s.availableKeys(m.ID, keys, nil, now)) > 0 {
			// active，保持默认
		} else {
			banned, cooling := 0, 0
			var bans []store.ModelKeyBan
			if err := s.db.DB.Where("model_id = ?", m.ID).Find(&bans).Error; err == nil {
				for _, b := range bans {
					switch {
					case b.Status == "perm_banned":
						banned++
					case b.Status == "temp_banned" && b.BannedUntil > now.Unix():
						cooling++
					}
				}
			}
			switch {
			case banned == len(keys):
				bs.Status = "disabled"
				bs.Reason = "全部密钥已禁用"
			case cooling == len(keys):
				bs.Status = "cooldown"
				bs.Reason = "全部密钥冷却中"
			default:
				bs.Status = "no_available_key"
				bs.Reason = "所有绑定密钥不可用（禁用/冷却中）"
			}
		}
		out = append(out, bs)
	}
	return out
}
