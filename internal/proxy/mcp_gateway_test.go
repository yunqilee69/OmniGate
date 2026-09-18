package proxy_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cloudomni/omnigate/internal/store"
)

func writeJSONRPC(w http.ResponseWriter, id any, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func newMCPToolServer(t *testing.T, tools []string) *httptest.Server {
	t.Helper()
	items := make([]map[string]any, 0, len(tools))
	for _, n := range tools {
		items = append(items, map[string]any{
			"name": n, "description": n,
			"inputSchema": map[string]any{"type": "object"},
		})
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "initialize":
			writeJSONRPC(w, req.ID, map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "up", "version": "1"},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			writeJSONRPC(w, req.ID, map[string]any{"tools": items})
		case "tools/call":
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(req.Params, &p)
			writeJSONRPC(w, req.ID, map[string]any{
				"content": []map[string]any{{"type": "text", "text": "ok:" + p.Name}},
			})
		default:
			http.Error(w, "unknown "+req.Method, http.StatusBadRequest)
		}
	}))
}

func mcpRPC(t *testing.T, h http.Handler, route, vk, sessionID, method string, params any) (int, map[string]any, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/mcp/"+route, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+vk)
	if sessionID != "" {
		req.Header.Set("MCP-Session-Id", sessionID)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Header().Get("MCP-Session-Id")
}

func TestMCPGatewayFiltersUnexposedTools(t *testing.T) {
	st, h, vk := newTestStackWithVK(t)
	up := newMCPToolServer(t, []string{"read_file", "write_file", "list_dir", "stat", "delete"})
	defer up.Close()

	b := store.MCPBackend{Name: "fs", TargetURL: up.URL, TimeoutMs: 5000, Status: "active"}
	if err := st.DB.Create(&b).Error; err != nil {
		t.Fatal(err)
	}
	rt := store.Route{Name: "tools", Endpoint: "mcp"}
	if err := st.DB.Create(&rt).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.RouteMcpTarget{
		RouteID: rt.ID, MCPBackendID: b.ID,
		ExposedToolsJSON: store.EncodeExposedTools([]string{"read_file", "write_file", "list_dir"}),
	}).Error; err != nil {
		t.Fatal(err)
	}

	code, init, sid := mcpRPC(t, h, "tools", vk, "", "initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "1"},
	})
	if code != 200 || sid == "" {
		t.Fatalf("initialize: code=%d sid=%q body=%v", code, sid, init)
	}

	code, listed, _ := mcpRPC(t, h, "tools", vk, sid, "tools/list", map[string]any{})
	if code != 200 {
		t.Fatalf("tools/list: %d %v", code, listed)
	}
	result, _ := listed["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	got := map[string]bool{}
	for _, item := range tools {
		n, _ := item.(map[string]any)["name"].(string)
		got[n] = true
	}
	if len(got) != 3 || !got["read_file"] || !got["write_file"] || !got["list_dir"] {
		t.Fatalf("exposed tools=%v", got)
	}
	if got["stat"] || got["delete"] {
		t.Fatalf("hidden tools leaked: %v", got)
	}

	code, callOK, _ := mcpRPC(t, h, "tools", vk, sid, "tools/call", map[string]any{
		"name": "read_file", "arguments": map[string]any{},
	})
	if code != 200 {
		t.Fatalf("allowed call: %d %v", code, callOK)
	}
	if errObj, _ := callOK["error"].(map[string]any); errObj != nil {
		t.Fatalf("allowed call error: %v", errObj)
	}

	code, callHidden, _ := mcpRPC(t, h, "tools", vk, sid, "tools/call", map[string]any{
		"name": "delete", "arguments": map[string]any{},
	})
	if code != 200 {
		t.Fatalf("hidden call http=%d", code)
	}
	errObj, _ := callHidden["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("hidden call should fail: %v", callHidden)
	}
	if msg, _ := errObj["message"].(string); msg == "" {
		t.Fatalf("hidden call error=%v", errObj)
	}
}

func TestMCPGatewayExposesAllWhenWhitelistEmpty(t *testing.T) {
	st, h, vk := newTestStackWithVK(t)
	up := newMCPToolServer(t, []string{"a", "b"})
	defer up.Close()
	b := store.MCPBackend{Name: "all", TargetURL: up.URL, TimeoutMs: 5000, Status: "active"}
	st.DB.Create(&b)
	rt := store.Route{Name: "all-tools", Endpoint: "mcp"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteMcpTarget{RouteID: rt.ID, MCPBackendID: b.ID})

	_, _, sid := mcpRPC(t, h, "all-tools", vk, "", "initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "1"},
	})
	_, listed, _ := mcpRPC(t, h, "all-tools", vk, sid, "tools/list", map[string]any{})
	result, _ := listed["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("want 2 tools, got %v", listed)
	}
}
