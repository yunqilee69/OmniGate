package proxy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudomni/omnigate/internal/store"
)

func TestGeminiBuildBodyBasics(t *testing.T) {
	ad := newGeminiAdapter()
	req := map[string]any{
		"model": "gemini-route",
		"messages": []any{
			map[string]any{"role": "system", "content": "你是助手"},
			map[string]any{"role": "user", "content": "你好"},
			map[string]any{"role": "assistant", "content": "回复"},
			map[string]any{"role": "user", "content": "继续"},
		},
		"max_tokens":  float64(512),
		"temperature": float64(0.7),
		"stop":        "END",
	}
	out, err := ad.buildBody(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := out["model"]; has {
		t.Fatal("gemini body must not carry model (goes in URL path)")
	}
	contents := out["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("expect 3 contents, got %d: %v", len(contents), contents)
	}
	if got := contents[0].(map[string]any)["role"]; got != "user" {
		t.Fatalf("first content role = %v, want user", got)
	}
	sys := out["systemInstruction"].(map[string]any)
	if sys["parts"].([]any)[0].(map[string]any)["text"] != "你是助手" {
		t.Fatalf("systemInstruction wrong: %v", sys)
	}
	gc := out["generationConfig"].(map[string]any)
	if gc["maxOutputTokens"] != 512 || gc["temperature"] != float64(0.7) {
		t.Fatalf("generationConfig wrong: %v", gc)
	}
	if stops, ok := gc["stopSequences"].([]string); !ok || len(stops) != 1 || stops[0] != "END" {
		t.Fatalf("stopSequences wrong: %v", gc["stopSequences"])
	}
}

// 合并多条 system 消息（Gemini 只有单个 systemInstruction），多块文本 content 拼接。
func TestGeminiBuildBodySystemAndBlocks(t *testing.T) {
	ad := newGeminiAdapter()
	req := map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "system", "content": "第一条"},
			map[string]any{"role": "system", "content": "第二条"},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "看图"},
				map[string]any{"type": "image_url", "image_url": map[string]any{
					"url": "data:image/png;base64,QUJD",
				}},
			}},
		},
	}
	out, err := ad.buildBody(req)
	if err != nil {
		t.Fatal(err)
	}
	sys := out["systemInstruction"].(map[string]any)
	if sys["parts"].([]any)[0].(map[string]any)["text"] != "第一条\n\n第二条" {
		t.Fatalf("system not merged: %v", sys)
	}
	parts := out["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	if parts[0].(map[string]any)["text"] != "看图" {
		t.Fatalf("text part wrong: %v", parts[0])
	}
	img := parts[1].(map[string]any)["inlineData"].(map[string]any)
	if img["mimeType"] != "image/png" || img["data"] != "QUJD" {
		t.Fatalf("inlineData wrong: %v", img)
	}
}

func TestGeminiBuildBodyTools(t *testing.T) {
	ad := newGeminiAdapter()
	req := map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "user", "content": "北京天气"},
			map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
				map[string]any{"id": "call_1", "type": "function",
					"function": map[string]any{"name": "get_weather", "arguments": `{"city":"北京"}`}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "晴 25 度"},
		},
		"tools":       weatherTools(),
		"tool_choice": "required",
	}
	out, err := ad.buildBody(req)
	if err != nil {
		t.Fatal(err)
	}
	contents := out["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("expect 3 contents, got %d: %v", len(contents), contents)
	}
	modelMsg := contents[1].(map[string]any)
	if modelMsg["role"] != "model" {
		t.Fatalf("assistant must become model role: %v", modelMsg)
	}
	fc := modelMsg["parts"].([]any)[0].(map[string]any)["functionCall"].(map[string]any)
	if fc["name"] != "get_weather" {
		t.Fatalf("functionCall wrong: %v", fc)
	}
	if args := fc["args"].(map[string]any); args["city"] != "北京" {
		t.Fatalf("functionCall args not parsed: %v", fc["args"])
	}
	// tool 结果回填 functionResponse.name
	toolParts := contents[2].(map[string]any)["parts"].([]any)
	fr := toolParts[0].(map[string]any)["functionResponse"].(map[string]any)
	if fr["name"] != "get_weather" {
		t.Fatalf("functionResponse.name not backfilled: %v", fr)
	}
	if r := fr["response"].(map[string]any)["result"]; r != "晴 25 度" {
		t.Fatalf("functionResponse result wrong: %v", fr)
	}
	// tool_choice=required → mode=ANY
	tcfg := out["toolConfig"].(map[string]any)["functionCallingConfig"].(map[string]any)
	if tcfg["mode"] != "ANY" {
		t.Fatalf("tool_choice required → ANY wrong: %v", tcfg)
	}
	decls := out["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)
	if decls[0].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("functionDeclarations wrong: %v", decls)
	}
}

func TestGeminiToolChoiceVariants(t *testing.T) {
	ad := newGeminiAdapter()
	base := func(choice any) map[string]any {
		return map[string]any{"model": "m", "messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		}, "tools": weatherTools(), "tool_choice": choice}
	}
	out, _ := ad.buildBody(base("auto"))
	if _, has := out["toolConfig"]; has {
		t.Fatalf("auto must not set toolConfig: %v", out["toolConfig"])
	}
	if _, has := out["tools"]; !has {
		t.Fatal("auto must keep tools")
	}
	out, _ = ad.buildBody(base("none"))
	if _, has := out["tools"]; has {
		t.Fatal("tool_choice none must drop tools")
	}
	out, _ = ad.buildBody(base(map[string]any{
		"type": "function", "function": map[string]any{"name": "get_weather"},
	}))
	tcfg := out["toolConfig"].(map[string]any)["functionCallingConfig"].(map[string]any)
	if tcfg["mode"] != "ANY" {
		t.Fatalf("named tool_choice mode wrong: %v", tcfg)
	}
	names := tcfg["allowedFunctionNames"].([]string)
	if len(names) != 1 || names[0] != "get_weather" {
		t.Fatalf("allowedFunctionNames wrong: %v", names)
	}
}

func TestGeminiConvertBuffered(t *testing.T) {
	ad := newGeminiAdapter()
	body := `{
	 "candidates":[{"content":{"parts":[{"text":"答案"}],"role":"model"},"finishReason":"STOP"}],
	 "usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15},
	 "modelVersion":"gemini-2.5-flash"
	}`
	out, u, err := ad.convertBuffered([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   string `json:"content"`
				ToolCalls []any  `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Choices[0].FinishReason != "stop" {
		t.Fatalf("finish_reason wrong: %s", resp.Choices[0].FinishReason)
	}
	if resp.Choices[0].Message.Content != "答案" {
		t.Fatalf("content wrong: %q", resp.Choices[0].Message.Content)
	}
	if resp.Usage.PromptTokens != 10 || resp.Usage.CompletionTokens != 5 {
		t.Fatalf("usage wrong: %+v", resp.Usage)
	}
	if u.prompt != 10 || u.completion != 5 {
		t.Fatalf("usageInfo wrong: %+v", u)
	}
}

func TestGeminiConvertBufferedToolCallAndBlock(t *testing.T) {
	ad := newGeminiAdapter()
	// 带工具调用
	body := `{"candidates":[{"content":{"parts":[
		{"text":"先查"},
		{"functionCall":{"name":"get_weather","args":{"city":"北京"}}}],
		"finishReason":"STOP"}}],
		"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3}}`
	out, _, err := ad.convertBuffered([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				ToolCalls []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("finish_reason wrong: %s", resp.Choices[0].FinishReason)
	}
	tc := resp.Choices[0].Message.ToolCalls[0]
	if tc.Function.Name != "get_weather" || tc.Function.Arguments != `{"city":"北京"}` {
		t.Fatalf("tool_call wrong: %+v", tc)
	}

	// promptFeedback 拦截：无 candidates 必须 error 而不是返回空内容
	blocked := `{"promptFeedback":{"blockReason":"SAFETY"}}`
	if _, _, err := ad.convertBuffered([]byte(blocked)); err == nil {
		t.Fatal("blocked prompt must surface as error, not empty completion")
	}
}

func TestGeminiStreamConversion(t *testing.T) {
	ad := newGeminiAdapter()
	var got []string
	got = append(got, ad.convertStreamChunk([]byte(
		`{"candidates":[{"content":{"parts":[{"text":"你好"}],"role":"model"}}]}`))...)
	got = append(got, ad.convertStreamChunk([]byte(
		`{"candidates":[{"content":{"parts":[{"thought":true,"text":"想"},{"text":"世界"}]}}]}`))...)
	got = append(got, ad.convertStreamChunk([]byte(
		`{"candidates":[{"content":{"parts":[{"text":"!"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":25,"candidatesTokenCount":7}}`))...)

	joined := strings.Join(got, "\n")
	for _, want := range []string{
		`"content":"你好"`, `"content":"世界"`, `"content":"!"`,
		`"reasoning_content":"想"`, `"finish_reason":"stop"`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("stream missing %q:\n%s", want, joined)
		}
	}
	if !ad.streamComplete() {
		t.Fatal("finishReason must mark stream complete")
	}
	u := ad.streamUsage()
	if u == nil || u.prompt != 25 || u.completion != 7 {
		t.Fatalf("streamUsage wrong: %+v", u)
	}
	final := ad.streamFinal()
	if len(final) != 2 || !strings.Contains(final[0], `"completion_tokens":7`) || final[1] != "data: [DONE]" {
		t.Fatalf("streamFinal wrong: %v", final)
	}
}

func TestGeminiEndpoint(t *testing.T) {
	ad := newGeminiAdapter()
	m := &store.Model{Name: "gemini-2.5-flash", Protocol: "gemini"}
	if got := ad.endpoint("https://generativelanguage.googleapis.com/v1beta", m); got != "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:generateContent" {
		t.Fatalf("buffered endpoint wrong: %s", got)
	}
	// buildBody 前必须还没决定流式；stream 请求走 buildBody 置位
	if _, err := ad.buildBody(map[string]any{
		"model": "m", "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := ad.endpoint("https://x/v1beta", m); got != "https://x/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse" {
		t.Fatalf("stream endpoint wrong: %s", got)
	}
	// 自定义 api_path 整体覆盖
	m.ApiPath = "https://proxy.example.com/v1beta/models/gemini:generateContent"
	if got := ad.endpoint("https://x", m); got != "https://proxy.example.com/v1beta/models/gemini:generateContent" {
		t.Fatalf("api_path override wrong: %s", got)
	}
}

func TestGeminiHeaders(t *testing.T) {
	ad := newGeminiAdapter()
	h := map[string]string{}
	ad.setHeaders(h, "sk-g")
	if h["x-goog-api-key"] != "sk-g" {
		t.Fatalf("x-goog-api-key wrong: %v", h)
	}
}
