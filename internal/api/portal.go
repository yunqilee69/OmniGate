package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cloudomni/omnigate/internal/proxy"
	"github.com/cloudomni/omnigate/internal/store"
)

// 门户（终端用户只读面）：用虚拟密钥原文鉴权（VKAuthMiddleware 挂在 /portal/api 上），
// 每个处理器只读、且严格限定在鉴权得到的密钥自身范围内。没有任何写入口。
//
// 与代理面 /v1 的关键差别：这里不挂限流与配额中间件——被限流或超额时用户仍应能查看
// 自己的用量与配额，否则门户在最需要它的时候打不开。

// allowedRouteScope 解析密钥的路由白名单，口径与 store.CheckVKRouteAccess 完全一致：
// 空串 / "[]" / 解析后空数组 = 不限（restricted=false），此时逻辑路由与 provider/model
// 直达都可用；受限时只允许集合内的逻辑路由。直达访问在路由解析里是合成 Route.ID=0
// （internal/router/router.go），0 不在白名单里，所以受限密钥调直达必被拒——门户据此
// 不再列出直达模型，避免显示实际调不通的条目。
func allowedRouteScope(vk *store.VirtualKey) (allowed map[int64]bool, restricted bool, err error) {
	if vk.AllowedRoutes == "" || vk.AllowedRoutes == "[]" {
		return nil, false, nil
	}
	var ids []int64
	if err := json.Unmarshal([]byte(vk.AllowedRoutes), &ids); err != nil {
		return nil, false, fmt.Errorf("invalid allowed_routes: %w", err)
	}
	if len(ids) == 0 {
		return nil, false, nil
	}
	allowed = make(map[int64]bool, len(ids))
	for _, id := range ids {
		allowed[id] = true
	}
	return allowed, true, nil
}

// portalVK 取出鉴权中间件注入的密钥。缺失属编程错误（门户路由必挂 VKAuthMiddleware）。
func portalVK(w http.ResponseWriter, r *http.Request) (*store.VirtualKey, bool) {
	vk, ok := GetVKFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusInternalServerError, "internal_error", "virtual key not found in context")
		return nil, false
	}
	return vk, true
}

// portalSpend 当前密钥的金额历史。bucket 只从查询串取窗口粒度，密钥身份只来自鉴权上下文。
func (s *Server) portalSpend(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	resp, err := spendFor(s.store, vk.ID, r.URL.Query().Get("bucket"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// portalMe 当前密钥的自身信息（只读）。回读数据库而非用鉴权时的快照，用量才是最新的。
func (s *Server) portalMe(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	fresh, err := s.store.GetVirtualKey(vk.ID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "virtual key not found")
		return
	}
	// includeFullKey=false：密钥值脱敏。使用者本就持有原文，无需从门户再取一次。
	writeJSON(w, http.StatusOK, s.vkHandler.toVKResponse(fresh, false))
}

// portalUsage 模型在该密钥下的真实用量聚合（近 30 天原始 request_log），供模型广场
// 展示时延、速度与热度。AVG 不筛 status：失败请求的时延同样是「这个模型现在多慢」
// 的真实信号；仅排除 pending（尚未落定的行）。
type portalUsage struct {
	Total        int64   `json:"total"`
	Errors       int64   `json:"errors"`
	AvgLatencyMs float64 `json:"avg_latency_ms"`
	AvgTps       float64 `json:"avg_tps"`
}

// portalTargetResp 路由背后的物理模型（含价格）。
type portalTargetResp struct {
	ModelName     string  `json:"model_name"`
	ProviderName  string  `json:"provider_name"`
	Weight        int     `json:"weight"`
	Type          string  `json:"type"`
	BillingMode   string  `json:"billing_mode"`
	InputPrice    float64 `json:"input_price"`
	CachedPrice   float64 `json:"cached_price"`
	OutputPrice   float64 `json:"output_price"`
	PerCallPrice  float64 `json:"per_call_price"`
	PriceCurrency string  `json:"price_currency"`
	// Usage 当前密钥对该目标模型的真实用量（该密钥近 30 天）；从未调用过为 null。
	Usage *portalUsage `json:"usage,omitempty"`
	// Status 派生健康态，与 /api/health 同一套 store.ModelHealth：
	// active 有密钥可用；cooldown 绑定密钥全部冷却中；disabled 全部永久禁用。
	// 未绑定密钥也归 disabled——门户只展示这三态，调用方看不到「无密钥」这种内部态。
	Status string `json:"status"`
}

// portalMcpTools 算出一个 MCP 目标对该密钥暴露的工具。
// all=true 用后端已同步清单（没同步过就是空，由界面说「清单待同步」）；
// 否则按白名单取：快照里有的带上描述与 schema，没有的只留名称，避免把还没探测到的工具说成不存在。
func portalMcpTools(synced []proxy.Tool, all bool, names []string) []portalMcpToolResp {
	byName := make(map[string]proxy.Tool, len(synced))
	for _, t := range synced {
		byName[t.Name] = t
	}
	if all {
		names = make([]string, 0, len(synced))
		for _, t := range synced {
			names = append(names, t.Name)
		}
	}
	out := make([]portalMcpToolResp, 0, len(names))
	for _, n := range names {
		item := portalMcpToolResp{Name: n}
		if t, ok := byName[n]; ok {
			item.Description = t.Description
			item.InputSchema = t.InputSchema
		}
		out = append(out, item)
	}
	return out
}

// portalMcpToolResp 该密钥在一条 MCP 路由上能调用的工具。
// 名称、描述、入参 schema 都是调用方 tools/list 本来就能问到的，不含后端地址与密钥。
// 白名单里有、但后端快照还没同步到的工具只回名称，描述与 schema 为空。
type portalMcpToolResp struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

// portalRouteResp 可调用的逻辑路由。
type portalRouteResp struct {
	ID                int64              `json:"id"`
	Name              string             `json:"name"`
	Endpoint          string             `json:"endpoint"`
	Remark            string             `json:"remark"`
	FallbackModelName string             `json:"fallback_model_name,omitempty"`
	Targets           []portalTargetResp `json:"targets"`
	// McpTools 仅 endpoint=mcp 的路由有值：该密钥能调用的工具（各目标白名单的并集；
	// 目标未配白名单时用后端已同步的工具补齐）。ExposedAll 表示路由未限制白名单。
	// 不含后端地址、密钥等内部信息。
	McpTools   []portalMcpToolResp `json:"mcp_tools,omitempty"`
	ExposedAll bool                `json:"exposed_all,omitempty"`
}

// portalDirectResp provider/model 直达模型（仅不限路由的密钥可用）。
type portalDirectResp struct {
	ID            string       `json:"id"` // provider/model，直接作为请求的 model 字段
	ProviderName  string       `json:"provider_name"`
	ModelName     string       `json:"model_name"`
	Type          string       `json:"type"`
	BillingMode   string       `json:"billing_mode"`
	InputPrice    float64      `json:"input_price"`
	CachedPrice   float64      `json:"cached_price"`
	OutputPrice   float64      `json:"output_price"`
	PerCallPrice  float64      `json:"per_call_price"`
	PriceCurrency string       `json:"price_currency"`
	Usage         *portalUsage `json:"usage,omitempty"`
	// Status 与路由目标同一套派生健康态（active / cooldown / disabled）。
	Status string `json:"status"`
}

// portalModels 该密钥实际可调用的模型与路由（只读）。字段刻意收窄：
// 不返回 body_override / api_path / 上游密钥等内部配置。
func (s *Server) portalModels(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	scope, restricted, err := allowedRouteScope(vk)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}

	var routes []store.Route
	if err := s.store.DB.Preload("Targets").Preload("McpTargets").Order("id").Find(&routes).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	var models []store.Model
	if err := s.store.DB.Find(&models).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	var mcpBackends []store.MCPBackend
	if err := s.store.DB.Find(&mcpBackends).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	var providers []store.Provider
	if err := s.store.DB.Find(&providers).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	providerName := make(map[int64]string, len(providers))
	for _, p := range providers {
		providerName[p.ID] = p.Name
	}
	modelByID := make(map[int64]store.Model, len(models))
	for _, m := range models {
		modelByID[m.ID] = m
	}
	// 后端已同步的工具定义：路由未配白名单（暴露全部）时名单是空的，界面拿不到「能调哪些工具」，
	// 只能用这份快照补。名称、描述、入参 schema 调用方 tools/list 一问就有，不是内部信息；
	// 后端地址与密钥仍然不外发。
	syncedTools := make(map[int64][]proxy.Tool, len(mcpBackends))
	for _, b := range mcpBackends {
		syncedTools[b.ID] = decodeMCPTools(b.ToolsJSON)
	}

	// 该密钥近 30 天、按 provider/model 聚合的真实用量，供模型广场展示时延/速度/热度。
	// key 用 (provider, model) 而非物理模型 id：request_log 里记的就是这两个名字。
	// 失败请求计入 Errors 但不计入 TPS（估算/失败行没有可信的生成速度）。
	usageByPM := make(map[string]*portalUsage)
	var usageRows []struct {
		Provider string
		Model    string
		Total    int64
		Errors   int64
		AvgMs    float64
		AvgTps   float64
	}
	// 「失败」与平均延迟都不含客户端主动取消（canceled）：用户点「停止」不代表模型出错，
	// 被截断的耗时也不该参与平均。
	if err := s.store.DB.Table("request_log r").
		Select(`r.provider, r.model,
			COUNT(*) AS total,
			SUM(CASE WHEN r.status <> 'success' AND r.status <> 'canceled' THEN 1 ELSE 0 END) AS errors,
			AVG(CASE WHEN r.status <> 'canceled' THEN r.total_ms ELSE NULL END) AS avg_ms,
			AVG(CASE WHEN r.tps > 0 THEN r.tps ELSE NULL END) AS avg_tps`).
		Where("r.vk_id = ? AND r.status <> 'pending' AND r.created_at >= ?", vk.ID, time.Now().AddDate(0, 0, -30).Unix()).
		Group("r.provider, r.model").
		Scan(&usageRows).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	for _, row := range usageRows {
		usageByPM[row.Provider+"/"+row.Model] = &portalUsage{
			Total: row.Total, Errors: row.Errors, AvgLatencyMs: row.AvgMs, AvgTps: row.AvgTps,
		}
	}

	// 状态与管理台健康检查同一份快照：绑定密钥全部永久禁用才是 disabled，
	// 全部冷却中才是 cooldown，有任一可用密钥就是 active。门户只认这三态。
	health, err := s.store.LoadModelHealth()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	statusOf := func(modelID int64) string {
		status, _, _, _, _, _ := health.StatusOf(modelID)
		return portalModelStatus(status)
	}

	result := make([]portalRouteResp, 0, len(routes))
	for _, rt := range routes {
		if restricted && !scope[rt.ID] {
			continue
		}
		out := portalRouteResp{ID: rt.ID, Name: rt.Name, Endpoint: rt.Endpoint, Remark: rt.Remark}
		if rt.FallbackModelID > 0 {
			if m, ok := modelByID[rt.FallbackModelID]; ok {
				out.FallbackModelName = m.Name
			}
		}
		for _, t := range rt.Targets {
			m, ok := modelByID[t.ModelID]
			if !ok {
				continue
			}
			out.Targets = append(out.Targets, portalTargetResp{
				ModelName:     m.Name,
				ProviderName:  providerName[m.ProviderID],
				Weight:        t.Weight,
				Type:          m.Type,
				BillingMode:   m.BillingMode,
				InputPrice:    m.InputPrice,
				CachedPrice:   m.CachedPrice,
				OutputPrice:   m.OutputPrice,
				PerCallPrice:  m.PerCallPrice,
				PriceCurrency: m.PriceCurrency,
				Usage:         usageByPM[providerName[m.ProviderID]+"/"+m.Name],
				Status:        statusOf(m.ID),
			})
		}
		for _, mt := range rt.McpTargets {
			all, names := store.ParseExposedTools(mt.ExposedToolsJSON)
			tools := portalMcpTools(syncedTools[mt.MCPBackendID], all, names)
			if all {
				out.ExposedAll = true
			}
			for _, tool := range tools {
				if slices.ContainsFunc(out.McpTools, func(have portalMcpToolResp) bool { return have.Name == tool.Name }) {
					continue
				}
				out.McpTools = append(out.McpTools, tool)
			}
		}
		if out.Targets == nil {
			out.Targets = []portalTargetResp{}
		}
		result = append(result, out)
	}

	// 直达模型只对不限路由的密钥可用（见 allowedRouteScope 注释），因此受限时不列出。
	direct := make([]portalDirectResp, 0, len(models))
	if !restricted {
		for _, m := range models {
			direct = append(direct, portalDirectResp{
				ID:            providerName[m.ProviderID] + "/" + m.Name,
				ProviderName:  providerName[m.ProviderID],
				ModelName:     m.Name,
				Type:          m.Type,
				BillingMode:   m.BillingMode,
				InputPrice:    m.InputPrice,
				CachedPrice:   m.CachedPrice,
				OutputPrice:   m.OutputPrice,
				PerCallPrice:  m.PerCallPrice,
				PriceCurrency: m.PriceCurrency,
				Usage:         usageByPM[providerName[m.ProviderID]+"/"+m.Name],
				Status:        statusOf(m.ID),
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"routes":     result,
		"direct":     direct,
		"restricted": restricted,
	})
}

// portalModelStatus 把 store.ModelHealth 的派生态收成门户对外的三态。
// active 原样；cooldown 原样；no_key（未绑定 / 无活跃密钥）与其余一律 disabled——
// 调用方只需要知道「现在能不能用」，内部原因不外发。
func portalModelStatus(status string) string {
	switch status {
	case "active", "cooldown":
		return status
	default:
		return "disabled"
	}
}

// portalSafeDims 门户允许的分组维度。刻意不含 key（会暴露上游密钥身份）与 virtual_key
// （门户只可能看到自己一个密钥，分组无意义）。
var portalSafeDims = map[string]bool{"model": true, "route": true, "provider": true, "status": true}

// portalStatsOverview 该密钥的用量总览。
func (s *Server) portalStatsOverview(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	from, to := parseTimeRange(r)
	s.writeStatsOverview(w, from, to, statsFilter{vkID: vk.ID})
}

// portalStatsTimeseries 该密钥的分桶趋势。
func (s *Server) portalStatsTimeseries(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	bucket := int64(3600)
	if v := r.URL.Query().Get("bucket"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			bucket = int64(d.Seconds())
		}
	}
	from, to := parseTimeRange(r)
	s.writeStatsTimeseries(w, bucket, from, to, statsFilter{vkID: vk.ID})
}

// portalStatsBreakdown 该密钥的维度分布。
func (s *Server) portalStatsBreakdown(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	dim := r.URL.Query().Get("dim")
	if !portalSafeDims[dim] {
		writeErr(w, http.StatusBadRequest, "bad_request", "dim must be one of model|route|provider|status")
		return
	}
	from, to := parseTimeRange(r)
	s.writeStatsBreakdown(w, dim, from, to, statsFilter{vkID: vk.ID})
}

// portalLogItem 门户日志投影：只给该密钥自己请求的元数据与用量，不含上游密钥身份
// （key_id / key_name / key_value_masked）与 vk_name。error_body 保留——调用方在失败
// 响应里本来就能直接看到上游报错。
type portalLogItem struct {
	ID               int64   `json:"id"`
	CreatedAt        int64   `json:"created_at"`
	Status           string  `json:"status"`
	Endpoint         string  `json:"endpoint"`
	Route            string  `json:"route"`
	Provider         string  `json:"provider"`
	Model            string  `json:"model"`
	RequestID        string  `json:"request_id"`
	ErrorCode        string  `json:"error_code"`
	IsStream         bool    `json:"is_stream"`
	IsFallback       bool    `json:"is_fallback"`
	Retries          int     `json:"retries"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	TTFTMs           int64   `json:"ttft_ms"`
	TotalMs          int64   `json:"total_ms"`
	Tps              float64 `json:"tps"`
	Cost             float64 `json:"cost"`
	ErrorBody        string  `json:"error_body,omitempty"`
}

// portalLogs 该密钥自己的请求日志（只读）。vk_id 由鉴权上下文强制注入，不接受查询串覆盖。
func (s *Server) portalLogs(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	conds := []string{"r.vk_id = ?", "r.status <> 'pending'"}
	args := []any{vk.ID}
	if v := q.Get("status"); v != "" {
		conds = append(conds, "r.status = ?")
		args = append(args, v)
	}
	// route 是调用方传入的 model 字段：逻辑路由名，或 provider/model 直达 id。
	if v := q.Get("route"); v != "" {
		conds = append(conds, "r.route = ?")
		args = append(args, v)
	}
	if v := q.Get("provider"); v != "" {
		conds = append(conds, "r.provider = ?")
		args = append(args, v)
	}
	if v := q.Get("model"); v != "" {
		conds = append(conds, "r.model = ?")
		args = append(args, v)
	}
	from, to := parseTimeRange(r)
	conds = append(conds, "r.created_at BETWEEN ? AND ?")
	args = append(args, from, to)
	where := strings.Join(conds, " AND ")

	var total int64
	if err := s.store.DB.Table("request_log r").Where(where, args...).Count(&total).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	page, size := 1, 50
	if v, err := strconv.Atoi(q.Get("page")); err == nil && v > 0 {
		page = v
	}
	if v, err := strconv.Atoi(q.Get("size")); err == nil && v > 0 && v <= 200 {
		size = v
	}
	pageSize, offset := size, (page-1)*size

	var rows []portalLogItem
	if err := s.store.DB.Table("request_log r").
		Select(`r.id, r.created_at, r.status, r.endpoint, r.route, r.provider, r.model,
			r.request_id, r.error_code, r.is_stream, r.is_fallback, r.retries,
			r.prompt_tokens, r.completion_tokens, r.cached_tokens, r.ttft_ms, r.total_ms, r.tps,
			r.cost, r.error_body`).
		Where(where, args...).Order("r.id DESC").Limit(pageSize).Offset(offset).Find(&rows).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if rows == nil {
		rows = []portalLogItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "items": rows})
}

// portalLogFilters 该密钥日志里出现过的路由与提供商，供日志页下拉。
// 只扫自己的行，不读当前配置：路由改名或模型下线后，历史日志仍要能按原值筛出来。
// 直达请求的 route 就是 provider/model，与逻辑路由名混在同一列，下拉里不拆开。
func (s *Server) portalLogFilters(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	distinct := func(col string) ([]string, error) {
		var rows []string
		err := s.store.DB.Table("request_log").
			Where("vk_id = ? AND status <> 'pending' AND "+col+" <> ''", vk.ID).
			Distinct().
			Order(col).
			Pluck(col, &rows).Error
		if rows == nil {
			rows = []string{}
		}
		return rows, err
	}
	routes, err := distinct("route")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	providers, err := distinct("provider")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"routes": routes, "providers": providers})
}
