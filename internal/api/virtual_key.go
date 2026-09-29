package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
	"github.com/go-chi/chi/v5"
)

// VirtualKeyHandler 虚拟密钥管理接口。
type VirtualKeyHandler struct {
	db *store.Store
	// warnPct 返回全局预警阈值，用于推导未覆盖阈值的密钥的告警档位。
	warnPct func() int
}

// NewVirtualKeyHandler 构造虚拟密钥管理接口。warnPct 可为 nil（测试场景），
// 此时按 store.DefaultWarnPct 推导。
func NewVirtualKeyHandler(db *store.Store, warnPct func() int) *VirtualKeyHandler {
	if warnPct == nil {
		warnPct = func() int { return store.DefaultWarnPct }
	}
	return &VirtualKeyHandler{db: db, warnPct: warnPct}
}

// CreateVirtualKeyRequest 创建虚拟 key 请求体。
type CreateVirtualKeyRequest struct {
	Name             string   `json:"name"`
	RPHLimit         int64    `json:"rph_limit"`         // 每小时请求数，0=不限制
	ConcurrencyLimit int64    `json:"concurrency_limit"` // 同时在飞的请求数，0=不限制
	DailyBudget      float64  `json:"daily_budget"`      // 日限额（美元），0=不限制
	MonthlyBudget    float64  `json:"monthly_budget"`    // 月限额（美元），0=不限制
	AllowedRoutes    []string `json:"allowed_routes"`
	WarnThresholdPct int      `json:"warn_threshold_pct"` // 0=继承全局阈值
}

// VirtualKeyResponse 虚拟 key 响应体（包含明文 key_value）。
type VirtualKeyResponse struct {
	ID               int64   `json:"id"`
	KeyValue         string  `json:"key_value"` // 只在创建时返回完整值
	Name             string  `json:"name"`
	Status           string  `json:"status"`
	RPHLimit         int64   `json:"rph_limit"`
	ConcurrencyLimit int64   `json:"concurrency_limit"`
	DailyBudget      float64 `json:"daily_budget"`
	DailyUsed        float64 `json:"daily_used"`
	MonthlyBudget    float64 `json:"monthly_budget"`
	MonthlyUsed      float64 `json:"monthly_used"`
	// AlertWindow 当前告警档位来自哪个窗口："" 未触发 / "day" / "month"。
	AlertWindow   string   `json:"alert_window"`
	AllowedRoutes []string `json:"allowed_routes"`
	TotalRequests int64    `json:"total_requests"`
	LastUsedAt    int64    `json:"last_used_at"`
	CreatedAt     int64    `json:"created_at"`
	UpdatedAt     int64    `json:"updated_at"`

	// 软配额告警。AlertLevel 是按当前用量实时推导的档位（展示用）；
	// NotifiedLevel 是已通知到的最高档位（抑制重复通知用）。两者可以不一致：
	// 例如已发过超限通知后用户提额，AlertLevel 立刻回到 0，而 NotifiedLevel 由
	// UpdateVirtualKey 在写路径上归零。
	WarnThresholdPct int `json:"warn_threshold_pct"`
	EffectiveWarnPct int `json:"effective_warn_pct"`
	NotifiedLevel    int `json:"notified_level"`
	AlertLevel       int `json:"alert_level"`

	// AllowedRoutesInvalid 表示库里的 allowed_routes 无法解析。此时响应不能把空白的
	// AllowedRoutes 当成「不限路由」——/v1 上 CheckVKRouteAccess 解析失败是直接拒绝该密钥
	// 的全部逻辑路由，显示成「全部路由」正好说反了。前端据此显式提示配置异常。
	AllowedRoutesInvalid bool `json:"allowed_routes_invalid,omitempty"`
}

// maskVKValue 密钥值脱敏。短密钥不能走「截断加省略号」——值本身不足截断长度时会原样输出，
// 脱敏就失效了；不足 13 位一律全遮，不做长度泄漏之外的任何揭示。
func maskVKValue(v string) string {
	if v == "" {
		return ""
	}
	if len(v) > 12 {
		return v[:12] + "..."
	}
	return strings.Repeat("*", len(v))
}

// toVKResponse 转换为响应体。API 契约为路由名：DB 存 ID 数组，响应还原为名称
// （已删除的路由 ID 跳过）。
func (h *VirtualKeyHandler) toVKResponse(vk *store.VirtualKey, includeFullKey bool) VirtualKeyResponse {
	var allowed []string
	routesInvalid := false
	if vk.AllowedRoutes != "" && vk.AllowedRoutes != "[]" {
		var ids []int64
		if err := json.Unmarshal([]byte(vk.AllowedRoutes), &ids); err != nil {
			routesInvalid = true
		} else if len(ids) > 0 {
			byID := h.routeNameMap()
			allowed = make([]string, 0, len(ids))
			for _, id := range ids {
				if name, ok := byID[id]; ok {
					allowed = append(allowed, name)
				}
			}
		}
	}

	keyValue := vk.KeyValue
	if !includeFullKey {
		keyValue = maskVKValue(keyValue)
	}

	warnPct := store.EffectiveWarnPct(vk, h.warnPct())

	return VirtualKeyResponse{
		ID:                   vk.ID,
		KeyValue:             keyValue,
		Name:                 vk.Name,
		Status:               vk.Status,
		RPHLimit:             vk.RPHLimit,
		ConcurrencyLimit:     vk.ConcurrencyLimit,
		DailyBudget:          vk.DailyBudgetUSD,
		DailyUsed:            effectiveDailyUsed(vk),
		MonthlyBudget:        vk.MonthlyBudgetUSD,
		MonthlyUsed:          effectiveMonthlyUsed(vk),
		AllowedRoutes:        allowed,
		AllowedRoutesInvalid: routesInvalid,
		TotalRequests:        vk.TotalRequests,
		LastUsedAt:           vk.LastUsedAt,
		CreatedAt:            vk.CreatedAt,
		UpdatedAt:            vk.UpdatedAt,
		WarnThresholdPct:     vk.WarnThresholdPct,
		EffectiveWarnPct:     warnPct,
		NotifiedLevel:        vk.NotifiedLevel,
		AlertLevel:           store.AlertLevelOf(displayVK(vk), warnPct),
		AlertWindow:          alertWindowOf(vk, warnPct),
	}
}

// displayVK 把过期窗口的已用金额视为 0 后再派生档位。
// 窗口在下次请求或结算时才落库清零，列表展示不能拿昨天的用量说「今天已超限」。
func displayVK(vk *store.VirtualKey) *store.VirtualKey {
	cp := *vk
	cp.DailyUsedUSD = effectiveDailyUsed(vk)
	cp.MonthlyUsedUSD = effectiveMonthlyUsed(vk)
	return &cp
}

func effectiveDailyUsed(vk *store.VirtualKey) float64 {
	if vk.DailyWindow != 0 && vk.DailyWindow != store.DayKey(time.Now().Unix()) {
		return 0
	}
	return vk.DailyUsedUSD
}

func effectiveMonthlyUsed(vk *store.VirtualKey) float64 {
	if vk.MonthlyWindow != 0 && vk.MonthlyWindow != store.MonthKey(time.Now()) {
		return 0
	}
	return vk.MonthlyUsedUSD
}

func alertWindowOf(vk *store.VirtualKey, warnPct int) string {
	window, _, _ := store.AlertWindow(displayVK(vk), warnPct)
	return window
}

// validateWarnThresholdPct 校验每密钥预警阈值：0=继承全局；否则须落在 [1,99]。
// 100 不允许——那是「用满额度」，档位判定用的是 used>=total，不由阈值表达。
func validateWarnThresholdPct(pct int) error {
	if pct < 0 || pct > 99 {
		return fmt.Errorf("warn_threshold_pct must be 0 (inherit) or between 1 and 99")
	}
	return nil
}

// validateBudget 校验日限额或月限额：0=该窗口不限额；负数会让硬限（CheckVKBudget 的
// used >= limit）恒成立——该密钥的每个请求都 402，而告警侧却因 limit<=0 判为「无限制」
// 永远不提醒，两边结论相反且都无提示。NaN/Inf 同样拒绝，它们写进库后比较全为假值行为。
func validateBudget(name string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("%s must be a finite number", name)
	}
	if v < 0 {
		return fmt.Errorf("%s must be >= 0 (0 means unlimited)", name)
	}
	return nil
}

// validateCountLimit 校验每小时请求数与并发上限：0=不限制，负数没有意义。
func validateCountLimit(name string, v int64) error {
	if v < 0 {
		return fmt.Errorf("%s must be >= 0 (0 means unlimited)", name)
	}
	return nil
}

// routeNameMap 路由 ID → 名称映射；读取失败返回空映射（allowed_routes 显示为空）。
func (h *VirtualKeyHandler) routeNameMap() map[int64]string {
	var routes []store.Route
	if err := h.db.DB.Find(&routes).Error; err != nil {
		return map[int64]string{}
	}
	m := make(map[int64]string, len(routes))
	for _, rt := range routes {
		m[rt.ID] = rt.Name
	}
	return m
}

// resolveRouteNames 把路由名解析为 ID；未知名报错。DB 中 allowed_routes 统一存 ID 数组。
func (h *VirtualKeyHandler) resolveRouteNames(names []string) ([]int64, error) {
	var routes []store.Route
	if err := h.db.DB.Find(&routes).Error; err != nil {
		return nil, err
	}
	byName := make(map[string]int64, len(routes))
	for _, rt := range routes {
		byName[rt.Name] = rt.ID
	}
	ids := make([]int64, 0, len(names))
	for _, n := range names {
		id, ok := byName[n]
		if !ok {
			return nil, fmt.Errorf("unknown route '%s'", n)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// Create 创建虚拟 key。
func (h *VirtualKeyHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req CreateVirtualKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid_json", err.Error())
		return
	}

	if req.Name == "" {
		writeErr(w, 400, "invalid_request", "name is required")
		return
	}
	if err := validateWarnThresholdPct(req.WarnThresholdPct); err != nil {
		writeErr(w, 400, "invalid_request", err.Error())
		return
	}
	if err := validateBudget("daily_budget", req.DailyBudget); err != nil {
		writeErr(w, 400, "invalid_request", err.Error())
		return
	}
	if err := validateBudget("monthly_budget", req.MonthlyBudget); err != nil {
		writeErr(w, 400, "invalid_request", err.Error())
		return
	}
	if err := validateCountLimit("rph_limit", req.RPHLimit); err != nil {
		writeErr(w, 400, "invalid_request", err.Error())
		return
	}
	if err := validateCountLimit("concurrency_limit", req.ConcurrencyLimit); err != nil {
		writeErr(w, 400, "invalid_request", err.Error())
		return
	}

	allowedRoutesJSON := "[]"
	if len(req.AllowedRoutes) > 0 {
		ids, err := h.resolveRouteNames(req.AllowedRoutes)
		if err != nil {
			writeErr(w, 400, "unknown_route", err.Error())
			return
		}
		b, _ := json.Marshal(ids)
		allowedRoutesJSON = string(b)
	}

	vk := &store.VirtualKey{
		Name:             req.Name,
		Status:           "active",
		RPHLimit:         req.RPHLimit,
		ConcurrencyLimit: req.ConcurrencyLimit,
		DailyBudgetUSD:   req.DailyBudget,
		MonthlyBudgetUSD: req.MonthlyBudget,
		WarnThresholdPct: req.WarnThresholdPct,
		AllowedRoutes:    allowedRoutesJSON,
	}

	if err := h.db.CreateVirtualKey(vk); err != nil {
		writeErr(w, 500, "db_error", err.Error())
		return
	}

	// 创建时返回完整 key_value
	writeJSON(w, 200, h.toVKResponse(vk, true))
}

// List 列出所有虚拟 key。
func (h *VirtualKeyHandler) List(w http.ResponseWriter, r *http.Request) {
	vks, err := h.db.ListVirtualKeys()
	if err != nil {
		writeErr(w, 500, "db_error", err.Error())
		return
	}

	resp := make([]VirtualKeyResponse, len(vks))
	for i, vk := range vks {
		resp[i] = h.toVKResponse(&vk, false) // 列表不返回完整 key
	}
	writeJSON(w, 200, resp)
}

// Get 获取单个虚拟 key。
func (h *VirtualKeyHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "invalid_id", "id must be a positive integer")
		return
	}

	vk, err := h.db.GetVirtualKey(id)
	if err != nil {
		writeErr(w, 404, "not_found", "virtual key not found")
		return
	}

	writeJSON(w, 200, h.toVKResponse(vk, false))
}

// UpdateVirtualKeyRequest 更新虚拟 key 请求体。
type UpdateVirtualKeyRequest struct {
	Name             *string   `json:"name"`
	Status           *string   `json:"status"`
	RPHLimit         *int64    `json:"rph_limit"`
	ConcurrencyLimit *int64    `json:"concurrency_limit"`
	DailyBudget      *float64  `json:"daily_budget"`
	MonthlyBudget    *float64  `json:"monthly_budget"`
	AllowedRoutes    *[]string `json:"allowed_routes"`
	WarnThresholdPct *int      `json:"warn_threshold_pct"`
}

func (h *VirtualKeyHandler) Update(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "invalid_id", "id must be a positive integer")
		return
	}

	vk, err := h.db.GetVirtualKey(id)
	if err != nil {
		writeErr(w, 404, "not_found", "virtual key not found")
		return
	}

	var req UpdateVirtualKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid_json", err.Error())
		return
	}

	if req.Name != nil {
		vk.Name = *req.Name
	}
	if req.Status != nil {
		vk.Status = *req.Status
	}
	if req.RPHLimit != nil {
		if err := validateCountLimit("rph_limit", *req.RPHLimit); err != nil {
			writeErr(w, 400, "invalid_request", err.Error())
			return
		}
		vk.RPHLimit = *req.RPHLimit
	}
	if req.ConcurrencyLimit != nil {
		if err := validateCountLimit("concurrency_limit", *req.ConcurrencyLimit); err != nil {
			writeErr(w, 400, "invalid_request", err.Error())
			return
		}
		vk.ConcurrencyLimit = *req.ConcurrencyLimit
	}
	if req.DailyBudget != nil {
		if err := validateBudget("daily_budget", *req.DailyBudget); err != nil {
			writeErr(w, 400, "invalid_request", err.Error())
			return
		}
		vk.DailyBudgetUSD = *req.DailyBudget
	}
	if req.MonthlyBudget != nil {
		if err := validateBudget("monthly_budget", *req.MonthlyBudget); err != nil {
			writeErr(w, 400, "invalid_request", err.Error())
			return
		}
		vk.MonthlyBudgetUSD = *req.MonthlyBudget
	}
	if req.WarnThresholdPct != nil {
		if err := validateWarnThresholdPct(*req.WarnThresholdPct); err != nil {
			writeErr(w, 400, "invalid_request", err.Error())
			return
		}
		vk.WarnThresholdPct = *req.WarnThresholdPct
	}
	if req.AllowedRoutes != nil {
		ids, err := h.resolveRouteNames(*req.AllowedRoutes)
		if err != nil {
			writeErr(w, 400, "unknown_route", err.Error())
			return
		}
		b, _ := json.Marshal(ids)
		vk.AllowedRoutes = string(b)
	}

	if err := h.db.UpdateVirtualKey(vk); err != nil {
		writeErr(w, 500, "db_error", err.Error())
		return
	}

	// 回读后再响应：改配额/阈值时 UpdateVirtualKey 会顺带把告警档位归零，
	// 内存里的 vk 是归零之前的快照，直接拿它响应会报出已被清除的 notified_level。
	fresh, err := h.db.GetVirtualKey(vk.ID)
	if err != nil {
		writeErr(w, 500, "db_error", err.Error())
		return
	}
	writeJSON(w, 200, h.toVKResponse(fresh, false))
}
func (h *VirtualKeyHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "invalid_id", "id must be a positive integer")
		return
	}

	if err := h.db.DeleteVirtualKey(id); err != nil {
		writeErr(w, 500, "db_error", err.Error())
		return
	}

	writeJSON(w, 200, map[string]string{"status": "deleted"})
}

// ResetBudget 手动重置虚拟 key 配额。
func (h *VirtualKeyHandler) ResetBudget(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "invalid_id", "id must be a positive integer")
		return
	}

	if _, err := h.db.GetVirtualKey(id); err != nil {
		writeErr(w, 404, "not_found", "virtual key not found")
		return
	}

	if err := h.db.ResetVirtualKeyBudget(id); err != nil {
		writeErr(w, 500, "db_error", err.Error())
		return
	}

	vk, err := h.db.GetVirtualKey(id)
	if err != nil {
		writeErr(w, 500, "db_error", err.Error())
		return
	}

	writeJSON(w, 200, h.toVKResponse(vk, false))
}

// spendResponse 一把密钥的金额历史。Points 按 period 升序，缺数据的窗口由前端补 0。
type spendResponse struct {
	Bucket string               `json:"bucket"` // day | month
	Points []store.VKSpendPoint `json:"points"`
}

// Spend 一把密钥的金额历史：默认近 30 个自然日，bucket=month 时近 12 个自然月。
// 口径与结算一致（成功且非估算），只服务这一把密钥。
func (h *VirtualKeyHandler) Spend(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "invalid_id", "id must be a positive integer")
		return
	}
	if _, err := h.db.GetVirtualKey(id); err != nil {
		writeErr(w, 404, "not_found", "virtual key not found")
		return
	}
	resp, err := spendFor(h.db, id, r.URL.Query().Get("bucket"))
	if err != nil {
		writeErr(w, 500, "db_error", err.Error())
		return
	}
	writeJSON(w, 200, resp)
}

// spendFor 计算一把密钥的金额历史窗口。bucket 非 month 一律按日。
// 查询失败时返回错误：金额历史是只读展示，静默成空图会让「没花过钱」和「查不出来」无法区分。
func spendFor(db *store.Store, vkID int64, bucket string) (spendResponse, error) {
	now := time.Now()
	monthly := bucket == "month"
	var from time.Time
	label := "day"
	if monthly {
		label = "month"
		from = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local).AddDate(0, -11, 0)
	} else {
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
		from = start.AddDate(0, 0, -29)
	}
	points, err := db.VKSpend(vkID, monthly, from.Unix(), now.Unix())
	if err != nil {
		return spendResponse{}, err
	}
	if points == nil {
		points = []store.VKSpendPoint{}
	}
	return spendResponse{Bucket: label, Points: points}, nil
}

// RevealKey 查看完整密钥（仅用于需要时查看）。
func (h *VirtualKeyHandler) RevealKey(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "invalid_id", "id must be a positive integer")
		return
	}

	vk, err := h.db.GetVirtualKey(id)
	if err != nil {
		writeErr(w, 404, "not_found", "virtual key not found")
		return
	}

	writeJSON(w, 200, map[string]string{"key_value": vk.KeyValue})
}
