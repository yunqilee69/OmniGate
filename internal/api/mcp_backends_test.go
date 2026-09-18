package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudomni/omnigate/internal/store"
)

const mcpAdminToken = "test-token"

func writeMCPJSONRPC(w http.ResponseWriter, id any, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func newMCPUpstream(t *testing.T, tools []map[string]any) *httptest.Server {
	t.Helper()
	if tools == nil {
		tools = []map[string]any{}
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "initialize":
			writeMCPJSONRPC(w, req.ID, map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "up", "version": "1"},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			writeMCPJSONRPC(w, req.ID, map[string]any{"tools": tools})
		default:
			http.Error(w, "unknown "+req.Method, http.StatusBadRequest)
		}
	}))
}

func TestMcpBackendProbeAndCreateRequiresSuccess(t *testing.T) {
	h, _ := newTestServer(t)
	up := newMCPUpstream(t, []map[string]any{
		{"name": "read_file", "description": "read", "inputSchema": map[string]any{"type": "object"}},
	})
	defer up.Close()

	probe := do(t, h, "POST", "/api/mcp-backends/probe", map[string]any{
		"target_url": up.URL, "timeout_ms": 3000,
	}, mcpAdminToken)
	if probe.Code != 200 {
		t.Fatalf("probe status=%d body=%s", probe.Code, probe.Body.String())
	}
	p := decodeObj(t, probe)
	if p["ok"] != true {
		t.Fatalf("probe not ok: %v", p)
	}
	tools, _ := p["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools=%v", p["tools"])
	}

	fail := do(t, h, "POST", "/api/mcp-backends", map[string]any{
		"name": "broken", "target_url": "http://127.0.0.1:1", "timeout_ms": 500,
	}, mcpAdminToken)
	if fail.Code != 400 {
		t.Fatalf("create unreachable want 400, got %d %s", fail.Code, fail.Body.String())
	}
	if !strings.Contains(fail.Body.String(), "probe_failed") {
		t.Fatalf("expected probe_failed, got %s", fail.Body.String())
	}

	created := do(t, h, "POST", "/api/mcp-backends", map[string]any{
		"name": "fs", "target_url": up.URL, "timeout_ms": 3000, "remark": "ok",
	}, mcpAdminToken)
	if created.Code != 201 {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	body := decodeObj(t, created)
	if body["tool_count"] != float64(1) {
		t.Fatalf("tool_count=%v body=%v", body["tool_count"], body)
	}
	if _, leak := body["tools_json"]; leak {
		t.Fatalf("tools_json should not be in JSON: %v", body)
	}
	listed := decodeArr(t, do(t, h, "GET", "/api/mcp-backends", nil, mcpAdminToken))
	if len(listed) != 1 {
		t.Fatalf("list=%v", listed)
	}
	row := listed[0].(map[string]any)
	if row["tool_count"] != float64(1) {
		t.Fatalf("list tool_count=%v", row)
	}

	id := idOf(t, body)
	gotTools := do(t, h, "GET", fmt.Sprintf("/api/mcp-backends/%d/tools", id), nil, mcpAdminToken)
	if gotTools.Code != 200 {
		t.Fatalf("tools status=%d %s", gotTools.Code, gotTools.Body.String())
	}
	cached := decodeObj(t, gotTools)
	if cached["ok"] != true {
		t.Fatalf("cached tools: %v", cached)
	}

	refresh := do(t, h, "POST", fmt.Sprintf("/api/mcp-backends/%d/probe", id), nil, mcpAdminToken)
	if refresh.Code != 200 {
		t.Fatalf("refresh status=%d %s", refresh.Code, refresh.Body.String())
	}
	ref := decodeObj(t, refresh)
	if ref["ok"] != true {
		t.Fatalf("refresh not ok: %v", ref)
	}
}

func TestMcpBackendUpdateURLReprobes(t *testing.T) {
	handler, st, _ := newTestServerWithStore(t)
	up1 := newMCPUpstream(t, []map[string]any{{"name": "old", "inputSchema": map[string]any{"type": "object"}}})
	defer up1.Close()
	up2 := newMCPUpstream(t, []map[string]any{
		{"name": "new_a", "inputSchema": map[string]any{"type": "object"}},
		{"name": "new_b", "inputSchema": map[string]any{"type": "object"}},
	})
	defer up2.Close()

	created := do(t, handler, "POST", "/api/mcp-backends", map[string]any{
		"name": "swap", "target_url": up1.URL, "timeout_ms": 3000,
	}, mcpAdminToken)
	if created.Code != 201 {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	id := idOf(t, decodeObj(t, created))

	bad := do(t, handler, "PUT", fmt.Sprintf("/api/mcp-backends/%d", id), map[string]any{
		"target_url": "http://127.0.0.1:1",
	}, mcpAdminToken)
	if bad.Code != 400 {
		t.Fatalf("bad url update want 400, got %d %s", bad.Code, bad.Body.String())
	}
	var still store.MCPBackend
	if err := st.DB.First(&still, id).Error; err != nil {
		t.Fatal(err)
	}
	if still.TargetURL != up1.URL {
		t.Fatalf("url mutated on failed probe: %s", still.TargetURL)
	}

	ok := do(t, handler, "PUT", fmt.Sprintf("/api/mcp-backends/%d", id), map[string]any{
		"target_url": up2.URL, "remark": "moved",
	}, mcpAdminToken)
	if ok.Code != 200 {
		t.Fatalf("update: %d %s", ok.Code, ok.Body.String())
	}
	body := decodeObj(t, ok)
	if body["tool_count"] != float64(2) {
		t.Fatalf("after update tool_count=%v", body)
	}
	if body["remark"] != "moved" {
		t.Fatalf("remark=%v", body["remark"])
	}

	nameOnly := do(t, handler, "PUT", fmt.Sprintf("/api/mcp-backends/%d", id), map[string]any{
		"name": "swap2",
	}, mcpAdminToken)
	if nameOnly.Code != 200 {
		t.Fatalf("rename: %d %s", nameOnly.Code, nameOnly.Body.String())
	}
}

func TestMcpBackendProbeMissingURL(t *testing.T) {
	h, _ := newTestServer(t)
	rec := do(t, h, "POST", "/api/mcp-backends/probe", map[string]any{"timeout_ms": 1000}, mcpAdminToken)
	if rec.Code != 400 {
		t.Fatalf("want 400, got %d %s", rec.Code, rec.Body.String())
	}
}
