package api

import (
	"fmt"
	"testing"

	"github.com/cloudomni/omnigate/internal/proxy"
	"github.com/cloudomni/omnigate/internal/store"
)

func seedMCPBackendWithTools(t *testing.T, st *store.Store, name string, tools []string) store.MCPBackend {
	t.Helper()
	items := make([]proxy.Tool, 0, len(tools))
	for _, n := range tools {
		items = append(items, proxy.Tool{
			Name: n, Description: n,
			InputSchema: map[string]any{"type": "object"},
		})
	}
	b := store.MCPBackend{
		Name: name, TargetURL: "http://127.0.0.1:9", TimeoutMs: 3000, Status: "active",
		ToolsJSON: encodeMCPTools(items),
	}
	if err := st.DB.Create(&b).Error; err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMcpRouteExposedToolsPersistAndValidate(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)
	b := seedMCPBackendWithTools(t, st, "fs", []string{"read_file", "write_file", "list_dir", "stat", "delete"})

	created := do(t, h, "POST", "/api/routes", map[string]any{
		"name": "tools", "endpoint": "mcp",
		"mcp_targets": []map[string]any{{
			"mcp_backend_id": b.ID,
			"exposed_tools":  []string{"read_file", "write_file", "list_dir"},
		}},
	}, mcpAdminToken)
	if created.Code != 201 {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	body := decodeObj(t, created)
	targets, _ := body["mcp_targets"].([]any)
	if len(targets) != 1 {
		t.Fatalf("targets=%v", body["mcp_targets"])
	}
	row := targets[0].(map[string]any)
	if row["exposed_all"] != false {
		t.Fatalf("exposed_all=%v", row["exposed_all"])
	}
	names, _ := row["exposed_tools"].([]any)
	if len(names) != 3 {
		t.Fatalf("exposed_tools=%v", row["exposed_tools"])
	}

	unknown := do(t, h, "POST", "/api/routes", map[string]any{
		"name": "bad", "endpoint": "mcp",
		"mcp_targets": []map[string]any{{
			"mcp_backend_id": b.ID,
			"exposed_tools":  []string{"nope"},
		}},
	}, mcpAdminToken)
	if unknown.Code != 400 {
		t.Fatalf("unknown tool want 400, got %d %s", unknown.Code, unknown.Body.String())
	}

	all := do(t, h, "POST", "/api/routes", map[string]any{
		"name": "all", "endpoint": "mcp",
		"mcp_targets": []map[string]any{{"mcp_backend_id": b.ID}},
	}, mcpAdminToken)
	if all.Code != 201 {
		t.Fatalf("omit whitelist: %d %s", all.Code, all.Body.String())
	}
	allBody := decodeObj(t, all)
	allTargets := allBody["mcp_targets"].([]any)
	allRow := allTargets[0].(map[string]any)
	if allRow["exposed_all"] != true {
		t.Fatalf("omit should expose all: %v", allRow)
	}

	id := idOf(t, body)
	listed := decodeArr(t, do(t, h, "GET", "/api/routes", nil, mcpAdminToken))
	found := false
	for _, item := range listed {
		rt := item.(map[string]any)
		if rt["id"] == float64(id) {
			found = true
			ts := rt["mcp_targets"].([]any)
			got := ts[0].(map[string]any)
			if got["exposed_all"] != false {
				t.Fatalf("list exposed_all=%v", got)
			}
		}
	}
	if !found {
		t.Fatal("created route missing from list")
	}

	updated := do(t, h, "PUT", fmt.Sprintf("/api/routes/%d", id), map[string]any{
		"mcp_targets": []map[string]any{{
			"mcp_backend_id": b.ID,
			"exposed_tools":  []string{"stat"},
		}},
	}, mcpAdminToken)
	if updated.Code != 200 {
		t.Fatalf("update: %d %s", updated.Code, updated.Body.String())
	}
	upBody := decodeObj(t, updated)
	upRow := upBody["mcp_targets"].([]any)[0].(map[string]any)
	upNames := upRow["exposed_tools"].([]any)
	if len(upNames) != 1 || upNames[0] != "stat" {
		t.Fatalf("updated tools=%v", upNames)
	}
}
