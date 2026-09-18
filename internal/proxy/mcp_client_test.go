package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type mcpReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func writeJSONRPC(w http.ResponseWriter, id any, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func writeSSEJSONRPC(w http.ResponseWriter, id any, result any) {
	w.Header().Set("Content-Type", "text/event-stream")
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
	fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
}

func mcpInitResult() map[string]any {
	return map[string]any{
		"protocolVersion": MCPProtocolVersion,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": "fixture", "version": "1"},
	}
}

func mcpToolsResult() map[string]any {
	return map[string]any{
		"tools": []map[string]any{
			{"name": "echo", "description": "echo text", "inputSchema": map[string]any{"type": "object"}},
			{"name": "ping", "description": "ping", "inputSchema": map[string]any{"type": "object"}},
		},
	}
}

func TestMCPClientJSONInitializeAndListTools(t *testing.T) {
	var sawAccept, sawInitialized, sawSession atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !strings.Contains(r.Header.Get("Accept"), "application/json") ||
			!strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			http.Error(w, "missing accept", http.StatusBadRequest)
			return
		}
		sawAccept.Store(true)
		body, _ := io.ReadAll(r.Body)
		var req mcpReq
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-json")
			writeJSONRPC(w, req.ID, mcpInitResult())
		case "notifications/initialized":
			if r.Header.Get("Mcp-Session-Id") != "sess-json" {
				http.Error(w, "missing session", http.StatusBadRequest)
				return
			}
			sawInitialized.Store(true)
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != "sess-json" {
				http.Error(w, "missing session", http.StatusBadRequest)
				return
			}
			if r.Header.Get("MCP-Protocol-Version") != MCPProtocolVersion {
				http.Error(w, "missing protocol version", http.StatusBadRequest)
				return
			}
			sawSession.Store(true)
			writeJSONRPC(w, req.ID, mcpToolsResult())
		default:
			http.Error(w, "unknown method "+req.Method, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	c := NewMCPClient(srv.URL, "sk-test", 5*time.Second)
	ctx := context.Background()
	init, err := c.Initialize(ctx, InitializeParams{})
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if init.ServerInfo["name"] != "fixture" {
		t.Fatalf("serverInfo=%v", init.ServerInfo)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools) != 2 || tools[0].Name != "echo" {
		t.Fatalf("tools=%v", tools)
	}
	if !sawAccept.Load() || !sawInitialized.Load() || !sawSession.Load() {
		t.Fatalf("headers/notification not observed accept=%v init=%v session=%v", sawAccept.Load(), sawInitialized.Load(), sawSession.Load())
	}
	if err := c.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestMCPClientSSEResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req mcpReq
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-sse")
			writeSSEJSONRPC(w, req.ID, mcpInitResult())
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			// 夹一条无 id 的通知，客户端应跳过直到匹配 id 的 response。
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  mcpToolsResult(),
			})
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	c := NewMCPClient(srv.URL, "", 5*time.Second)
	if _, err := c.Initialize(context.Background(), InitializeParams{}); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	tools, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("tools=%v", tools)
	}
}

func TestMCPClientAuthHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req mcpReq
		_ = json.Unmarshal(body, &req)
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSONRPC(w, req.ID, mcpInitResult())
	}))
	defer srv.Close()

	c := NewMCPClient(srv.URL, "sk-secret", time.Second)
	if _, err := c.Initialize(context.Background(), InitializeParams{}); err != nil {
		t.Fatalf("initialize: %v", err)
	}
}

func TestProbeMCPBackendOKAndFailure(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req mcpReq
		_ = json.Unmarshal(body, &req)
		switch req.Method {
		case "initialize":
			writeJSONRPC(w, req.ID, mcpInitResult())
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			writeJSONRPC(w, req.ID, mcpToolsResult())
		default:
			http.Error(w, "bad", 400)
		}
	}))
	defer ok.Close()

	got := ProbeMCPBackend(context.Background(), ok.URL, "", 3000)
	if !got.OK || len(got.Tools) != 2 {
		t.Fatalf("ok probe: %+v", got)
	}
	if got.ServerInfo["name"] != "fixture" {
		t.Fatalf("server_info=%v", got.ServerInfo)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	}))
	defer bad.Close()
	fail := ProbeMCPBackend(context.Background(), bad.URL, "", 3000)
	if fail.OK || fail.Error == "" {
		t.Fatalf("expected failure, got %+v", fail)
	}

	empty := ProbeMCPBackend(context.Background(), "", "", 1000)
	if empty.OK || empty.Error == "" {
		t.Fatalf("empty url: %+v", empty)
	}
}

func TestMCPClientListToolsPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req mcpReq
		_ = json.Unmarshal(body, &req)
		switch req.Method {
		case "initialize":
			writeJSONRPC(w, req.ID, mcpInitResult())
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			var params struct {
				Cursor string `json:"cursor"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if params.Cursor == "" {
				writeJSONRPC(w, req.ID, map[string]any{
					"tools":      []map[string]any{{"name": "a", "inputSchema": map[string]any{"type": "object"}}},
					"nextCursor": "p2",
				})
				return
			}
			writeJSONRPC(w, req.ID, map[string]any{
				"tools": []map[string]any{{"name": "b", "inputSchema": map[string]any{"type": "object"}}},
			})
		default:
			http.Error(w, "bad", 400)
		}
	}))
	defer srv.Close()

	c := NewMCPClient(srv.URL, "", time.Second)
	if _, err := c.Initialize(context.Background(), InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	tools, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 || tools[0].Name != "a" || tools[1].Name != "b" {
		t.Fatalf("tools=%v", tools)
	}
}
