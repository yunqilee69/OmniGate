package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MCPProtocolVersion 出站 Streamable HTTP 协商版本。
// Streamable HTTP 自 2025-03-26 起成为标准远程传输。
const MCPProtocolVersion = "2025-03-26"

// MCPClient Streamable HTTP MCP 客户端。
// 支持 JSON 与 SSE 两种响应；initialize 后记住 Mcp-Session-Id 并回传。
type MCPClient struct {
	targetURL       string
	apiKey          string
	timeout         time.Duration
	client          *http.Client
	sessionID       string
	protocolVersion string
	nextID          atomic.Int64
	mu              sync.Mutex
}

// NewMCPClient 构造 MCP 客户端。timeout<=0 时默认 30s。
func NewMCPClient(targetURL, apiKey string, timeout time.Duration) *MCPClient {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &MCPClient{
		targetURL: targetURL,
		apiKey:    apiKey,
		timeout:   timeout,
		client:    &http.Client{Timeout: timeout},
	}
}

// jsonRPCRequest JSON-RPC 2.0 请求。通知不带 id（omitempty）。
type jsonRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// jsonRPCResponse JSON-RPC 2.0 响应。
type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// InitializeParams MCP initialize 参数。
type InitializeParams struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ClientInfo      map[string]any `json:"clientInfo"`
	Meta            map[string]any `json:"_meta,omitempty"`
}

// InitializeResult MCP initialize 结果。
type InitializeResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ServerInfo      map[string]any `json:"serverInfo"`
	Instructions    string         `json:"instructions,omitempty"`
	Meta            map[string]any `json:"_meta,omitempty"`
}

// Tool MCP 工具定义（wire: inputSchema）。
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

// CallToolResult MCP tools/call 结果。
type CallToolResult struct {
	Content []map[string]any `json:"content"`
	IsError bool             `json:"isError,omitempty"`
	Meta    map[string]any   `json:"_meta,omitempty"`
}

func (c *MCPClient) nextRPCID() int64 {
	id := c.nextID.Add(1)
	if id <= 0 {
		c.nextID.Store(1)
		return 1
	}
	return id
}

func (c *MCPClient) snapshotSession() (sessionID, protocolVersion string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID, c.protocolVersion
}

func (c *MCPClient) rememberSession(sessionID, protocolVersion string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sessionID != "" {
		c.sessionID = sessionID
	}
	if protocolVersion != "" {
		c.protocolVersion = protocolVersion
	}
}

// Initialize 发送 initialize 请求，成功后发 notifications/initialized。
func (c *MCPClient) Initialize(ctx context.Context, params InitializeParams) (*InitializeResult, error) {
	if params.ProtocolVersion == "" {
		params.ProtocolVersion = MCPProtocolVersion
	}
	if params.Capabilities == nil {
		params.Capabilities = map[string]any{}
	}
	if params.ClientInfo == nil {
		params.ClientInfo = map[string]any{"name": "omnigate", "version": "1.0.0"}
	}
	req := jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      c.nextRPCID(),
		Method:  "initialize",
		Params:  params,
	}
	var result InitializeResult
	if err := c.call(ctx, req, &result); err != nil {
		return nil, err
	}
	negotiated := result.ProtocolVersion
	if negotiated == "" {
		negotiated = params.ProtocolVersion
	}
	c.rememberSession("", negotiated)

	// 通知失败不阻断：部分精简 server 不处理 notifications。
	_ = c.notify(ctx, "notifications/initialized", map[string]any{})
	return &result, nil
}

func (c *MCPClient) notify(ctx context.Context, method string, params any) error {
	req := jsonRPCRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	return c.call(ctx, req, nil)
}

// ListTools 发送 tools/list，跟随 nextCursor 直至结束（最多 10 页）。
func (c *MCPClient) ListTools(ctx context.Context) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for i := 0; i < 10; i++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		req := jsonRPCRequest{
			JSONRPC: "2.0",
			ID:      c.nextRPCID(),
			Method:  "tools/list",
			Params:  params,
		}
		var result struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor,omitempty"`
		}
		if err := c.call(ctx, req, &result); err != nil {
			return nil, err
		}
		all = append(all, result.Tools...)
		if result.NextCursor == "" {
			break
		}
		cursor = result.NextCursor
	}
	if all == nil {
		all = []Tool{}
	}
	return all, nil
}

// CallTool 发送 tools/call 请求。
func (c *MCPClient) CallTool(ctx context.Context, name string, args map[string]any) (*CallToolResult, error) {
	if args == nil {
		args = map[string]any{}
	}
	req := jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      c.nextRPCID(),
		Method:  "tools/call",
		Params: map[string]any{
			"name":      name,
			"arguments": args,
		},
	}
	var result CallToolResult
	if err := c.call(ctx, req, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// call 发送 JSON-RPC：Accept 同时声明 JSON 与 SSE；解析对应 Content-Type。
func (c *MCPClient) call(ctx context.Context, req jsonRPCRequest, result any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.targetURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	sessionID, protocolVersion := c.snapshotSession()
	if sessionID != "" {
		httpReq.Header.Set("Mcp-Session-Id", sessionID)
	}
	if protocolVersion != "" {
		httpReq.Header.Set("MCP-Protocol-Version", protocolVersion)
	}

	resp, err := c.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.rememberSession(sid, "")
	}

	if req.ID == nil {
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted {
			_, _ = io.Copy(io.Discard, resp.Body)
			return nil
		}
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}

	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") {
		return decodeSSEJSONRPC(resp.Body, req.ID, result)
	}
	return decodeJSONRPC(resp.Body, result)
}

func decodeJSONRPC(r io.Reader, result any) error {
	respBody, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if len(bytes.TrimSpace(respBody)) == 0 {
		return nil
	}
	var rpcResp jsonRPCResponse
	if err := json.Unmarshal(respBody, &rpcResp); err != nil {
		return fmt.Errorf("unmarshal response: %w", err)
	}
	return applyJSONRPCResult(rpcResp, result)
}

func decodeSSEJSONRPC(r io.Reader, id any, result any) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	scanner.Split(splitSSEEvent)

	found := false
	for scanner.Scan() {
		payload := sseEventData(scanner.Bytes())
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var rpcResp jsonRPCResponse
		if err := json.Unmarshal([]byte(payload), &rpcResp); err != nil {
			continue
		}
		if rpcResp.ID == nil {
			continue
		}
		if !rpcIDEqual(rpcResp.ID, id) {
			continue
		}
		found = true
		if err := applyJSONRPCResult(rpcResp, result); err != nil {
			return err
		}
		break
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read sse: %w", err)
	}
	if !found {
		return fmt.Errorf("sse stream ended without jsonrpc response")
	}
	return nil
}

func applyJSONRPCResult(rpcResp jsonRPCResponse, result any) error {
	if rpcResp.Error != nil {
		return fmt.Errorf("jsonrpc error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}
	if result != nil && len(rpcResp.Result) > 0 && string(rpcResp.Result) != "null" {
		if err := json.Unmarshal(rpcResp.Result, result); err != nil {
			return fmt.Errorf("unmarshal result: %w", err)
		}
	}
	return nil
}

func splitSSEEvent(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.Index(data, []byte("\r\n\r\n")); i >= 0 {
		return i + 4, data[:i], nil
	}
	if i := bytes.Index(data, []byte("\n\n")); i >= 0 {
		return i + 2, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func sseEventData(event []byte) string {
	var lines []string
	for _, raw := range bytes.Split(event, []byte("\n")) {
		line := bytes.TrimSuffix(raw, []byte("\r"))
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		lines = append(lines, strings.TrimSpace(string(line[len("data:"):])))
	}
	return strings.Join(lines, "\n")
}

func rpcIDEqual(a, b any) bool {
	na, oka := rpcIDNumber(a)
	nb, okb := rpcIDNumber(b)
	if oka && okb {
		return na == nb
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func rpcIDNumber(id any) (int64, bool) {
	switch v := id.(type) {
	case int:
		return int64(v), true
	case int8:
		return int64(v), true
	case int16:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case uint:
		return int64(v), true
	case uint32:
		return int64(v), true
	case uint64:
		return int64(v), true
	case float32:
		return int64(v), true
	case float64:
		return int64(v), true
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	default:
		return 0, false
	}
}

// Close 若存在会话则 DELETE MCP endpoint（405 视为 server 不允许客户端终止，忽略）。
func (c *MCPClient) Close() error {
	sessionID, protocolVersion := c.snapshotSession()
	if sessionID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.targetURL, nil)
	if err != nil {
		return err
	}
	httpReq.Header.Set("Mcp-Session-Id", sessionID)
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if protocolVersion != "" {
		httpReq.Header.Set("MCP-Protocol-Version", protocolVersion)
	}
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}
