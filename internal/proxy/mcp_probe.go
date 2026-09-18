package proxy

import (
	"context"
	"strings"
	"time"
)

// MCPProbeResult 管理面探测 MCP Server：initialize + tools/list，不落库、不记请求日志。
type MCPProbeResult struct {
	OK              bool           `json:"ok"`
	ServerInfo      map[string]any `json:"server_info,omitempty"`
	ProtocolVersion string         `json:"protocol_version,omitempty"`
	Tools           []Tool         `json:"tools"`
	LatencyMs       int64          `json:"latency_ms"`
	Error           string         `json:"error,omitempty"`
}

// ProbeMCPBackend 对 Streamable HTTP 端点做一次真实握手并列出工具。
func ProbeMCPBackend(ctx context.Context, targetURL, apiKey string, timeoutMs int) MCPProbeResult {
	start := time.Now()
	out := MCPProbeResult{Tools: []Tool{}}
	targetURL = strings.TrimSpace(targetURL)
	if targetURL == "" {
		out.Error = "target_url is required"
		out.LatencyMs = time.Since(start).Milliseconds()
		return out
	}
	if timeoutMs <= 0 {
		timeoutMs = 30000
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > timeout {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	client := NewMCPClient(targetURL, apiKey, timeout)
	defer func() { _ = client.Close() }()

	initResult, err := client.Initialize(ctx, InitializeParams{
		ProtocolVersion: MCPProtocolVersion,
		Capabilities:    map[string]any{},
		ClientInfo:      map[string]any{"name": "omnigate", "version": "1.0.0"},
	})
	if err != nil {
		out.Error = err.Error()
		out.LatencyMs = time.Since(start).Milliseconds()
		return out
	}
	if initResult != nil {
		out.ServerInfo = initResult.ServerInfo
		out.ProtocolVersion = initResult.ProtocolVersion
	}

	tools, err := client.ListTools(ctx)
	if err != nil {
		out.Error = err.Error()
		out.LatencyMs = time.Since(start).Milliseconds()
		return out
	}
	if tools == nil {
		tools = []Tool{}
	}
	out.OK = true
	out.Tools = tools
	out.LatencyMs = time.Since(start).Milliseconds()
	return out
}
