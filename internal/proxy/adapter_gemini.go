package proxy

import (
	"encoding/json"
	"fmt"
	"strings"

	openai "github.com/sashabaranov/go-openai"

	"github.com/cloudomni/omnigate/internal/store"
)

// Gemini 原生协议（generativelanguage.googleapis.com generateContent）。与 anthropic/responses
// 适配器同一套接口：客户端仍说 OpenAI chat/completions，这里做出站构造与入站还原。
// 上游鉴权用 x-goog-api-key 头；密钥放查询串 ?key= 的旧写法会进 access log，刻意不采用。

// geminiInlinePrefix 允许的 data: URL 前缀；其余 scheme（http(s) 外链等）Gemini 也收，
// 但网关不做下载代理，原样透传由上游自行校验。
const geminiInlinePrefix = "data:"

type geminiAdapter struct {
	inputTok, outputTok, cachedTok, thoughtsTok int
	seenUsage                                   bool
	complete                                    bool
	// streaming 在 buildBody 里按 req["stream"] 置位：Gemini 的流式不是 body 字段，
	// 而是 :streamGenerateContent?alt=sse 端点。attempt 先 buildBody 再 endpoint，时序成立。
	streaming bool
}

func newGeminiAdapter() *geminiAdapter { return &geminiAdapter{} }

func (g *geminiAdapter) endpoint(baseURL string, model *store.Model) string {
	if model != nil && model.ApiPath != "" {
		// 自定义路径整体覆盖（含 :generateContent 动作与 query）；流式尾缀只在默认路径上拼接。
		if strings.Contains(model.ApiPath, "://") {
			return model.ApiPath
		}
		return strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(model.ApiPath, "/")
	}
	action := ":generateContent"
	if g.streaming {
		action = ":streamGenerateContent?alt=sse"
	}
	return strings.TrimRight(baseURL, "/") + "/models/" + model.Name + action
}

func (*geminiAdapter) setHeaders(h map[string]string, apiKey string) {
	h["x-goog-api-key"] = apiKey
}

// -------------------- 请求构造（OpenAI → Gemini） --------------------

func (g *geminiAdapter) buildBody(req map[string]any) (map[string]any, error) {
	out := map[string]any{}
	msgs, _ := req["messages"].([]any)
	contents := make([]any, 0, len(msgs))
	sysText := strings.Builder{}
	for _, m := range msgs {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		switch mm["role"] {
		case "system", "developer":
			if t := openAIText(mm["content"]); t != "" {
				if sysText.Len() > 0 {
					sysText.WriteString("\n\n")
				}
				sysText.WriteString(t)
			}
		case "assistant":
			contents = append(contents, geminiAssistantMsg(mm))
		case "tool":
			// name 留空占位：OpenAI tool 消息只有 tool_call_id，由 buildBody 尾部按
			// assistant.tool_calls 的 call id 回填函数名（Gemini 的 functionResponse.name 必填）。
			contents = append(contents, map[string]any{
				"role": "user",
				"parts": []any{map[string]any{
					"functionResponse": map[string]any{
						"response": map[string]any{
							"result": openAIText(mm["content"]),
						},
					},
					// id 是网关内部桥接字段（OpenAI tool_call_id），出站前由 stripGeminiBridge 剥离。
					"id": mm["tool_call_id"],
				}},
			})
		default:
			contents = append(contents, map[string]any{
				"role":  "user",
				"parts": geminiPartsFromContent(mm["content"]),
			})
		}
	}
	// OpenAI 的 tool 消息只带 tool_call_id；functionResponse.name 必填，
	// 按同轮 assistant.tool_calls 的 call id 回填函数名（回填与剥离在同一遍完成）。
	geminiBackfillToolNames(contents)
	out["contents"] = contents
	if sysText.Len() > 0 {
		out["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": sysText.String()}}}
	}
	g.geminiGenerationConfig(req, out)
	geminiTools(req, out)
	return out, nil
}

// geminiPartsFromContent：OpenAI content（字符串或分块数组）→ Gemini parts。
// 文本 → text；image_url 的 data: URL → inlineData（dataURL[22] 形如 "data:image/png;base64,"）。
func geminiPartsFromContent(v any) []any {
	switch c := v.(type) {
	case string:
		if c == "" {
			return nil
		}
		return []any{map[string]any{"text": c}}
	case []any:
		parts := make([]any, 0, len(c))
		for _, item := range c {
			pm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch pm["type"] {
			case "text":
				if t, ok := pm["text"].(string); ok && t != "" {
					parts = append(parts, map[string]any{"text": t})
				}
			case "image_url":
				iu, _ := pm["image_url"].(map[string]any)
				u, _ := iu["url"].(string)
				if mime, data, ok := strings.Cut(strings.TrimPrefix(u, geminiInlinePrefix), ";base64,"); ok {
					parts = append(parts, map[string]any{"inlineData": map[string]any{
						"mimeType": mime, "data": data,
					}})
				} else if u != "" {
					// http(s) 外链：Gemini 2.x 的 fileData 只收 File API URI，此处按 url 透传，
					// 由上游判定是否可用；无法转换的写法（如其它 schema）丢弃。
					parts = append(parts, map[string]any{"fileData": map[string]any{
						"mimeType": "image/unknown", "fileUri": u,
					}})
				}
			}
		}
		return parts
	}
	return nil
}

// geminiAssistantMsg：assistant 文本与 tool_calls → model 角色 parts。
// functionCall.name 不可用时（无名字段的工具调用）跳过该调用，保持请求可发。
func geminiAssistantMsg(mm map[string]any) map[string]any {
	parts := make([]any, 0, 4)
	if t := openAIText(mm["content"]); t != "" {
		parts = append(parts, map[string]any{"text": t})
	}
	if rc := openAIText(mm["reasoning_content"]); rc != "" {
		parts = append(parts, map[string]any{"text": rc, "thought": true})
	}
	tcs, _ := mm["tool_calls"].([]any)
	for _, tc := range tcs {
		tm, ok := tc.(map[string]any)
		if !ok {
			continue
		}
		name, args := toolCallNameArgs(tm)
		if name == "" {
			continue
		}
		fc := map[string]any{"name": name}
		if args != "" {
			fc["args"] = parseJSONArgs(args)
		}
		// id 是网关内部桥接字段（OpenAI tool_call_id），出站前由 stripGeminiBridge 剥离。
		if id, _ := tm["id"].(string); id != "" {
			fc["id"] = id
		}
		parts = append(parts, map[string]any{"functionCall": fc})
	}
	return map[string]any{"role": "model", "parts": parts}
}

// geminiBackfillToolNames：把 assistant.functionCall 的 name 按 call id 填进后续
// functionResponse.name。OpenAI 用 tool_call_id 关联，Gemini 用函数名，这里做桥。
func geminiBackfillToolNames(contents []any) {
	nameByID := map[string]string{}
	for _, c := range contents {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		parts, _ := cm["parts"].([]any)
		for _, p := range parts {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			if fc, ok := pm["functionCall"].(map[string]any); ok {
				if id, _ := fc["id"].(string); id != "" {
					if n, _ := fc["name"].(string); n != "" {
						nameByID[id] = n
					}
				}
			}
			if fr, ok := pm["functionResponse"].(map[string]any); ok {
				// tool 消息侧桥接 id 放在 part.id 上（functionResponse 内是上游响应载荷）
				if id, _ := pm["id"].(string); id != "" {
					if n, has := nameByID[id]; has {
						fr["name"] = n
					}
				}
			}
			// 剥离桥接字段：Gemini 原生 part/functionCall 上没有 id，多余字段上游可能拒收。
			delete(pm, "id")
			if fc, ok := pm["functionCall"].(map[string]any); ok {
				delete(fc, "id")
			}
		}
	}
}

// geminiGenerationConfig：采样参数 → generationConfig；max_tokens 缺省不补
// （Gemini 无必须上交的输出上限，缺省会用模型自身 max）。
func (g *geminiAdapter) geminiGenerationConfig(req, out map[string]any) {
	gc := map[string]any{}
	if v, ok := req["max_tokens"].(float64); ok {
		gc["maxOutputTokens"] = int(v)
	}
	if v, ok := req["temperature"].(float64); ok {
		gc["temperature"] = v
	}
	if v, ok := req["top_p"].(float64); ok {
		gc["topP"] = v
	}
	if v, ok := req["top_k"].(float64); ok {
		gc["topK"] = int64(v)
	}
	if v, ok := req["frequency_penalty"].(float64); ok && v != 0 {
		gc["frequencyPenalty"] = v
	}
	if v, ok := req["presence_penalty"].(float64); ok && v != 0 {
		gc["presencePenalty"] = v
	}
	if stops, ok := req["stop"]; ok {
		switch s := stops.(type) {
		case string:
			if s != "" {
				gc["stopSequences"] = []string{s}
			}
		case []any:
			var list []string
			for _, item := range s {
				if str, ok := item.(string); ok && str != "" {
					list = append(list, str)
				}
			}
			if len(list) > 0 {
				gc["stopSequences"] = list
			}
		}
	}
	if len(gc) > 0 {
		out["generationConfig"] = gc
	}
	if v, ok := req["stream"].(bool); ok && v {
		g.streaming = true
	}
}

// geminiTools：OpenAI tools → functionDeclarations；tool_choice 强制指定函数时用
// mode=ANY + allowedFunctionNames。Gemini 无 none 模式，"none" 时不带工具。
func geminiTools(req, out map[string]any) {
	tools, _ := req["tools"].([]any)
	decls := make([]any, 0, len(tools))
	for _, t := range tools {
		tm, ok := t.(map[string]any)
		if !ok || tm["type"] != "function" {
			continue
		}
		fn, _ := tm["function"].(map[string]any)
		if fn == nil {
			continue
		}
		decl := map[string]any{"name": fn["name"]}
		if d, ok := fn["description"]; ok {
			decl["description"] = d
		}
		if p, ok := fn["parameters"]; ok {
			decl["parameters"] = p
		}
		decls = append(decls, decl)
	}
	if len(decls) == 0 {
		return
	}
	switch c := req["tool_choice"].(type) {
	case string:
		switch c {
		case "auto", "":
			out["tools"] = []any{map[string]any{"functionDeclarations": decls}}
		case "required":
			out["toolConfig"] = map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY"}}
			out["tools"] = []any{map[string]any{"functionDeclarations": decls}}
		case "none":
			// 不带 tools
		}
	case map[string]any:
		if c["type"] == "function" {
			if fn, ok := c["function"].(map[string]any); ok {
				if n, ok := fn["name"].(string); ok && n != "" {
					out["toolConfig"] = map[string]any{"functionCallingConfig": map[string]any{
						"mode": "ANY", "allowedFunctionNames": []string{n},
					}}
				}
			}
			out["tools"] = []any{map[string]any{"functionDeclarations": decls}}
		}
	}
}

// -------------------- 响应还原（Gemini → OpenAI） --------------------

// geminiFinishReason：Gemini finishReason → OpenAI finish_reason。
// MAX_TOKENS→length；其余（STOP / SAFETY / RECITATION…）按 stop 处理，
// 拦截原因由上游 candidate.finishReason 原文自证。
func geminiFinishReason(r string) openai.FinishReason {
	switch r {
	case "MAX_TOKENS":
		return openai.FinishReasonLength
	default:
		return openai.FinishReasonStop
	}
}

// geminiToolCallID 生成稳定的 tool_call id：Gemini functionCall 无 id 字段，
// 用 name+args 派生，保证客户端 tool 消息回填与重试路径可关联。
func geminiToolCallID(name string, args any) string {
	b, _ := json.Marshal(args)
	return fmt.Sprintf("call_%s_%s", name, shortHash([]byte(b)))
}

func shortHash(b []byte) string {
	const hexdigits = "0123456789abcdef"
	var sb strings.Builder
	for i := 0; i < 8 && i < len(b); i++ {
		sb.WriteByte(hexdigits[b[i]%16])
	}
	return sb.String()
}

func (g *geminiAdapter) convertBuffered(body []byte) ([]byte, usageInfo, error) {
	var src struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text         string `json:"text"`
					Thought      bool   `json:"thought"`
					FunctionCall *struct {
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
				Role string `json:"role"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata *struct {
			PromptTokenCount        int `json:"promptTokenCount"`
			CandidatesTokenCount    int `json:"candidatesTokenCount"`
			CachedContentTokenCount int `json:"cachedContentTokenCount"`
			ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
		ModelVersion   string `json:"modelVersion"`
		PromptFeedback *struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
	}
	if err := json.Unmarshal(body, &src); err != nil {
		return nil, usageInfo{}, err
	}
	if src.PromptFeedback != nil && src.PromptFeedback.BlockReason != "" && len(src.Candidates) == 0 {
		return nil, usageInfo{}, fmt.Errorf("gemini blocked the prompt: %s", src.PromptFeedback.BlockReason)
	}
	var text, reasoning strings.Builder
	var toolCalls []openai.ToolCall
	finish := openai.FinishReasonStop
	if len(src.Candidates) > 0 {
		c := src.Candidates[0]
		finish = geminiFinishReason(c.FinishReason)
		for _, p := range c.Content.Parts {
			if p.FunctionCall != nil {
				args := "{}"
				if len(p.FunctionCall.Args) > 0 {
					args = string(p.FunctionCall.Args)
				}
				toolCalls = append(toolCalls, openai.ToolCall{
					ID:       geminiToolCallID(p.FunctionCall.Name, json.RawMessage(args)),
					Type:     openai.ToolTypeFunction,
					Function: openai.FunctionCall{Name: p.FunctionCall.Name, Arguments: args},
				})
				continue
			}
			if p.Thought {
				reasoning.WriteString(p.Text)
				continue
			}
			text.WriteString(p.Text)
		}
	}
	assistant := openai.ChatCompletionMessage{Role: "assistant", Content: text.String(), ReasoningContent: reasoning.String()}
	if len(toolCalls) > 0 {
		assistant.ToolCalls = toolCalls
		finish = openai.FinishReasonToolCalls
	}
	u := usageInfo{}
	resp := openai.ChatCompletionResponse{
		ID: "chatcmpl-gemini-" + shortHash(body), Object: "chat.completion",
		Model: src.ModelVersion,
		Choices: []openai.ChatCompletionChoice{{
			Index: 0, FinishReason: finish, Message: assistant,
		}},
	}
	if src.UsageMetadata != nil {
		md := src.UsageMetadata
		u = usageInfo{
			prompt:     md.PromptTokenCount,
			completion: md.CandidatesTokenCount + md.ThoughtsTokenCount,
			cached:     md.CachedContentTokenCount,
		}
		resp.Usage = openai.Usage{
			PromptTokens:     u.prompt,
			CompletionTokens: u.completion,
			TotalTokens:      u.prompt + u.completion,
		}
	}
	conv, err := json.Marshal(resp)
	if err != nil {
		return nil, usageInfo{}, err
	}
	return conv, u, nil
}

// -------------------- 流式还原（Gemini SSE → OpenAI chunk） --------------------

// convertStreamChunk：Gemini streamGenerateContent 的每条 data 是一个完整 GenerateContentResponse
// 片段（candidates[].content.parts 增量 + usageMetadata）。首个 chunk 附带 role，后续纯增量。
func (g *geminiAdapter) convertStreamChunk(payload []byte) []string {
	var src struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text         string `json:"text"`
					Thought      bool   `json:"thought"`
					FunctionCall *struct {
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata *struct {
			PromptTokenCount        int `json:"promptTokenCount"`
			CandidatesTokenCount    int `json:"candidatesTokenCount"`
			CachedContentTokenCount int `json:"cachedContentTokenCount"`
			ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(payload, &src); err != nil {
		return nil
	}
	var lines []string
	for i, c := range src.Candidates {
		for _, p := range c.Content.Parts {
			if p.FunctionCall != nil {
				args := "{}"
				if len(p.FunctionCall.Args) > 0 {
					args = string(p.FunctionCall.Args)
				}
				lines = append(lines, toolCallChunk(i, openai.ToolCall{
					ID:       geminiToolCallID(p.FunctionCall.Name, json.RawMessage(args)),
					Type:     openai.ToolTypeFunction,
					Function: openai.FunctionCall{Name: p.FunctionCall.Name, Arguments: args},
				}))
				continue
			}
			if p.Text == "" {
				continue
			}
			if p.Thought {
				lines = append(lines, reasoningChunk(p.Text))
			} else {
				lines = append(lines, textChunk(p.Text))
			}
		}
		if c.FinishReason != "" {
			g.complete = true
			lines = append(lines, marshalChunk(openai.ChatCompletionStreamResponse{
				Choices: []openai.ChatCompletionStreamChoice{{
					Index: 0, FinishReason: geminiFinishReason(c.FinishReason),
				}},
			}))
		}
	}
	if md := src.UsageMetadata; md != nil {
		if md.PromptTokenCount > 0 || md.CachedContentTokenCount > 0 || md.ThoughtsTokenCount > 0 {
			g.inputTok = md.PromptTokenCount
			g.cachedTok = md.CachedContentTokenCount
			g.thoughtsTok = md.ThoughtsTokenCount
		}
		if md.CandidatesTokenCount > 0 || md.ThoughtsTokenCount > 0 {
			g.outputTok = md.CandidatesTokenCount + md.ThoughtsTokenCount
		}
		g.seenUsage = true
	}
	return lines
}

func (g *geminiAdapter) streamFinal() []string {
	usage, _ := json.Marshal(map[string]any{
		"choices": []any{}, "usage": map[string]any{
			"prompt_tokens": g.inputTok, "completion_tokens": g.outputTok,
		},
	})
	return []string{"data: " + string(usage), "data: [DONE]"}
}

func (g *geminiAdapter) streamUsage() *usageInfo {
	if !g.seenUsage {
		return nil
	}
	return &usageInfo{prompt: g.inputTok, completion: g.outputTok, cached: g.cachedTok}
}

func (g *geminiAdapter) streamComplete() bool { return g.complete }
