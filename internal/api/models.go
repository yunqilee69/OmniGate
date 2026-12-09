package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/cloudomni/omnigate/internal/breaker"
	"github.com/cloudomni/omnigate/internal/store"
)

type modelKeyBinding struct {
	KeyID  int64 `json:"key_id"`
	Weight int   `json:"weight"`
}

type modelResp struct {
	store.Model
	KeyBindings []modelKeyBinding `json:"key_bindings"`
	BannedKeys  map[int64]string  `json:"banned_keys"` // 组合禁用 key_id → 原因（手动或失败归因）
}

var validProtocols = map[string]bool{"completions": true, "responses": true, "messages": true, "gemini": true}
var validModelTypes = map[string]bool{"chat": true, "embedding": true, "rerank": true, "image": true, "tts": true, "stt": true, "video": true}
var validBillingModes = map[string]bool{"token": true, "per_call": true}

type modelCreateReq struct {
	ProviderID   int64             `json:"provider_id"`
	Name         string            `json:"name"`
	Type         string            `json:"type"`
	Protocol     string            `json:"protocol"`
	InputPrice   float64           `json:"input_price"`
	CachedPrice  float64           `json:"cached_price"`
	OutputPrice  float64           `json:"output_price"`
	PerCallPrice float64           `json:"per_call_price"`
	BillingMode  string            `json:"billing_mode"`
	KeyBindings  []modelKeyBinding `json:"key_bindings"`
	ApiPath      string            `json:"api_path"`
	BodyOverride string            `json:"body_override"`
}

func (s *Server) listModels(w http.ResponseWriter, _ *http.Request) {
	var models []store.Model
	if err := s.store.DB.Order("id").Find(&models).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	var mks []store.ModelKey
	if err := s.store.DB.Order("model_id, key_id").Find(&mks).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	byModel := map[int64][]modelKeyBinding{}
	for _, mk := range mks {
		byModel[mk.ModelID] = append(byModel[mk.ModelID], modelKeyBinding{
			KeyID: mk.KeyID, Weight: normalizeBindingWeight(mk.Weight),
		})
	}
	now := time.Now().Unix()
	bansByModel := map[int64]map[int64]string{}
	var bans []store.ModelKeyBan
	if err := s.store.DB.Find(&bans).Error; err == nil {
		for _, b := range bans {
			if b.Status == "temp_banned" && b.BannedUntil <= now {
				continue // 过期 temp_banned 半开可用，不算禁用
			}
			m := bansByModel[b.ModelID]
			if m == nil {
				m = map[int64]string{}
				bansByModel[b.ModelID] = m
			}
			m[b.KeyID] = b.BanReason
		}
	}
	out := make([]modelResp, 0, len(models))
	for _, m := range models {
		bindings := byModel[m.ID]
		if bindings == nil {
			bindings = []modelKeyBinding{}
		}
		banned := bansByModel[m.ID]
		if banned == nil {
			banned = map[int64]string{}
		}
		out = append(out, modelResp{Model: m, KeyBindings: bindings, BannedKeys: banned})
	}
	writeJSON(w, http.StatusOK, out)
}

// validateKeysBelongToProvider 校验密钥存在且均属于指定提供商（密钥物理上无法服务另一提供商的模型）。
func (s *Server) validateKeysBelongToProvider(keyIDs []int64, providerID int64) (bool, string) {
	if len(keyIDs) == 0 {
		return true, ""
	}
	var keys []store.ApiKey
	if err := s.store.DB.Where("id IN ?", keyIDs).Find(&keys).Error; err != nil {
		return false, err.Error()
	}
	if len(keys) != len(uniqueInt64(keyIDs)) {
		return false, "one or more keys do not exist"
	}
	for _, k := range keys {
		if k.ProviderID != providerID {
			return false, "key '" + maskKey(k.KeyValue) + "' belongs to a different provider"
		}
	}
	return true, ""
}

func uniqueInt64(xs []int64) []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(xs))
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func normalizeBindingWeight(w int) int {
	if w <= 0 {
		return 1
	}
	return w
}

func keyIDsFromBindings(bindings []modelKeyBinding) []int64 {
	ids := make([]int64, 0, len(bindings))
	for _, b := range bindings {
		ids = append(ids, b.KeyID)
	}
	if ids == nil {
		return []int64{}
	}
	return ids
}

func normalizeKeyBindings(bindings []modelKeyBinding) []modelKeyBinding {
	out := make([]modelKeyBinding, 0, len(bindings))
	index := map[int64]int{}
	for _, b := range bindings {
		if b.KeyID <= 0 {
			continue
		}
		b.Weight = normalizeBindingWeight(b.Weight)
		if i, ok := index[b.KeyID]; ok {
			out[i] = b // 重复 key_id 后写覆盖
			continue
		}
		index[b.KeyID] = len(out)
		out = append(out, b)
	}
	return out
}

// resolveKeyBindings 归一请求体里的 key_bindings。set=false 表示请求未提供该字段。
func resolveKeyBindings(bindings []modelKeyBinding) (out []modelKeyBinding, set bool) {
	if bindings != nil {
		return normalizeKeyBindings(bindings), true
	}
	return nil, false
}

func (s *Server) createModel(w http.ResponseWriter, r *http.Request) {
	var req modelCreateReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.ProviderID <= 0 || req.Name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "provider_id and name are required")
		return
	}
	if req.Protocol == "" {
		req.Protocol = "completions"
	}
	if !validProtocols[req.Protocol] {
		writeErr(w, http.StatusBadRequest, "bad_request", "protocol must be completions, responses, messages or gemini")
		return
	}
	if req.Type == "" {
		req.Type = "chat"
	}
	if !validModelTypes[req.Type] {
		writeErr(w, http.StatusBadRequest, "bad_request", "type must be chat, embedding, rerank, image, tts, stt or video")
		return
	}
	// 非 chat 类型出站固定 completions 风格直通（业界无可归一标准），不支持协议转换
	if req.Type != "chat" && req.Protocol != "completions" {
		writeErr(w, http.StatusBadRequest, "bad_request", "非 chat 模型仅支持 completions 协议")
		return
	}
	if req.BillingMode == "" {
		req.BillingMode = "token"
	}
	if !validBillingModes[req.BillingMode] {
		writeErr(w, http.StatusBadRequest, "bad_request", "billing_mode must be token or per_call")
		return
	}
	if req.InputPrice < 0 || req.CachedPrice < 0 || req.OutputPrice < 0 || req.PerCallPrice < 0 {
		writeErr(w, http.StatusBadRequest, "bad_request", "prices must not be negative")
		return
	}
	// 验证 ApiPath 格式
	if req.ApiPath != "" {
		if !strings.HasPrefix(req.ApiPath, "/") && !strings.HasPrefix(req.ApiPath, "http://") && !strings.HasPrefix(req.ApiPath, "https://") {
			writeErr(w, http.StatusBadRequest, "bad_request", "api_path 必须以 / 或 http:// 或 https:// 开头")
			return
		}
	}
	// 验证 BodyOverride 格式
	if req.BodyOverride != "" {
		var tmp map[string]any
		if err := json.Unmarshal([]byte(req.BodyOverride), &tmp); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "body_override 必须是有效的 JSON 对象")
			return
		}
	}
	var provider store.Provider
	if err := s.store.DB.First(&provider, req.ProviderID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "provider not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	bindings, _ := resolveKeyBindings(req.KeyBindings)
	if len(bindings) == 0 {
		writeErr(w, http.StatusBadRequest, "bad_request", "至少绑定一个密钥（模型必须通过密钥访问上游）")
		return
	}
	if ok, msg := s.validateKeysBelongToProvider(keyIDsFromBindings(bindings), req.ProviderID); !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", msg)
		return
	}
	m := store.Model{
		ProviderID: req.ProviderID, Name: req.Name, Type: req.Type, Protocol: req.Protocol,
		ApiPath: req.ApiPath, BodyOverride: req.BodyOverride,
		InputPrice: req.InputPrice, CachedPrice: req.CachedPrice, OutputPrice: req.OutputPrice,
		PerCallPrice: req.PerCallPrice,
		BillingMode:  req.BillingMode, PriceCurrency: "USD",
	}
	err := s.store.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&m).Error; err != nil {
			return err
		}
		for _, b := range bindings {
			if err := tx.Create(&store.ModelKey{ModelID: m.ID, KeyID: b.KeyID, Weight: b.Weight}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, http.StatusConflict, "conflict", "model name already exists under this provider")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, modelResp{Model: m, KeyBindings: bindings, BannedKeys: map[int64]string{}})
}

type modelUpdateReq struct {
	ProviderID   *int64            `json:"provider_id"`
	Name         *string           `json:"name"`
	Type         *string           `json:"type"`
	Protocol     *string           `json:"protocol"`
	InputPrice   *float64          `json:"input_price"`
	CachedPrice  *float64          `json:"cached_price"`
	OutputPrice  *float64          `json:"output_price"`
	PerCallPrice *float64          `json:"per_call_price"`
	BillingMode  *string           `json:"billing_mode"`
	ApiPath      *string           `json:"api_path"`
	BodyOverride *string           `json:"body_override"`
	KeyBindings  []modelKeyBinding `json:"key_bindings"`
}

func (s *Server) updateModel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var req modelUpdateReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var m store.Model
	if err := s.store.DB.First(&m, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "model not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if req.ProviderID != nil && *req.ProviderID != m.ProviderID {
		writeErr(w, http.StatusBadRequest, "bad_request", "changing model provider is not allowed; delete and recreate the model")
		return
	}
	simple := map[string]any{}
	if req.Name != nil {
		v := strings.TrimSpace(*req.Name)
		if v == "" {
			writeErr(w, http.StatusBadRequest, "bad_request", "name must not be empty")
			return
		}
		simple["name"] = v
	}
	if req.Protocol != nil {
		if !validProtocols[*req.Protocol] {
			writeErr(w, http.StatusBadRequest, "bad_request", "protocol must be completions, responses, messages or gemini")
			return
		}
		simple["protocol"] = *req.Protocol
	}
	if req.Type != nil {
		if !validModelTypes[*req.Type] {
			writeErr(w, http.StatusBadRequest, "bad_request", "type must be chat, embedding, rerank, image, tts, stt or video")
			return
		}
		simple["type"] = *req.Type
	}
	// 组合校验：type 与 protocol 以「更新后生效值」判断，防止单边更新漏过非法组合
	effType, effProto := m.Type, m.Protocol
	if req.Type != nil {
		effType = *req.Type
	}
	if req.Protocol != nil {
		effProto = *req.Protocol
	}
	if effType != "" && effType != "chat" && effProto != "completions" {
		writeErr(w, http.StatusBadRequest, "bad_request", "非 chat 模型仅支持 completions 协议")
		return
	}
	if req.InputPrice != nil {
		if *req.InputPrice < 0 {
			writeErr(w, http.StatusBadRequest, "bad_request", "input_price must not be negative")
			return
		}
		simple["input_price"] = *req.InputPrice
	}
	if req.CachedPrice != nil {
		if *req.CachedPrice < 0 {
			writeErr(w, http.StatusBadRequest, "bad_request", "cached_price must not be negative")
			return
		}
		simple["cached_price"] = *req.CachedPrice
	}
	if req.OutputPrice != nil {
		if *req.OutputPrice < 0 {
			writeErr(w, http.StatusBadRequest, "bad_request", "output_price must not be negative")
			return
		}
		simple["output_price"] = *req.OutputPrice
	}
	if req.PerCallPrice != nil {
		if *req.PerCallPrice < 0 {
			writeErr(w, http.StatusBadRequest, "bad_request", "per_call_price must not be negative")
			return
		}
		simple["per_call_price"] = *req.PerCallPrice
	}
	if req.BillingMode != nil {
		if !validBillingModes[*req.BillingMode] {
			writeErr(w, http.StatusBadRequest, "bad_request", "billing_mode must be token or per_call")
			return
		}
		simple["billing_mode"] = *req.BillingMode
	}
	if req.ApiPath != nil {
		if *req.ApiPath != "" {
			if !strings.HasPrefix(*req.ApiPath, "/") && !strings.HasPrefix(*req.ApiPath, "http://") && !strings.HasPrefix(*req.ApiPath, "https://") {
				writeErr(w, http.StatusBadRequest, "bad_request", "api_path 必须以 / 或 http:// 或 https:// 开头")
				return
			}
		}
		simple["api_path"] = *req.ApiPath
	}
	if req.BodyOverride != nil {
		if *req.BodyOverride != "" {
			var tmp map[string]any
			if err := json.Unmarshal([]byte(*req.BodyOverride), &tmp); err != nil {
				writeErr(w, http.StatusBadRequest, "bad_request", "body_override 必须是有效的 JSON 对象")
				return
			}
		}
		simple["body_override"] = *req.BodyOverride
	}
	bindings, bindingsSet := resolveKeyBindings(req.KeyBindings)
	if len(simple) == 0 && !bindingsSet {
		writeErr(w, http.StatusBadRequest, "bad_request", "no fields to update")
		return
	}
	if bindingsSet {
		if len(bindings) == 0 {
			writeErr(w, http.StatusBadRequest, "bad_request", "至少绑定一个密钥（清空绑定请直接删除模型）")
			return
		}
		if ok, msg := s.validateKeysBelongToProvider(keyIDsFromBindings(bindings), m.ProviderID); !ok {
			writeErr(w, http.StatusBadRequest, "bad_request", msg)
			return
		}
	}
	err := s.store.DB.Transaction(func(tx *gorm.DB) error {
		if len(simple) > 0 {
			if err := tx.Model(&m).Updates(simple).Error; err != nil {
				return err
			}
		}
		if bindingsSet {
			if err := tx.Where("model_id = ?", id).Delete(&store.ModelKey{}).Error; err != nil {
				return err
			}
			for _, b := range bindings {
				if err := tx.Create(&store.ModelKey{ModelID: id, KeyID: b.KeyID, Weight: b.Weight}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, http.StatusConflict, "conflict", "model name already exists under this provider")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	_ = s.store.DB.First(&m, id).Error
	var mks []store.ModelKey
	_ = s.store.DB.Where("model_id = ?", id).Order("key_id").Find(&mks).Error
	outBindings := make([]modelKeyBinding, 0, len(mks))
	for _, mk := range mks {
		outBindings = append(outBindings, modelKeyBinding{KeyID: mk.KeyID, Weight: normalizeBindingWeight(mk.Weight)})
	}
	banned := map[int64]string{}
	var bans []store.ModelKeyBan
	if err := s.store.DB.Where("model_id = ?", id).Find(&bans).Error; err == nil {
		for _, b := range bans {
			banned[b.KeyID] = b.BanReason
		}
	}
	writeJSON(w, http.StatusOK, modelResp{Model: m, KeyBindings: outBindings, BannedKeys: banned})
}

func (s *Server) deleteModel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var m store.Model
	if err := s.store.DB.First(&m, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "model not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	err := s.store.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("model_id = ?", id).Delete(&store.RouteTarget{}).Error; err != nil {
			return err
		}
		if err := tx.Where("model_id = ?", id).Delete(&store.ModelKey{}).Error; err != nil {
			return err
		}
		if err := tx.Where("model_id = ?", id).Delete(&store.ModelKeyBan{}).Error; err != nil {
			return err
		}
		return tx.Delete(&store.Model{}, id).Error
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// enableModel 手动解禁：清除该模型全部组合禁用。
func (s *Server) enableModel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var m store.Model
	if err := s.store.DB.First(&m, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "model not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if err := breaker.New(s.store).UnbanAllModelKeys(m.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "model unbanned"})
}

// disableModel 手动禁用：禁用该模型全部组合（perm_banned，永不过期）。
func (s *Server) disableModel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var m store.Model
	if err := s.store.DB.First(&m, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "model not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if err := breaker.New(s.store).BanAllModelKeys(m.ID, store.ManualBanReason); err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "model disabled"})
}

// modelKeyPair 解析并校验路径中的模型 id 与密钥 id（存在性），失败时已写入错误响应。
func (s *Server) modelKeyPair(w http.ResponseWriter, r *http.Request) (store.Model, store.ApiKey, bool) {
	modelID, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid_id", "invalid model id")
		return store.Model{}, store.ApiKey{}, false
	}
	keyIDStr := chi.URLParam(r, "key_id")
	keyID, err := strconv.ParseInt(keyIDStr, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_id", "invalid key id")
		return store.Model{}, store.ApiKey{}, false
	}
	var m store.Model
	if err := s.store.DB.First(&m, modelID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "model not found")
		} else {
			writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		}
		return m, store.ApiKey{}, false
	}
	var k store.ApiKey
	if err := s.store.DB.First(&k, keyID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "key not found")
		} else {
			writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		}
		return m, k, false
	}
	return m, k, true
}

// unbanModelKey 手动解禁模型-密钥组合。
func (s *Server) unbanModelKey(w http.ResponseWriter, r *http.Request) {
	m, k, ok := s.modelKeyPair(w, r)
	if !ok {
		return
	}
	rec := breaker.New(s.store)
	if err := rec.UnbanModelKey(m.ID, k.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "model-key combination unbanned"})
}

// banModelKey 手动禁用模型-密钥组合（perm_banned，永不过期；解禁走 DELETE bans/{key_id}）。
func (s *Server) banModelKey(w http.ResponseWriter, r *http.Request) {
	m, k, ok := s.modelKeyPair(w, r)
	if !ok {
		return
	}
	ban := store.ModelKeyBan{
		ModelID:   m.ID,
		KeyID:     k.ID,
		Status:    "perm_banned",
		BanReason: store.ManualBanReason,
		Origin:    store.BanOriginManual,
	}
	err := s.store.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "model_id"}, {Name: "key_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"status": "perm_banned", "banned_until": 0,
			"ban_reason": store.ManualBanReason, "last_error": "",
			"origin": store.BanOriginManual, "probe_lease_until": 0,
			"last_probe_at": 0, "last_probe_ok": false, "last_probe_error": "",
			"probe_fail_count": 0, "next_probe_at": 0,
		}),
	}).Create(&ban).Error
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "model-key combination banned"})
}

// modelKeyBanItem 某模型下单个密钥组合的禁用明细（轻量查询，不探测上游）。
type modelKeyBanItem struct {
	KeyID       int64  `json:"key_id"`
	KeyName     string `json:"key_name"`
	KeyMasked   string `json:"key_masked"`
	Status      string `json:"status"` // active | temp_banned | perm_banned
	BannedUntil int64  `json:"banned_until"`
	FailCount   int    `json:"fail_count"`
	BanReason   string `json:"ban_reason,omitempty"`
	LastError   string `json:"last_error,omitempty"`

	// 自动恢复相关（active 行这些字段为零值）。
	Origin          string `json:"origin,omitempty"` // auto | manual
	LastProbeAt     int64  `json:"last_probe_at"`
	LastProbeOK     bool   `json:"last_probe_ok"`
	LastProbeError  string `json:"last_probe_error,omitempty"`
	ProbeFailCount  int    `json:"probe_fail_count"`
	NextProbeAt     int64  `json:"next_probe_at"`
	ProbeEligible   bool   `json:"probe_eligible"`
	ProbeSkipReason string `json:"probe_skip_reason,omitempty"` // manual | auth | type | mode | temp | disabled
}

// getModelKeyBans 返回模型下全部绑定密钥的组合禁用明细。
func (s *Server) getModelKeyBans(w http.ResponseWriter, r *http.Request) {
	modelID, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid_id", "invalid model id")
		return
	}
	var m store.Model
	if err := s.store.DB.First(&m, modelID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "model not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	var mks []store.ModelKey
	if err := s.store.DB.Where("model_id = ?", modelID).Find(&mks).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	keyByID := map[int64]store.ApiKey{}
	if len(mks) > 0 {
		ids := make([]int64, 0, len(mks))
		for _, mk := range mks {
			ids = append(ids, mk.KeyID)
		}
		var keys []store.ApiKey
		if err := s.store.DB.Where("id IN ?", ids).Find(&keys).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
			return
		}
		for _, k := range keys {
			keyByID[k.ID] = k
		}
	}
	banByKey := map[int64]store.ModelKeyBan{}
	var bans []store.ModelKeyBan
	if err := s.store.DB.Where("model_id = ?", modelID).Find(&bans).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	for _, b := range bans {
		banByKey[b.KeyID] = b
	}
	now := time.Now().Unix()
	cfg := s.rt.Snapshot()
	// 与路由选择同口径：跨提供商的密钥绑定不参与模型健康判定。
	boundKeys := make([]store.ApiKey, 0, len(mks))
	for _, mk := range mks {
		if k, ok := keyByID[mk.KeyID]; ok && k.ProviderID == m.ProviderID {
			boundKeys = append(boundKeys, k)
		}
	}
	modelStatus, _, _, _, _, _ := store.ModelHealth(now, boundKeys, banByKey)

	probeTypeAllowed := func(t string) bool {
		if t == "" {
			t = "chat"
		}
		for _, allowed := range cfg.ProbeTypes {
			if allowed == t {
				return true
			}
		}
		return false
	}
	// probeSkipReason 解释“为什么这条禁用不会自动恢复”，供管理台直接展示。
	probeSkipReason := func(b store.ModelKeyBan) string {
		switch {
		case b.Origin == store.BanOriginManual || b.BanReason == store.ManualBanReason:
			return "manual"
		case !cfg.ProbeRecoverEnabled:
			return "disabled"
		case !probeTypeAllowed(m.Type):
			return "type"
		case !cfg.ProbeRecoverAuth && (b.LastError == "401" || b.LastError == "403"):
			return "auth"
		case cfg.ProbeMode == store.ProbeModeDisabledOnly && modelStatus != "disabled":
			return "mode"
		}
		return ""
	}

	items := make([]modelKeyBanItem, 0, len(mks))
	for _, mk := range mks {
		item := modelKeyBanItem{KeyID: mk.KeyID}
		if k, ok := keyByID[mk.KeyID]; ok {
			item.KeyName = k.Name
			item.KeyMasked = maskKey(k.KeyValue)
		}
		if b, ok := banByKey[mk.KeyID]; ok {
			item.FailCount = b.FailCount
			item.LastError = b.LastError
			switch {
			case b.Status == "perm_banned":
				item.Status = "perm_banned"
				item.BanReason = b.BanReason
				item.Origin = b.Origin
				if item.Origin == "" {
					item.Origin = store.BanOriginAuto
				}
				item.LastProbeAt = b.LastProbeAt
				item.LastProbeOK = b.LastProbeOK
				item.LastProbeError = b.LastProbeError
				item.ProbeFailCount = b.ProbeFailCount
				item.NextProbeAt = b.NextProbeAt
				if reason := probeSkipReason(b); reason != "" {
					item.ProbeSkipReason = reason
				} else {
					item.ProbeEligible = true
				}
			case b.Status == "temp_banned" && b.BannedUntil > now:
				item.Status = "temp_banned"
				item.BannedUntil = b.BannedUntil
				item.BanReason = b.BanReason
				item.ProbeSkipReason = "temp"
			default:
				item.Status = "active" // 过期 temp_banned 半开可用
			}
		} else {
			item.Status = "active"
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, items)
}
