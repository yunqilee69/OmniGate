package proxy_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// geminiUpstream 模拟 Gemini generateContent / streamGenerateContent（alt=sse）。
func geminiUpstream(t *testing.T, gotReq *map[string]any, gotKey *string, gotPath *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = decodeJSONBody(r, &body)
		*gotReq = body
		*gotKey = r.Header.Get("x-goog-api-key")
		*gotPath = r.URL.Path
		if strings.Contains(r.URL.Path, "streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			for _, s := range []string{
				`data: {"candidates":[{"content":{"parts":[{"text":"Gemini你好"}],"role":"model"}}]}`,
				`data: {"candidates":[{"content":{"parts":[{"text":"Gemini世界"}]}}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":8,"totalTokenCount":20}}`,
				`data: {"candidates":[{"content":{"parts":[{"text":"!"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":9,"totalTokenCount":21}}`,
			} {
				_, _ = w.Write([]byte(s + "\n\n"))
				fl.Flush()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"gemini 回答"}],"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":9,"totalTokenCount":21},"modelVersion":"gemini-2.5-flash"}`))
	}))
}

// OpenAI 客户端打 /v1/chat/completions，路由目标为 protocol=gemini 模型：请求转 generateContent、响应转回 OpenAI。
func TestGeminiBufferedConversion(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	var gotReq map[string]any
	var gotKey, gotPath string
	up := geminiUpstream(t, &gotReq, &gotKey, &gotPath)
	defer up.Close()
	seedProtocolModel(t, st, up.URL+"/v1beta", "gemini-2.5-flash", "gemini")

	resp := postWithAuth(t, h, map[string]any{
		"model": "gemini-2.5-flash-route",
		"messages": []map[string]any{
			{"role": "system", "content": "你是助手"},
			{"role": "user", "content": "hi"},
		},
		"max_tokens": 100,
	}, vkToken)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if gotKey != "sk-p" {
		t.Fatalf("x-goog-api-key wrong: %q", gotKey)
	}
	if gotPath != "/v1beta/models/gemini-2.5-flash:generateContent" {
		t.Fatalf("upstream path wrong: %s", gotPath)
	}
	if gotReq["systemInstruction"] == nil {
		t.Fatal("systemInstruction missing")
	}
	contents := gotReq["contents"].([]any)
	if len(contents) != 1 || contents[0].(map[string]any)["role"] != "user" {
		t.Fatalf("contents not converted: %v", contents)
	}
	gc := gotReq["generationConfig"].(map[string]any)
	if gc["maxOutputTokens"] != float64(100) {
		t.Fatalf("max_tokens not converted: %v (type %T)", gc["maxOutputTokens"], gc["maxOutputTokens"])
	}

	body := readAll(t, resp)
	if !strings.Contains(body, `"content":"gemini 回答"`) {
		t.Fatalf("buffered conversion wrong: %s", body)
	}
	if !strings.Contains(body, `"prompt_tokens":12`) || !strings.Contains(body, `"completion_tokens":9`) {
		t.Fatalf("usage not converted: %s", body)
	}
	ls := logs(t, st)
	if ls[0].PromptTokens != 12 || ls[0].CompletionTokens != 9 || ls[0].TokensEstimated {
		t.Fatalf("log usage wrong: %+v", ls[0])
	}
}

func TestGeminiStreamConversion(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	var gotReq map[string]any
	var gotKey, gotPath string
	up := geminiUpstream(t, &gotReq, &gotKey, &gotPath)
	defer up.Close()
	seedProtocolModel(t, st, up.URL+"/v1beta", "gemini-2.5-flash", "gemini")

	resp := postWithAuth(t, h, map[string]any{
		"model": "gemini-2.5-flash-route", "stream": true,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}, vkToken)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if gotPath != "/v1beta/models/gemini-2.5-flash:streamGenerateContent" {
		t.Fatalf("stream upstream path wrong: %s", gotPath)
	}
	body := readAll(t, resp)
	for _, want := range []string{
		`"content":"Gemini你好"`, `"content":"Gemini世界"`, `"content":"!"`,
		`"finish_reason":"stop"`, `"prompt_tokens":12`, `"completion_tokens":9`, `data: [DONE]`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("stream conversion missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "candidates") || strings.Contains(body, "usageMetadata") {
		t.Fatalf("raw gemini events leaked to client:\n%s", body)
	}
	ls := logs(t, st)
	if ls[0].PromptTokens != 12 || ls[0].CompletionTokens != 9 || !ls[0].IsStream {
		t.Fatalf("stream log usage wrong: %+v", ls[0])
	}
}

// 原生 /v1/gemini:generateContent 直通路径（路由 endpoint=gemini）：请求体透传，只换模型名。
func TestGeminiNativePassthrough(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	var gotReq map[string]any
	var gotKey, gotPath string
	up := geminiUpstream(t, &gotReq, &gotKey, &gotPath)
	defer up.Close()

	seedProtocolModel(t, st, up.URL+"/v1beta", "gemini-2.5-flash", "gemini")
	// 把路由 endpoint 改为 gemini（seedProtocolModel 建的是 completions 路由）
	if err := st.DB.Exec("UPDATE route SET endpoint='gemini' WHERE name='gemini-2.5-flash-route'").Error; err != nil {
		t.Fatal(err)
	}

	reqBody := `{"model":"gemini-2.5-flash-route","contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/gemini:generateContent", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+vkToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	resp := rec.Result()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d — %s", resp.StatusCode, readAll(t, resp))
	}
	if gotPath != "/v1beta/models/gemini-2.5-flash:generateContent" {
		t.Fatalf("upstream path wrong: %s", gotPath)
	}
	// 直通：请求体保持 contents 形状（model 已换物理名）
	if _, has := gotReq["contents"]; !has {
		t.Fatalf("native body not passed through: %v", gotReq)
	}
	if gotReq["model"] != "gemini-2.5-flash" {
		t.Fatalf("model not rewritten: %v", gotReq["model"])
	}
	// 响应体原样透传（非 OpenAI 形状）
	if !strings.Contains(readAll(t, resp), `"candidates"`) {
		t.Fatal("native passthrough must not convert response body")
	}
}
