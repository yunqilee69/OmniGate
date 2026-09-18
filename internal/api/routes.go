package api

import (
	"errors"
	"net/http"
	"strings"

	"gorm.io/gorm"

	"github.com/cloudomni/omnigate/internal/store"
)

// routeTargetResp 路由目标的对外展示（带模型与提供商名称，供 UI 直接渲染）。
type routeTargetResp struct {
	ID           int64  `json:"id"`
	ModelID      int64  `json:"model_id"`
	ModelName    string `json:"model_name"`
	ProviderID   int64  `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	Weight       int    `json:"weight"`
}

// routeMcpTargetResp MCP 后端目标的对外展示。
type routeMcpTargetResp struct {
	ID           int64    `json:"id"`
	MCPBackendID int64    `json:"mcp_backend_id"`
	BackendName  string   `json:"backend_name"`
	TargetURL    string   `json:"target_url"`
	Status       string   `json:"status"`
	ExposedTools []string `json:"exposed_tools"`
	ExposedAll   bool     `json:"exposed_all"`
}

// routeResp 内嵌 store.Route；外层 Targets/McpTargets 字段遮蔽内层同名 json 键，输出富化后的目标。
type routeResp struct {
	store.Route
	Targets    []routeTargetResp    `json:"targets"`
	McpTargets []routeMcpTargetResp `json:"mcp_targets"`
}

type routeTargetReq struct {
	ModelID int64 `json:"model_id"`
	Weight  int   `json:"weight"`
}

type routeMcpTargetReq struct {
	MCPBackendID int64     `json:"mcp_backend_id"`
	ExposedTools *[]string `json:"exposed_tools"`
}

type routeCreateReq struct {
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	// FallbackModelID 路由级兜底模型（0=不兜底）；协议/类型必须匹配 Endpoint。
	FallbackModelID *int64              `json:"fallback_model_id"`
	Remark          string              `json:"remark"`
	Targets         []routeTargetReq    `json:"targets"`
	McpTargets      []routeMcpTargetReq `json:"mcp_targets"`
}

func (s *Server) enrichTargets(targets []store.RouteTarget) []routeTargetResp {
	var models []store.Model
	_ = s.store.DB.Find(&models).Error
	var providers []store.Provider
	_ = s.store.DB.Find(&providers).Error
	mInfo := map[int64]store.Model{}
	for _, m := range models {
		mInfo[m.ID] = m
	}
	pInfo := map[int64]store.Provider{}
	for _, p := range providers {
		pInfo[p.ID] = p
	}
	out := make([]routeTargetResp, 0, len(targets))
	for _, t := range targets {
		tr := routeTargetResp{ID: t.ID, ModelID: t.ModelID, Weight: t.Weight}
		if m, ok := mInfo[t.ModelID]; ok {
			tr.ModelName = m.Name
			tr.ProviderID = m.ProviderID
			if p, ok2 := pInfo[m.ProviderID]; ok2 {
				tr.ProviderName = p.Name
			}
		}
		out = append(out, tr)
	}
	return out
}

func (s *Server) enrichMcpTargets(targets []store.RouteMcpTarget) []routeMcpTargetResp {
	var backends []store.MCPBackend
	_ = s.store.DB.Find(&backends).Error
	bInfo := map[int64]store.MCPBackend{}
	for _, b := range backends {
		bInfo[b.ID] = b
	}
	out := make([]routeMcpTargetResp, 0, len(targets))
	for _, t := range targets {
		all, names := store.ParseExposedTools(t.ExposedToolsJSON)
		if names == nil {
			names = []string{}
		}
		tr := routeMcpTargetResp{
			ID: t.ID, MCPBackendID: t.MCPBackendID,
			ExposedTools: names, ExposedAll: all,
		}
		if b, ok := bInfo[t.MCPBackendID]; ok {
			tr.BackendName = b.Name
			tr.TargetURL = b.TargetURL
			tr.Status = b.Status
		}
		out = append(out, tr)
	}
	return out
}

func (s *Server) listRoutes(w http.ResponseWriter, _ *http.Request) {
	var routes []store.Route
	if err := s.store.DB.Preload("Targets").Preload("McpTargets").Order("id").Find(&routes).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	out := make([]routeResp, 0, len(routes))
	for _, rt := range routes {
		out = append(out, routeResp{
			Route:      rt,
			Targets:    s.enrichTargets(rt.Targets),
			McpTargets: s.enrichMcpTargets(rt.McpTargets),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// validateTargets 校验目标模型存在、权重合法、无重复模型、协议匹配endpoint。
func (s *Server) validateTargets(endpoint string, targets []routeTargetReq) (bool, string) {
	seen := map[int64]bool{}
	var ids []int64
	for i := range targets {
		t := &targets[i]
		if t.ModelID <= 0 {
			return false, "target model_id must be positive"
		}
		if seen[t.ModelID] {
			return false, "duplicate model in targets"
		}
		seen[t.ModelID] = true
		if t.Weight <= 0 {
			t.Weight = 1
		}
		ids = append(ids, t.ModelID)
	}
	if len(ids) == 0 {
		return true, ""
	}
	var models []store.Model
	if err := s.store.DB.Where("id IN ?", ids).Find(&models).Error; err != nil {
		return false, err.Error()
	}
	if len(models) != len(ids) {
		return false, "部分目标模型不存在"
	}

	expectedProtocol := endpointToProtocol(endpoint)
	for _, m := range models {
		if m.Protocol != expectedProtocol {
			return false, "模型 '" + m.Name + "' 使用协议 '" + m.Protocol + "'，但路由端点 '" + endpoint + "' 需要协议 '" + expectedProtocol + "'"
		}
	}
	return true, ""
}

// validateFallbackModel 校验路由级兜底模型：nil/0 通过（不兜底），否则必须存在且
// 协议/类型匹配端点（口径与 validateTargets 相同）。mcp 端点不支持兜底。
func (s *Server) validateFallbackModel(endpoint string, id *int64) (bool, string) {
	if id == nil || *id == 0 {
		return true, ""
	}
	if *id < 0 {
		return false, "fallback_model_id must be >= 0"
	}
	var m store.Model
	if err := s.store.DB.First(&m, *id).Error; err != nil {
		return false, "兜底模型不存在"
	}
	if endpoint == "mcp" {
		return false, "mcp 路由不支持兜底模型"
	}
	expectedProtocol := endpointToProtocol(endpoint)
	if m.Protocol != expectedProtocol {
		return false, "兜底模型 '" + m.Name + "' 使用协议 '" + m.Protocol + "'，但路由端点 '" + endpoint + "' 需要协议 '" + expectedProtocol + "'"
	}
	var wantType string
	switch endpoint {
	case "embedding":
		wantType = "embedding"
	case "rerank":
		wantType = "rerank"
	case "image":
		wantType = "image"
	case "tts":
		wantType = "tts"
	case "stt":
		wantType = "stt"
	case "video":
		wantType = "video"
	default:
		wantType = "chat"
	}
	if (m.Type == "" && wantType != "chat") || (m.Type != "" && m.Type != wantType) {
		return false, "兜底模型 '" + m.Name + "' 类型为 '" + m.Type + "'，但路由端点 '" + endpoint + "' 需要类型 '" + wantType + "'"
	}
	return true, ""
}

// validateMcpTargets 校验 MCP 后端存在、无重复后端；白名单工具名必须属于该后端已缓存工具。
func (s *Server) validateMcpTargets(targets []routeMcpTargetReq) (bool, string) {
	if len(targets) == 0 {
		return false, "mcp endpoint requires at least one mcp backend"
	}
	seen := map[int64]bool{}
	var ids []int64
	for i := range targets {
		t := &targets[i]
		if t.MCPBackendID <= 0 {
			return false, "mcp_backend_id must be positive"
		}
		if seen[t.MCPBackendID] {
			return false, "duplicate mcp backend in targets"
		}
		seen[t.MCPBackendID] = true
		ids = append(ids, t.MCPBackendID)
		if t.ExposedTools != nil {
			names, err := store.NormalizeExposedToolNames(*t.ExposedTools)
			if err != nil {
				return false, err.Error()
			}
			t.ExposedTools = &names
		}
	}
	var backends []store.MCPBackend
	if err := s.store.DB.Where("id IN ?", ids).Find(&backends).Error; err != nil {
		return false, err.Error()
	}
	if len(backends) != len(ids) {
		return false, "部分 MCP 后端不存在"
	}
	byID := map[int64]store.MCPBackend{}
	for _, b := range backends {
		byID[b.ID] = b
	}
	for _, t := range targets {
		if t.ExposedTools == nil {
			continue
		}
		known := decodeMCPTools(byID[t.MCPBackendID].ToolsJSON)
		if len(known) == 0 {
			continue
		}
		have := map[string]bool{}
		for _, tool := range known {
			have[tool.Name] = true
		}
		for _, name := range *t.ExposedTools {
			if !have[name] {
				return false, "MCP '" + byID[t.MCPBackendID].Name + "' 没有工具 '" + name + "'"
			}
		}
	}
	return true, ""
}

func encodeExposedFromReq(names *[]string) string {
	if names == nil {
		return ""
	}
	return store.EncodeExposedTools(*names)
}

func endpointToProtocol(endpoint string) string {
	switch endpoint {
	case "messages":
		return "messages"
	case "responses":
		return "responses"
	case "mcp":
		return "mcp"
	default:
		return "completions"
	}
}

func (s *Server) createRoute(w http.ResponseWriter, r *http.Request) {
	var req routeCreateReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name is required")
		return
	}
	req.Endpoint = strings.TrimSpace(req.Endpoint)
	if req.Endpoint == "" {
		req.Endpoint = "completions"
	}
	if req.Endpoint != "completions" && req.Endpoint != "messages" && req.Endpoint != "responses" && req.Endpoint != "embedding" && req.Endpoint != "rerank" && req.Endpoint != "image" && req.Endpoint != "tts" && req.Endpoint != "stt" && req.Endpoint != "video" && req.Endpoint != "mcp" {
		writeErr(w, http.StatusBadRequest, "bad_request", "endpoint must be one of: completions, messages, responses, embedding, rerank, image, tts, stt, video, mcp")
		return
	}
	if ok, msg := s.validateFallbackModel(req.Endpoint, req.FallbackModelID); !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", msg)
		return
	}
	// MCP 路由使用 mcp_targets，其他端点使用 targets
	if req.Endpoint == "mcp" {
		if ok, msg := s.validateMcpTargets(req.McpTargets); !ok {
			writeErr(w, http.StatusBadRequest, "bad_request", msg)
			return
		}
	} else {
		if ok, msg := s.validateTargets(req.Endpoint, req.Targets); !ok {
			writeErr(w, http.StatusBadRequest, "bad_request", msg)
			return
		}
	}

	fallbackID := int64(0)
	if req.FallbackModelID != nil {
		fallbackID = *req.FallbackModelID
	}
	rt := store.Route{Name: req.Name, Endpoint: req.Endpoint, FallbackModelID: fallbackID, Remark: req.Remark}
	err := s.store.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&rt).Error; err != nil {
			return err
		}
		if req.Endpoint == "mcp" {
			for _, t := range req.McpTargets {
				row := store.RouteMcpTarget{
					RouteID: rt.ID, MCPBackendID: t.MCPBackendID,
					ExposedToolsJSON: encodeExposedFromReq(t.ExposedTools),
				}
				if err := tx.Create(&row).Error; err != nil {
					return err
				}
			}
		} else {
			for _, t := range req.Targets {
				if err := tx.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: t.ModelID, Weight: t.Weight}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, http.StatusConflict, "conflict", "route name already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}

	if req.Endpoint == "mcp" {
		var mcpTargets []store.RouteMcpTarget
		_ = s.store.DB.Where("route_id = ?", rt.ID).Order("id").Find(&mcpTargets).Error
		writeJSON(w, http.StatusCreated, routeResp{Route: rt, McpTargets: s.enrichMcpTargets(mcpTargets)})
	} else {
		var targets []store.RouteTarget
		_ = s.store.DB.Where("route_id = ?", rt.ID).Order("id").Find(&targets).Error
		writeJSON(w, http.StatusCreated, routeResp{Route: rt, Targets: s.enrichTargets(targets)})
	}
}

type routeUpdateReq struct {
	Name     *string `json:"name"`
	Endpoint *string `json:"endpoint"`
	// FallbackModelID nil=不修改；显式 0=清除兜底。
	FallbackModelID *int64              `json:"fallback_model_id"`
	Remark          *string             `json:"remark"`
	Targets         []routeTargetReq    `json:"targets"`
	McpTargets      []routeMcpTargetReq `json:"mcp_targets"`
}

func (s *Server) updateRoute(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var req routeUpdateReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var rt store.Route
	if err := s.store.DB.First(&rt, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "route not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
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
	if req.Endpoint != nil {
		v := strings.TrimSpace(*req.Endpoint)
		if v != "completions" && v != "messages" && v != "responses" && v != "embedding" && v != "rerank" && v != "image" && v != "tts" && v != "stt" && v != "video" && v != "mcp" {
			writeErr(w, http.StatusBadRequest, "bad_request", "endpoint must be one of: completions, messages, responses, embedding, rerank, image, tts, stt, video, mcp")
			return
		}
	}
	if req.FallbackModelID != nil {
		simple["fallback_model_id"] = *req.FallbackModelID
	}
	if req.Remark != nil {
		simple["remark"] = *req.Remark
	}
	if len(simple) == 0 && req.Targets == nil && req.McpTargets == nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "no fields to update")
		return
	}

	effectiveEndpoint := rt.Endpoint
	if req.Endpoint != nil {
		effectiveEndpoint = strings.TrimSpace(*req.Endpoint)
	}

	if ok, msg := s.validateFallbackModel(effectiveEndpoint, req.FallbackModelID); !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", msg)
		return
	}
	if effectiveEndpoint == "mcp" {
		if req.McpTargets != nil {
			if ok, msg := s.validateMcpTargets(req.McpTargets); !ok {
				writeErr(w, http.StatusBadRequest, "bad_request", msg)
				return
			}
		}
	} else {
		if req.Targets != nil {
			if ok, msg := s.validateTargets(effectiveEndpoint, req.Targets); !ok {
				writeErr(w, http.StatusBadRequest, "bad_request", msg)
				return
			}
		}
	}

	err := s.store.DB.Transaction(func(tx *gorm.DB) error {
		if len(simple) > 0 {
			if err := tx.Model(&rt).Updates(simple).Error; err != nil {
				return err
			}
		}

		if effectiveEndpoint == "mcp" && req.McpTargets != nil {
			if err := tx.Where("route_id = ?", id).Delete(&store.RouteMcpTarget{}).Error; err != nil {
				return err
			}
			for _, t := range req.McpTargets {
				row := store.RouteMcpTarget{
					RouteID: id, MCPBackendID: t.MCPBackendID,
					ExposedToolsJSON: encodeExposedFromReq(t.ExposedTools),
				}
				if err := tx.Create(&row).Error; err != nil {
					return err
				}
			}
		} else if effectiveEndpoint != "mcp" && req.Targets != nil {
			if err := tx.Where("route_id = ?", id).Delete(&store.RouteTarget{}).Error; err != nil {
				return err
			}
			for _, t := range req.Targets {
				if err := tx.Create(&store.RouteTarget{RouteID: id, ModelID: t.ModelID, Weight: t.Weight}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, http.StatusConflict, "conflict", "route name already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	_ = s.store.DB.Preload("Targets").Preload("McpTargets").First(&rt, id).Error
	writeJSON(w, http.StatusOK, routeResp{
		Route:      rt,
		Targets:    s.enrichTargets(rt.Targets),
		McpTargets: s.enrichMcpTargets(rt.McpTargets),
	})
}

func (s *Server) deleteRoute(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var rt store.Route
	if err := s.store.DB.First(&rt, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "route not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	err := s.store.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("route_id = ?", id).Delete(&store.RouteTarget{}).Error; err != nil {
			return err
		}
		if err := tx.Where("route_id = ?", id).Delete(&store.RouteMcpTarget{}).Error; err != nil {
			return err
		}
		return tx.Delete(&store.Route{}, id).Error
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// v1Models 代理面模型列表：逻辑路由名 + provider/model 直达 id（OpenAI 兼容格式）。
// 与 /v1 其他端点一样经虚拟密钥鉴权（VKAuthMiddleware 挂在 /v1 路由组上）。
func (s *Server) v1Models(w http.ResponseWriter, _ *http.Request) {
	var routes []store.Route
	if err := s.store.DB.Order("id").Find(&routes).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	seen := make(map[string]bool, len(routes))
	data := make([]map[string]string, 0, len(routes))
	for _, rt := range routes {
		data = append(data, map[string]string{"id": rt.Name, "object": "model", "owned_by": "omnigate"})
		seen[rt.Name] = true
	}
	var rows []struct {
		ProviderName string
		ModelName    string
	}
	if err := s.store.DB.Table("model").
		Select("provider.name AS provider_name, model.name AS model_name").
		Joins("JOIN provider ON provider.id = model.provider_id").
		Order("provider.id, model.id").
		Scan(&rows).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	for _, row := range rows {
		id := row.ProviderName + "/" + row.ModelName
		if seen[id] {
			continue
		}
		seen[id] = true
		data = append(data, map[string]string{"id": id, "object": "model", "owned_by": "omnigate"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}
