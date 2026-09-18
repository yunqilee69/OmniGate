package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/cloudomni/omnigate/internal/proxy"
	"github.com/cloudomni/omnigate/internal/store"
)

type mcpBackendCreateReq struct {
	Name      string `json:"name"`
	TargetURL string `json:"target_url"`
	ApiKey    string `json:"api_key"`
	TimeoutMs int    `json:"timeout_ms"`
	Remark    string `json:"remark"`
}

type mcpBackendUpdateReq struct {
	Name      *string `json:"name"`
	TargetURL *string `json:"target_url"`
	ApiKey    *string `json:"api_key"`
	TimeoutMs *int    `json:"timeout_ms"`
	Status    *string `json:"status"`
	Remark    *string `json:"remark"`
}

type mcpBackendProbeReq struct {
	TargetURL string `json:"target_url"`
	ApiKey    string `json:"api_key"`
	TimeoutMs int    `json:"timeout_ms"`
}

type mcpBackendResp struct {
	store.MCPBackend
	Tools     []proxy.Tool `json:"tools"`
	ToolCount int          `json:"tool_count"`
}

func encodeMCPTools(tools []proxy.Tool) string {
	if tools == nil {
		tools = []proxy.Tool{}
	}
	b, err := json.Marshal(tools)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func decodeMCPTools(raw string) []proxy.Tool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []proxy.Tool{}
	}
	var tools []proxy.Tool
	if err := json.Unmarshal([]byte(raw), &tools); err != nil || tools == nil {
		return []proxy.Tool{}
	}
	return tools
}

func mcpBackendToResp(b store.MCPBackend) mcpBackendResp {
	tools := decodeMCPTools(b.ToolsJSON)
	return mcpBackendResp{MCPBackend: b, Tools: tools, ToolCount: len(tools)}
}

func (s *Server) listMcpBackends(w http.ResponseWriter, _ *http.Request) {
	var rows []store.MCPBackend
	if err := s.store.DB.Order("id").Find(&rows).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	out := make([]mcpBackendResp, 0, len(rows))
	for _, b := range rows {
		out = append(out, mcpBackendToResp(b))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getMcpBackend(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var b store.MCPBackend
	if err := s.store.DB.First(&b, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "mcp backend not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mcpBackendToResp(b))
}

func validateMCPBackendName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "name is required"
	}
	if strings.Contains(name, "__") {
		return "name must not contain '__'"
	}
	return ""
}

func requireMCPProbe(r *http.Request, targetURL, apiKey string, timeoutMs int) (proxy.MCPProbeResult, string) {
	result := proxy.ProbeMCPBackend(r.Context(), targetURL, apiKey, timeoutMs)
	if !result.OK {
		msg := result.Error
		if msg == "" {
			msg = "mcp probe failed"
		}
		return result, msg
	}
	return result, ""
}

func applyProbeCache(updates map[string]any, result proxy.MCPProbeResult) {
	updates["tools_json"] = encodeMCPTools(result.Tools)
	updates["tools_synced_at"] = time.Now().Unix()
}

func (s *Server) createMcpBackend(w http.ResponseWriter, r *http.Request) {
	var req mcpBackendCreateReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if msg := validateMCPBackendName(req.Name); msg != "" {
		writeErr(w, http.StatusBadRequest, "bad_request", msg)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.TargetURL = strings.TrimSpace(req.TargetURL)
	if req.TargetURL == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name and target_url are required")
		return
	}
	if req.TimeoutMs <= 0 {
		req.TimeoutMs = 30000
	}
	probed, errMsg := requireMCPProbe(r, req.TargetURL, req.ApiKey, req.TimeoutMs)
	if errMsg != "" {
		writeErr(w, http.StatusBadRequest, "probe_failed", errMsg)
		return
	}
	b := store.MCPBackend{
		Name:          req.Name,
		TargetURL:     req.TargetURL,
		ApiKey:        req.ApiKey,
		TimeoutMs:     req.TimeoutMs,
		Remark:        req.Remark,
		ToolsJSON:     encodeMCPTools(probed.Tools),
		ToolsSyncedAt: time.Now().Unix(),
	}
	if err := s.store.DB.Create(&b).Error; err != nil {
		if isUniqueErr(err) {
			writeErr(w, http.StatusConflict, "conflict", "mcp backend name already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, mcpBackendToResp(b))
}

func (s *Server) updateMcpBackend(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var req mcpBackendUpdateReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var b store.MCPBackend
	if err := s.store.DB.First(&b, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "mcp backend not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	updates := map[string]any{}
	if req.Name != nil {
		if msg := validateMCPBackendName(*req.Name); msg != "" {
			writeErr(w, http.StatusBadRequest, "bad_request", msg)
			return
		}
		updates["name"] = strings.TrimSpace(*req.Name)
	}
	needProbe := false
	targetURL := b.TargetURL
	apiKey := b.ApiKey
	timeoutMs := b.TimeoutMs
	if req.TargetURL != nil {
		v := strings.TrimSpace(*req.TargetURL)
		if v == "" {
			writeErr(w, http.StatusBadRequest, "bad_request", "target_url must not be empty")
			return
		}
		if v != b.TargetURL {
			needProbe = true
		}
		targetURL = v
		updates["target_url"] = v
	}
	if req.ApiKey != nil {
		if *req.ApiKey != b.ApiKey {
			needProbe = true
		}
		apiKey = *req.ApiKey
		updates["api_key"] = *req.ApiKey
	}
	if req.TimeoutMs != nil {
		timeoutMs = *req.TimeoutMs
		updates["timeout_ms"] = *req.TimeoutMs
	}
	if req.Status != nil {
		v := *req.Status
		if v != "active" && v != "disabled" {
			writeErr(w, http.StatusBadRequest, "bad_request", "status must be active or disabled")
			return
		}
		updates["status"] = v
	}
	if req.Remark != nil {
		updates["remark"] = *req.Remark
	}
	if needProbe {
		probed, errMsg := requireMCPProbe(r, targetURL, apiKey, timeoutMs)
		if errMsg != "" {
			writeErr(w, http.StatusBadRequest, "probe_failed", errMsg)
			return
		}
		applyProbeCache(updates, probed)
	}
	if len(updates) == 0 {
		writeJSON(w, http.StatusOK, mcpBackendToResp(b))
		return
	}
	if err := s.store.DB.Model(&b).Updates(updates).Error; err != nil {
		if isUniqueErr(err) {
			writeErr(w, http.StatusConflict, "conflict", "mcp backend name already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	_ = s.store.DB.First(&b, id).Error
	writeJSON(w, http.StatusOK, mcpBackendToResp(b))
}

func (s *Server) deleteMcpBackend(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var count int64
	if err := s.store.DB.Model(&store.RouteMcpTarget{}).Where("mcp_backend_id = ?", id).Count(&count).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if count > 0 {
		writeErr(w, http.StatusConflict, "conflict", "mcp backend is referenced by one or more routes, remove references first")
		return
	}
	if err := s.store.DB.Delete(&store.MCPBackend{}, id).Error; err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) probeMcpBackend(w http.ResponseWriter, r *http.Request) {
	var req mcpBackendProbeReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.TargetURL = strings.TrimSpace(req.TargetURL)
	if req.TargetURL == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "target_url is required")
		return
	}
	writeJSON(w, http.StatusOK, proxy.ProbeMCPBackend(r.Context(), req.TargetURL, req.ApiKey, req.TimeoutMs))
}

func (s *Server) loadMCPBackend(w http.ResponseWriter, r *http.Request) (store.MCPBackend, bool) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return store.MCPBackend{}, false
	}
	var b store.MCPBackend
	if err := s.store.DB.First(&b, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "mcp backend not found")
			return store.MCPBackend{}, false
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return store.MCPBackend{}, false
	}
	return b, true
}

func (s *Server) probeSavedMcpBackend(w http.ResponseWriter, r *http.Request) {
	b, ok := s.loadMCPBackend(w, r)
	if !ok {
		return
	}
	result := proxy.ProbeMCPBackend(r.Context(), b.TargetURL, b.ApiKey, b.TimeoutMs)
	if result.OK {
		_ = s.store.DB.Model(&b).Updates(map[string]any{
			"tools_json":      encodeMCPTools(result.Tools),
			"tools_synced_at": time.Now().Unix(),
		}).Error
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) getMcpBackendTools(w http.ResponseWriter, r *http.Request) {
	b, ok := s.loadMCPBackend(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("refresh") == "1" {
		result := proxy.ProbeMCPBackend(r.Context(), b.TargetURL, b.ApiKey, b.TimeoutMs)
		if !result.OK {
			writeJSON(w, http.StatusOK, result)
			return
		}
		now := time.Now().Unix()
		_ = s.store.DB.Model(&b).Updates(map[string]any{
			"tools_json":      encodeMCPTools(result.Tools),
			"tools_synced_at": now,
		}).Error
		writeJSON(w, http.StatusOK, result)
		return
	}
	tools := decodeMCPTools(b.ToolsJSON)
	writeJSON(w, http.StatusOK, proxy.MCPProbeResult{
		OK:        true,
		Tools:     tools,
		LatencyMs: 0,
	})
}
