package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/router"
	"github.com/cloudomni/omnigate/internal/store"
)

const (
	probeMaxTokens    = 16
	probeBodyLimit    = 4 << 10
	probeMessageTrunc = 300
)

// ProbeResult 单模型可用性探测结果。
type ProbeResult struct {
	Model            string `json:"model"`
	ModelID          int64  `json:"model_id"`
	Provider         string `json:"provider"`
	Protocol         string `json:"protocol"`
	KeyID            int64  `json:"key_id"`
	Ok               bool   `json:"ok"`
	HTTPStatus       int    `json:"http_status"`
	LatencyMs        int64  `json:"latency_ms"`
	ErrCode          string `json:"error_code,omitempty"`
	Message          string `json:"message,omitempty"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
}

// KeyProbeResult 逐密钥探测结果：附密钥标识、当前状态与模型-密钥组合禁用状态，供管理台测试弹窗展示与操作。
type KeyProbeResult struct {
	ProbeResult
	KeyName   string `json:"key_name"`
	KeyMasked string `json:"key_masked"`
	KeyStatus string `json:"key_status"`
	Banned    bool   `json:"banned"`               // 该模型下的此密钥组合是否被禁用（手动或失败归因）
	BanReason string `json:"ban_reason,omitempty"` // 组合禁用原因（banned=true 时）
}

// ModelKeysTestResult 单模型全量密钥探测结果。
type ModelKeysTestResult struct {
	ModelID  int64            `json:"model_id"`
	Model    string           `json:"model"`
	Provider string           `json:"provider"`
	Protocol string           `json:"protocol"`
	Keys     []KeyProbeResult `json:"keys"`
}

func maskKeyValue(kv string) string {
	if len(kv) <= 8 {
		return "****"
	}
	return kv[:5] + "****" + kv[len(kv)-4:]
}

func truncateMsg(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// ProbeOptions 控制单组合探测的执行方式。
type ProbeOptions struct {
	// Timeout 覆盖提供商默认超时；<=0 表示沿用 provider.TimeoutMs。
	Timeout time.Duration
	// Strict 要求响应结构与模型类型匹配。自动恢复必须打开，避免把 200 维护页当成恢复；
	// 手动测试沿用旧口径（只看 2xx）。
	Strict bool
}

// ProbeModelKey 探测一个指定的「模型 × 密钥」组合，供定时自动恢复使用。
//
// 与 ProbeModel 的区别：不经过路由选择（即使组合已被禁用也会真实调用）、可覆盖超时、
// 可开启严格响应校验。仍然不写 request_log。
func ProbeModelKey(ctx context.Context, db *store.Store, rt *config.RuntimeManager, modelID, keyID int64, opt ProbeOptions) ProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	var m store.Model
	if err := db.DB.First(&m, modelID).Error; err != nil {
		return ProbeResult{ModelID: modelID, KeyID: keyID, ErrCode: "model_not_found", Message: "模型不存在"}
	}
	var provider store.Provider
	if err := db.DB.First(&provider, m.ProviderID).Error; err != nil {
		return ProbeResult{ModelID: m.ID, Model: m.Name, KeyID: keyID, ErrCode: "provider_not_found", Message: "提供商不存在"}
	}
	var key store.ApiKey
	if err := db.DB.First(&key, keyID).Error; err != nil {
		return ProbeResult{ModelID: m.ID, Model: m.Name, Provider: provider.Name, KeyID: keyID,
			ErrCode: "key_not_found", Message: "密钥不存在"}
	}
	if key.ProviderID != provider.ID {
		return ProbeResult{ModelID: m.ID, Model: m.Name, Provider: provider.Name, KeyID: key.ID,
			ErrCode: "key_provider_mismatch", Message: "密钥不属于该提供商"}
	}
	var bound int64
	if err := db.DB.Model(&store.ModelKey{}).Where("model_id = ? AND key_id = ?", m.ID, key.ID).
		Count(&bound).Error; err != nil {
		return ProbeResult{ModelID: m.ID, Model: m.Name, Provider: provider.Name, KeyID: key.ID,
			ErrCode: "db_error", Message: err.Error()}
	}
	if bound == 0 {
		return ProbeResult{ModelID: m.ID, Model: m.Name, Provider: provider.Name, KeyID: key.ID,
			ErrCode: "no_key_bound", Message: "模型未绑定该密钥"}
	}
	if opt.Timeout > 0 {
		provider.TimeoutMs = int(opt.Timeout / time.Millisecond)
	}
	return probeModelKey(ctx, m, provider, key, opt.Strict)
}

// ProbeModel 用一个极小请求真实调用上游验证模型可用性：
// 走与正式代理相同的协议适配器；不写 request_log（探测流量不计入统计）。
func ProbeModel(db *store.Store, rt *config.RuntimeManager, modelID int64) ProbeResult {
	var m store.Model
	if err := db.DB.First(&m, modelID).Error; err != nil {
		return ProbeResult{ModelID: modelID, ErrCode: "model_not_found", Message: "模型不存在"}
	}
	var provider store.Provider
	if err := db.DB.First(&provider, m.ProviderID).Error; err != nil {
		return ProbeResult{ModelID: m.ID, Model: m.Name, ErrCode: "provider_not_found", Message: "提供商不存在"}
	}

	sel := router.NewSelector(db)
	snap, found, err := sel.LoadSnapshotByModel(m.ID)
	if err != nil || !found {
		return ProbeResult{ModelID: m.ID, Model: m.Name, Provider: provider.Name, Protocol: m.Protocol,
			ErrCode: "no_key_bound", Message: "未绑定密钥"}
	}
	att, ok := sel.PickForModel(snap, time.Now())
	if !ok {
		return ProbeResult{ModelID: m.ID, Model: m.Name, Provider: provider.Name, Protocol: m.Protocol,
			ErrCode: "no_key_available", Message: "全部密钥不可用（禁用/冷却中）"}
	}
	return probeModelKey(context.Background(), m, provider, att.Key, false)
}

// ProbeModelKeys 并发探测模型绑定的每一个密钥（含禁用/冷却中的——手动诊断动作，非代理流量）。
func ProbeModelKeys(db *store.Store, rt *config.RuntimeManager, modelID int64) (ModelKeysTestResult, bool) {
	var m store.Model
	if err := db.DB.First(&m, modelID).Error; err != nil {
		return ModelKeysTestResult{ModelID: modelID, Keys: []KeyProbeResult{}}, false
	}
	out := ModelKeysTestResult{ModelID: m.ID, Model: m.Name, Protocol: m.Protocol, Keys: []KeyProbeResult{}}
	var provider store.Provider
	if err := db.DB.First(&provider, m.ProviderID).Error; err == nil {
		out.Provider = provider.Name
	}

	var keys []store.ApiKey
	if err := db.DB.
		Joins("JOIN model_key mk ON mk.key_id = api_key.id").
		Where("mk.model_id = ?", modelID).
		Order("api_key.id").Find(&keys).Error; err != nil {
		return out, true
	}

	// 组合禁用状态：一次查询本模型全部 ban，避免逐 key 查询
	banByKey := map[int64]store.ModelKeyBan{}
	var bans []store.ModelKeyBan
	if err := db.DB.Where("model_id = ?", modelID).Find(&bans).Error; err == nil {
		for _, b := range bans {
			banByKey[b.KeyID] = b
		}
	}
	now := time.Now().Unix()

	results := make([]KeyProbeResult, len(keys))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i := range keys {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			k := keys[idx]
			keyStatus := "active"
			banned := false
			banReason := ""
			if b, ok := banByKey[k.ID]; ok {
				switch {
				case b.Status == "perm_banned":
					keyStatus, banned, banReason = "disabled", true, b.BanReason
				case b.Status == "temp_banned" && b.BannedUntil > now:
					keyStatus, banned, banReason = "cooldown", true, b.BanReason
				}
			}
			r := KeyProbeResult{
				ProbeResult: probeModelKey(context.Background(), m, provider, k, false),
				KeyName:     k.Name,
				KeyMasked:   maskKeyValue(k.KeyValue),
				KeyStatus:   keyStatus,
				Banned:      banned,
				BanReason:   banReason,
			}
			results[idx] = r
		}(i)
	}
	wg.Wait()
	out.Keys = results
	return out, true
}

// ProbeModelKeysByName 按 provider/model 定位模型后逐密钥探测（管理台直达测试入口）。
// 解析或模型定位失败返回 found=false；探测本身失败由 result.Keys 表达。
func ProbeModelKeysByName(db *store.Store, rt *config.RuntimeManager, name string) (ModelKeysTestResult, bool) {
	provName, modelName, ok := router.SplitProviderModel(name)
	if !ok {
		return ModelKeysTestResult{}, false
	}
	var p store.Provider
	if err := db.DB.Where("name = ?", provName).First(&p).Error; err != nil {
		return ModelKeysTestResult{}, false
	}
	var m store.Model
	if err := db.DB.Where("provider_id = ? AND name = ?", p.ID, modelName).First(&m).Error; err != nil {
		return ModelKeysTestResult{}, false
	}
	return ProbeModelKeys(db, rt, m.ID)
}

// probeModelKey 用指定密钥发起一次极小真实请求（探测核心，不写 request_log）。
// 按模型类型构造最小载荷：chat → 一条 ping 消息；embedding → 单串输入；rerank → 单文档重排；image → 一句生图提示；
// tts → 一句合成；stt → 极小静音 WAV；video → 最短时长提交（会在上游排队一次真实渲染，仅验证连通与鉴权）。
func probeModelKey(ctx context.Context, m store.Model, provider store.Provider, key store.ApiKey, strict bool) ProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	res := ProbeResult{ModelID: m.ID, Model: m.Name, Provider: provider.Name, Protocol: m.Protocol, KeyID: key.ID}

	modelType := m.Type
	if modelType == "" {
		modelType = "chat"
	}
	if modelType == "tts" || modelType == "stt" {
		return probeAudioModelKey(ctx, m, provider, key, modelType)
	}
	adapter := AdapterFor(m.Protocol)
	var req map[string]any
	var endpoint string
	switch modelType {
	case "embedding":
		req = map[string]any{"model": m.Name, "input": "ping"}
		endpoint = strings.TrimRight(provider.BaseURL, "/") + "/embeddings"
	case "rerank":
		req = map[string]any{"model": m.Name, "query": "ping", "documents": []string{"pong"}}
		endpoint = strings.TrimRight(provider.BaseURL, "/") + "/rerank"
	case "image":
		req = map[string]any{"model": m.Name, "prompt": "ping"}
		endpoint = strings.TrimRight(provider.BaseURL, "/") + "/images/generations"
	case "video":
		req = map[string]any{"model": m.Name, "prompt": "ping", "seconds": "4"}
		endpoint = strings.TrimRight(provider.BaseURL, "/") + "/videos"
	default:
		// messages 必须是 []any：适配器统一按 req["messages"].([]any) 取值，
		// 传 []map[string]any 会断言失败导致消息被静默丢弃（responses 缺 input、
		// anthropic/gemini 拿到空 messages/contents，上游一律 400）。
		req = map[string]any{
			"model":      m.Name,
			"max_tokens": float64(probeMaxTokens),
			"messages":   []any{map[string]any{"role": "user", "content": "ping"}},
		}
		endpoint = adapter.endpoint(provider.BaseURL, &m)
	}
	converted, err := adapter.buildBody(req)
	if err != nil {
		res.ErrCode, res.Message = errProtocolConvertFailed, err.Error()
		return res
	}
	// 应用 body_override：合并覆盖字段到转换后的请求体
	if m.BodyOverride != "" {
		var override map[string]any
		if err := json.Unmarshal([]byte(m.BodyOverride), &override); err == nil {
			for k, v := range override {
				converted[k] = v
			}
		}
	}
	body, err := marshalJSON(converted)
	if err != nil {
		res.ErrCode, res.Message = errMarshalFailed, err.Error()
		return res
	}

	timeoutMs := provider.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 120000
	}
	client := HTTPClientFor(provider, time.Duration(timeoutMs)*time.Millisecond)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		res.ErrCode, res.Message = errBadUpstreamURL, err.Error()
		return res
	}
	httpReq.Header.Set("Content-Type", "application/json")
	extra := map[string]string{}
	adapter.setHeaders(extra, key.KeyValue)
	for k, v := range extra {
		httpReq.Header.Set(k, v)
	}
	ApplyUpstreamIdentity(httpReq, provider, nil)

	start := time.Now()
	resp, err := client.Do(httpReq)
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.ErrCode, res.Message = errConnectionFailed, truncateMsg(err.Error(), probeMessageTrunc)
		return res
	}
	defer func() { _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, probeBodyLimit)); _ = resp.Body.Close() }()
	res.HTTPStatus = resp.StatusCode

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, probeBodyLimit))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res.ErrCode = strconv.Itoa(resp.StatusCode)
		res.Message = truncateMsg(string(respBody), probeMessageTrunc)
		return res
	}
	if strict {
		if ok, reason := strictProbeOK(modelType, respBody); !ok {
			res.ErrCode = "invalid_response"
			res.Message = reason
			return res
		}
	}
	out, u, convErr := adapter.convertBuffered(respBody)
	_ = out
	if convErr == nil && (u.prompt > 0 || u.completion > 0) {
		res.PromptTokens, res.CompletionTokens = u.prompt, u.completion
	} else if modelType == "embedding" {
		e := embeddingKind.parseUsage(respBody)
		res.PromptTokens, res.CompletionTokens = e.prompt, e.completion
	} else if modelType == "rerank" {
		e := rerankKind.parseUsage(respBody)
		res.PromptTokens, res.CompletionTokens = e.prompt, e.completion
	} else if modelType == "image" {
		e := imageKind.parseUsage(respBody)
		res.PromptTokens, res.CompletionTokens = e.prompt, e.completion
	} else {
		// openai 直通适配器不解析 usage，这里按 chat 格式兜底提取
		var generic struct {
			Usage *struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(respBody, &generic) == nil && generic.Usage != nil {
			res.PromptTokens, res.CompletionTokens = generic.Usage.PromptTokens, generic.Usage.CompletionTokens
		}
	}
	res.Ok = true
	return res
}

// ProbeProvider 并发探测某提供商下全部模型（并发度 4）。
func ProbeProvider(db *store.Store, rt *config.RuntimeManager, providerID int64) ([]ProbeResult, bool) {
	var provider store.Provider
	if err := db.DB.First(&provider, providerID).Error; err != nil {
		return nil, false
	}
	var models []store.Model
	if err := db.DB.Where("provider_id = ?", providerID).Order("id").Find(&models).Error; err != nil {
		return nil, false
	}
	results := make([]ProbeResult, len(models))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := range models {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = ProbeModel(db, rt, models[idx].ID)
		}(i)
	}
	wg.Wait()
	return results, true
}

// probeSilentWAV 44 字节头 + 800 采样 16bit 8kHz mono ≈ 0.1s 静音。
var probeSilentWAV = []byte{
	'R', 'I', 'F', 'F', 0x24, 0x06, 0x00, 0x00, 'W', 'A', 'V', 'E',
	'f', 'm', 't', ' ', 16, 0, 0, 0, 1, 0, 1, 0,
	0x40, 0x1f, 0x00, 0x00, 0x80, 0x3e, 0x00, 0x00, 2, 0, 16, 0,
	'd', 'a', 't', 'a', 0x00, 0x06, 0x00, 0x00,
}

func probeAudioModelKey(ctx context.Context, m store.Model, provider store.Provider, key store.ApiKey, modelType string) ProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	res := ProbeResult{ModelID: m.ID, Model: m.Name, Provider: provider.Name, Protocol: m.Protocol, KeyID: key.ID}
	timeoutMs := provider.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 120000
	}
	client := HTTPClientFor(provider, time.Duration(timeoutMs)*time.Millisecond)

	var body io.Reader
	var contentType, endpoint string
	if modelType == "tts" {
		req := map[string]any{"model": m.Name, "input": "ping", "voice": "alloy"}
		if m.BodyOverride != "" {
			var override map[string]any
			if err := json.Unmarshal([]byte(m.BodyOverride), &override); err == nil {
				for k, v := range override {
					req[k] = v
				}
			}
		}
		b, err := marshalJSON(req)
		if err != nil {
			res.ErrCode, res.Message = errMarshalFailed, err.Error()
			return res
		}
		body = bytes.NewReader(b)
		contentType = "application/json"
		endpoint = strings.TrimRight(provider.BaseURL, "/") + "/audio/speech"
		if m.ApiPath != "" {
			endpoint = m.ApiPath
		}
	} else {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("model", m.Name)
		fw, err := mw.CreateFormFile("file", "probe.wav")
		if err != nil {
			res.ErrCode, res.Message = errMarshalFailed, err.Error()
			return res
		}
		wav := append(probeSilentWAV, make([]byte, 0x600)...)
		_, _ = fw.Write(wav)
		_ = mw.Close()
		body = bytes.NewReader(buf.Bytes())
		contentType = mw.FormDataContentType()
		endpoint = strings.TrimRight(provider.BaseURL, "/") + "/audio/transcriptions"
		if m.ApiPath != "" {
			endpoint = m.ApiPath
		}
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		res.ErrCode, res.Message = errBadUpstreamURL, err.Error()
		return res
	}
	httpReq.Header.Set("Content-Type", contentType)
	httpReq.Header.Set("Authorization", "Bearer "+key.KeyValue)
	ApplyUpstreamIdentity(httpReq, provider, nil)

	start := time.Now()
	resp, err := client.Do(httpReq)
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.ErrCode, res.Message = errConnectionFailed, truncateMsg(err.Error(), probeMessageTrunc)
		return res
	}
	defer func() { _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, probeBodyLimit)); _ = resp.Body.Close() }()
	res.HTTPStatus = resp.StatusCode
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, probeBodyLimit))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res.ErrCode = strconv.Itoa(resp.StatusCode)
		res.Message = truncateMsg(string(respBody), probeMessageTrunc)
		return res
	}
	if len(respBody) == 0 {
		res.ErrCode, res.Message = "empty_response", "upstream returned empty body"
		return res
	}
	// 音频响应是二进制，严格模式与普通模式都只要求非空。
	res.Ok = true
	return res
}

// strictProbeOK 校验 2xx 响应是否真的像该模型类型的正常输出。
//
// 只看状态码会被 200 的维护页、网关错误页或「200 + 错误 JSON」骗过，自动解禁后
// 真实流量立刻再失败。这里按类型检查最小特征字段，宁可漏放也不误放。
func strictProbeOK(modelType string, body []byte) (bool, string) {
	if !json.Valid(body) {
		return false, "response is not valid JSON"
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return false, "response is not a JSON object"
	}
	switch modelType {
	case "embedding":
		if !nonEmptyArray(doc["data"]) {
			return false, "response has no embedding data"
		}
	case "rerank":
		if !nonEmptyArray(doc["results"]) {
			return false, "response has no rerank results"
		}
	case "image":
		if !nonEmptyArray(doc["data"]) && !nonEmptyArray(doc["images"]) {
			return false, "response has no image data"
		}
	default:
		// completions → choices；responses → output；messages → content；gemini → candidates。
		// usage 作为兜底，兼容只回 usage 的精简实现。
		if !nonEmptyArray(doc["choices"]) && !nonEmptyArray(doc["output"]) &&
			!nonEmptyArray(doc["content"]) && !nonEmptyString(doc["content"]) &&
			!nonEmptyArray(doc["candidates"]) && !positiveUsage(doc["usage"]) {
			return false, "response has no recognizable payload"
		}
	}
	return true, ""
}

func nonEmptyArray(v any) bool {
	arr, ok := v.([]any)
	return ok && len(arr) > 0
}

func nonEmptyString(v any) bool {
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) != ""
}

func positiveUsage(v any) bool {
	usage, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for _, key := range []string{"prompt_tokens", "completion_tokens", "input_tokens", "output_tokens", "total_tokens"} {
		if n, ok := usage[key].(float64); ok && n > 0 {
			return true
		}
	}
	return false
}

func marshalJSON(v any) ([]byte, error) { return json.Marshal(v) }
