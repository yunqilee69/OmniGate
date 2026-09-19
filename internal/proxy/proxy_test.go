package proxy_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/api"
	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/proxy"
	"github.com/cloudomni/omnigate/internal/store"
)

func newTestStack(t *testing.T) (*store.Store, http.Handler) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	rt, err := config.NewRuntimeManager(st)
	if err != nil {
		t.Fatalf("init runtime: %v", err)
	}

	// Return handler without VK middleware for tests that don't use VK
	ph := proxy.New(st, rt)
	mux := http.NewServeMux()
	mux.Handle("/v1/", ph)
	return st, mux
}

func newTestStackWithVK(t *testing.T) (*store.Store, http.Handler, string) {
	t.Helper()
	st, h, vk, _ := newTestStackWithVKAndRuntime(t)
	return st, h, vk
}

func newTestStackWithVKAndRuntime(t *testing.T) (*store.Store, http.Handler, string, *config.RuntimeManager) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	rt, err := config.NewRuntimeManager(st)
	if err != nil {
		t.Fatalf("init runtime: %v", err)
	}

	vk := &store.VirtualKey{
		Name:           "test-key",
		Status:         "active",
		RPMLimit:       0,
		TotalBudgetUSD: 0,
		AllowedRoutes:  "[]",
	}
	if err := st.CreateVirtualKey(vk); err != nil {
		t.Fatalf("create test virtual key: %v", err)
	}
	ph := proxy.New(st, rt)
	return st, api.New(st, rt, api.AdminAuth{}, ph, ph).Router(), vk.KeyValue, rt
}

func chatBody(stream bool) map[string]any {
	return map[string]any{
		"model":    "glm-pool",
		"stream":   stream,
		"messages": []map[string]any{{"role": "user", "content": "hello"}},
	}
}

func post(t *testing.T, h http.Handler, body any) *http.Response {
	return postWithAuth(t, h, body, "")
}

func postWithAuth(t *testing.T, h http.Handler, body any, vkToken string) *http.Response {
	t.Helper()
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(buf))
	req.Header.Set("Content-Type", "application/json")
	if vkToken != "" {
		req.Header.Set("Authorization", "Bearer "+vkToken)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result()
}

func logs(t *testing.T, st *store.Store) []store.RequestLog {
	t.Helper()
	var out []store.RequestLog
	if err := st.DB.Order("id").Find(&out).Error; err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNonStreamRoutingAndStats(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		time.Sleep(2 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"hi from A"}}],"usage":{"prompt_tokens":100,"completion_tokens":50}}`)
	}))
	defer upA.Close()
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		time.Sleep(2 * time.Millisecond)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"hi from B"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer upB.Close()

	pA := store.Provider{Name: "zhipu", BaseURL: upA.URL}
	st.DB.Create(&pA)
	mA := store.Model{ProviderID: pA.ID, Name: "glm-4.6", InputPrice: 10, OutputPrice: 20}
	st.DB.Create(&mA)
	kA := store.ApiKey{ProviderID: pA.ID, KeyValue: "sk-x", Status: "active"}
	st.DB.Create(&kA)
	st.DB.Create(&store.ModelKey{ModelID: mA.ID, KeyID: kA.ID})

	pB := store.Provider{Name: "other", BaseURL: upB.URL}
	st.DB.Create(&pB)
	mB := store.Model{ProviderID: pB.ID, Name: "glm-4.5-flash", InputPrice: 1, OutputPrice: 2}
	st.DB.Create(&mB)
	kB := store.ApiKey{ProviderID: pB.ID, KeyValue: "sk-y", Status: "active"}
	st.DB.Create(&kB)
	st.DB.Create(&store.ModelKey{ModelID: mB.ID, KeyID: kB.ID})

	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: mA.ID, Weight: 7})
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: mB.ID, Weight: 3})

	counts := map[string]int{}
	const n = 1000
	for i := 0; i < n; i++ {
		resp := postWithAuth(t, h, chatBody(false), vkToken)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		b, _ := io.ReadAll(resp.Body)
		switch {
		case strings.Contains(string(b), "from A"):
			counts["A"]++
		case strings.Contains(string(b), "from B"):
			counts["B"]++
		}
	}
	if counts["A"] < 640 || counts["A"] > 760 {
		t.Fatalf("7:3 split broken: %v", counts)
	}
	all := logs(t, st)
	if len(all) != n {
		t.Fatalf("expect %d log rows, got %d", n, len(all))
	}
	var sumPrompt, sumCompletion int
	var cost float64
	for _, l := range all {
		if l.Status != "success" || l.TokensEstimated {
			t.Fatalf("bad log row: %+v", l)
		}
		sumPrompt += l.PromptTokens
		sumCompletion += l.CompletionTokens
		cost += l.Cost
		if l.TTFTMs < 1 || l.TotalMs < l.TTFTMs {
			t.Fatalf("timing missing: %+v", l)
		}
		if l.Model != "glm-4.6" && l.Model != "glm-4.5-flash" {
			t.Fatalf("bad model in log: %+v", l)
		}
	}
	// 期望值: A 次数 * (100p+50c) + B 次数 * (10p+5c)
	want := float64(counts["A"])*(100*10+50*20)/1e6 + float64(counts["B"])*(10*1+5*2)/1e6
	if cost < want*0.999 || cost > want*1.001 {
		t.Fatalf("cost mismatch: got %v want %v", cost, want)
	}
	if sumPrompt == 0 || sumCompletion == 0 {
		t.Fatalf("tokens missing: %d %d", sumPrompt, sumCompletion)
	}
}

func TestStreamPassthroughAndUsage(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["model"] != "m0" {
			w.WriteHeader(500)
			fmt.Fprint(w, `{"error":"wrong model"}`)
			return
		}
		if _, ok := req["stream_options"]; !ok {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"stream_options not injected"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		time.Sleep(30 * time.Millisecond)
		for _, s := range []string{
			`data: {"choices":[{"delta":{"content":"你好"}}]}`,
			`data: {"choices":[{"delta":{"content":"世界"}}]}`,
			`data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":6}}`,
			`data: [DONE]`,
		} {
			fmt.Fprintln(w, s)
			fmt.Fprintln(w)
			fl.Flush()
		}
	}))
	defer up.Close()

	p := store.Provider{Name: "zhipu", BaseURL: up.URL}
	st.DB.Create(&p)
	m := store.Model{ProviderID: p.ID, Name: "m0", InputPrice: 10, OutputPrice: 20}
	st.DB.Create(&m)
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-s", Status: "active"}
	st.DB.Create(&k)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})

	resp := postWithAuth(t, h, chatBody(true), vkToken)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, string(body))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type %q", ct)
	}
	b, _ := io.ReadAll(resp.Body)
	sb := string(b)
	if !strings.Contains(sb, "你好") || !strings.Contains(sb, "[DONE]") {
		t.Fatalf("stream body wrong: %q", sb)
	}
	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("expect 1 log, got %d", len(ls))
	}
	l := ls[0]
	if !l.IsStream || l.PromptTokens != 12 || l.CompletionTokens != 6 || l.TokensEstimated {
		t.Fatalf("stream log wrong: %+v", l)
	}
	wantCost := (12*10 + 6*20) / 1e6
	if l.Cost < wantCost*0.999 || l.Cost > wantCost*1.001 {
		t.Fatalf("cost %v want %v", l.Cost, wantCost)
	}
	if l.TTFTMs < 20 || l.TotalMs < l.TTFTMs {
		t.Fatalf("timing missing: %+v", l)
	}
}

func TestStreamEstimationWithoutUsage(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"abcdefgh\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer up.Close()

	p := store.Provider{Name: "zhipu", BaseURL: up.URL}
	st.DB.Create(&p)
	m := store.Model{ProviderID: p.ID, Name: "m0"}
	st.DB.Create(&m)
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-e", Status: "active"}
	st.DB.Create(&k)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})

	resp := postWithAuth(t, h, chatBody(true), vkToken)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	ls := logs(t, st)
	l := ls[0]
	if !l.TokensEstimated || l.CompletionTokens != 2 { // 8 chars / 4
		t.Fatalf("estimation wrong: %+v", l)
	}
	if l.PromptTokens != 1 { // "hello" 5 chars / 4
		t.Fatalf("prompt estimation wrong: %+v", l)
	}
}

// TestStreamHangCloseNotSuccess 上游只吐了半截（无 [DONE]、无最终 usage）就关连接，
// 不得因已有 prompt/completion 估算而记 success 并计费。
func TestStreamHangCloseNotSuccess(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		fl.Flush()
	}))
	defer up.Close()

	p := store.Provider{Name: "zhipu", BaseURL: up.URL, TimeoutMs: 3000}
	st.DB.Create(&p)
	m := store.Model{ProviderID: p.ID, Name: "m0", InputPrice: 10, OutputPrice: 20}
	st.DB.Create(&m)
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-h", Status: "active"}
	st.DB.Create(&k)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})

	resp := postWithAuth(t, h, chatBody(true), vkToken)
	if resp.StatusCode != 200 {
		t.Fatalf("committed stream status %d", resp.StatusCode)
	}
	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("expect 1 log, got %d", len(ls))
	}
	l := ls[0]
	if l.Status != "error" || l.ErrorCode != "stream_broken" {
		t.Fatalf("truncated stream must be stream_broken, got %+v", l)
	}
	if l.Cost != 0 {
		t.Fatalf("truncated stream must not bill, cost=%v", l.Cost)
	}
}

func TestFailoverOn500(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(500)
		fmt.Fprint(w, `{"error":"boom"}`)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer good.Close()

	p := store.Provider{Name: "zhipu", BaseURL: bad.URL}
	st.DB.Create(&p)
	mBad := store.Model{ProviderID: p.ID, Name: "bad"}
	st.DB.Create(&mBad)
	kBad := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-1", Status: "active"}
	st.DB.Create(&kBad)
	st.DB.Create(&store.ModelKey{ModelID: mBad.ID, KeyID: kBad.ID})

	pGood := store.Provider{Name: "good-prov", BaseURL: good.URL}
	st.DB.Create(&pGood)
	mGood := store.Model{ProviderID: pGood.ID, Name: "good"}
	st.DB.Create(&mGood)
	kGood := store.ApiKey{ProviderID: pGood.ID, KeyValue: "sk-2", Status: "active"}
	st.DB.Create(&kGood)
	st.DB.Create(&store.ModelKey{ModelID: mGood.ID, KeyID: kGood.ID})

	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: mBad.ID, Weight: 999})
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: mGood.ID, Weight: 1})

	resp := postWithAuth(t, h, chatBody(false), vkToken)
	if resp.StatusCode != 200 {
		t.Fatalf("failover should succeed, got %d", resp.StatusCode)
	}
	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("expect 1 log row (updated from pending), got %d", len(ls))
	}
	l := ls[0]
	if l.Status != "success" || l.Retries != 1 {
		t.Fatalf("final must be success with retries=1: %+v", l)
	}
	if l.Model != "good" {
		t.Fatalf("final attempt should land on good model: %+v", l)
	}
}

func TestModelHopLimitExhaustsKeys(t *testing.T) {
	st, h, vkToken, rtMgr := newTestStackWithVKAndRuntime(t)
	if err := rtMgr.Update(map[string]json.RawMessage{"breaker.max_hops": json.RawMessage(`2`)}); err != nil {
		t.Fatal(err)
	}

	seen := map[string]int{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		seen[auth]++
		w.WriteHeader(500)
		fmt.Fprint(w, `{"error":"down"}`)
	}))
	defer up.Close()

	p := store.Provider{Name: "zhipu", BaseURL: up.URL, TimeoutMs: 3000}
	st.DB.Create(&p)
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	for i, name := range []string{"m1", "m2", "m3", "m4", "m5"} {
		m := store.Model{ProviderID: p.ID, Name: name}
		st.DB.Create(&m)
		kA := store.ApiKey{ProviderID: p.ID, KeyValue: fmt.Sprintf("sk-%d-a", i+1), Status: "active"}
		kB := store.ApiKey{ProviderID: p.ID, KeyValue: fmt.Sprintf("sk-%d-b", i+1), Status: "active"}
		st.DB.Create(&kA)
		st.DB.Create(&kB)
		st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: kA.ID})
		st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: kB.ID})
		st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})
	}

	resp := postWithAuth(t, h, chatBody(false), vkToken)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expect 502 after 2 model hops, got %d", resp.StatusCode)
	}
	if len(seen) != 4 {
		t.Fatalf("2 model hops × 2 keys = 4 attempts, got %d keys: %v", len(seen), seen)
	}
	var log store.RequestLog
	st.DB.Order("id DESC").First(&log)
	if log.Retries != 3 {
		t.Fatalf("retries should be 3 (4 attempts, 3 prior fails), got %d", log.Retries)
	}
	var attempts []store.RequestAttempt
	st.DB.Where("request_id = ?", log.RequestID).Find(&attempts)
	if len(attempts) != 4 {
		t.Fatalf("expect 4 attempt rows, got %d", len(attempts))
	}
	models := map[string]int{}
	for _, a := range attempts {
		models[a.Model]++
	}
	if len(models) != 2 {
		t.Fatalf("max_hops=2 should touch 2 models, got %v", models)
	}
	for name, n := range models {
		if n != 2 {
			t.Fatalf("model %s should exhaust both keys, got %d", name, n)
		}
	}
}

func TestAllAttemptsFail(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(500)
		fmt.Fprint(w, `{"error":"down"}`)
	}))
	defer up.Close()

	p := store.Provider{Name: "zhipu", BaseURL: up.URL, TimeoutMs: 5000}
	st.DB.Create(&p)
	m := store.Model{ProviderID: p.ID, Name: "m0"}
	st.DB.Create(&m)
	for i := 0; i < 5; i++ {
		k := store.ApiKey{ProviderID: p.ID, KeyValue: fmt.Sprintf("sk-f%d", i), Status: "active"}
		st.DB.Create(&k)
		st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})
	}
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})

	resp := postWithAuth(t, h, chatBody(false), vkToken)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expect 502, got %d", resp.StatusCode)
	}
	ls := logs(t, st)
	if len(ls) != 1 { // pending row updated, no separate per-attempt rows
		t.Fatalf("expect 1 log row, got %d", len(ls))
	}
	l := ls[0]
	// 单模型 hop 会耗尽该模型全部密钥（5 把），retries 记中间失败次数。
	if l.Status != "error" || l.ErrorCode != "500" || l.Retries != 4 {
		t.Fatalf("final log wrong: %+v", l)
	}
	var attempts []store.RequestAttempt
	st.DB.Where("request_id = ?", l.RequestID).Find(&attempts)
	if len(attempts) != 5 {
		t.Fatalf("one model hop must exhaust all 5 keys, got %d attempts", len(attempts))
	}
}

func TestTimeoutTransfer(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(500 * time.Millisecond)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"late"}}]}`)
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"fast"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer fast.Close()

	p := store.Provider{Name: "zhipu", BaseURL: slow.URL, TimeoutMs: 80}
	st.DB.Create(&p)
	mSlow := store.Model{ProviderID: p.ID, Name: "slow"}
	st.DB.Create(&mSlow)
	kSlow := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-t", Status: "active"}
	st.DB.Create(&kSlow)
	st.DB.Create(&store.ModelKey{ModelID: mSlow.ID, KeyID: kSlow.ID})

	p2 := store.Provider{Name: "fast", BaseURL: fast.URL, TimeoutMs: 5000}
	st.DB.Create(&p2)
	mFast := store.Model{ProviderID: p2.ID, Name: "fastm"}
	st.DB.Create(&mFast)
	kFast := store.ApiKey{ProviderID: p2.ID, KeyValue: "sk-t2", Status: "active"}
	st.DB.Create(&kFast)
	st.DB.Create(&store.ModelKey{ModelID: mFast.ID, KeyID: kFast.ID})

	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: mSlow.ID, Weight: 999})
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: mFast.ID, Weight: 1})

	resp := postWithAuth(t, h, chatBody(false), vkToken)
	if resp.StatusCode != 200 {
		t.Fatalf("timeout should transfer to fast, got %d", resp.StatusCode)
	}
	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("expect 1 log row (updated from pending), got %d", len(ls))
	}
	l := ls[0]
	if l.Model != "fastm" || l.Status != "success" || l.Retries != 1 {
		t.Fatalf("final must succeed on fastm: %+v", l)
	}
}

func TestAllBackendsUnavailable(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	p := store.Provider{Name: "zhipu", BaseURL: "http://127.0.0.1:1"}
	st.DB.Create(&p)
	m := store.Model{ProviderID: p.ID, Name: "m0"}
	st.DB.Create(&m)
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-x", Status: "active"}
	st.DB.Create(&k)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})
	st.DB.Create(&store.ModelKeyBan{ModelID: m.ID, KeyID: k.ID, Status: "perm_banned", BanReason: "连续3次超时"})
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})

	resp := postWithAuth(t, h, chatBody(false), vkToken)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expect 503, got %d", resp.StatusCode)
	}
	b, _ := io.ReadAll(resp.Body)
	var errObj map[string]any
	_ = json.Unmarshal(b, &errObj)
	detail := errObj["error"].(map[string]any)["detail"].([]any)
	d0 := detail[0].(map[string]any)
	if d0["model"] != "m0" || d0["status"] != "disabled" {
		t.Fatalf("detail wrong: %v", detail)
	}
	ls := logs(t, st)
	if ls[0].ErrorCode != "all_backends_unavailable" {
		t.Fatalf("log wrong: %+v", ls[0])
	}
}

func TestClientErrorPassthrough(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"error":{"message":"bad param"}}`)
	}))
	defer up.Close()

	p := store.Provider{Name: "zhipu", BaseURL: up.URL}
	st.DB.Create(&p)
	m := store.Model{ProviderID: p.ID, Name: "m0"}
	st.DB.Create(&m)
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-c", Status: "active"}
	st.DB.Create(&k)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})

	resp := postWithAuth(t, h, chatBody(false), vkToken)
	if resp.StatusCode != 400 {
		t.Fatalf("expect 400 passthrough, got %d", resp.StatusCode)
	}
	ls := logs(t, st)
	if ls[0].Status != "client_error" || ls[0].ErrorCode != "400" || ls[0].Retries != 0 {
		t.Fatalf("log wrong: %+v", ls[0])
	}
}

func TestUnknownRoute(t *testing.T) {
	_, h, vkToken := newTestStackWithVK(t)
	body := chatBody(false)
	body["model"] = "nope"
	resp := postWithAuth(t, h, body, vkToken)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expect 404, got %d", resp.StatusCode)
	}
}

func TestProviderModelDirect(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	var gotModel string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer up.Close()

	p := store.Provider{Name: "openrouter", BaseURL: up.URL, TimeoutMs: 3000}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := store.Model{ProviderID: p.ID, Name: "anthropic/claude-3.5-sonnet", Protocol: "completions"}
	if err := st.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-or", Status: "active"}
	if err := st.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID}).Error; err != nil {
		t.Fatal(err)
	}

	body := map[string]any{
		"model":    "openrouter/anthropic/claude-3.5-sonnet",
		"messages": []map[string]any{{"role": "user", "content": "hello"}},
	}
	resp := postWithAuth(t, h, body, vkToken)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d — %s", resp.StatusCode, readAll(t, resp))
	}
	if gotModel != "anthropic/claude-3.5-sonnet" {
		t.Fatalf("upstream model = %q, want physical name", gotModel)
	}
	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("logs = %d", len(ls))
	}
	if ls[0].Route != "openrouter/anthropic/claude-3.5-sonnet" {
		t.Fatalf("log route = %q", ls[0].Route)
	}
	if ls[0].Model != "anthropic/claude-3.5-sonnet" || ls[0].Provider != "openrouter" {
		t.Fatalf("log model/provider = %s/%s", ls[0].Provider, ls[0].Model)
	}
}

func TestProviderModelDirectAllBackendsLogsTarget(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	p := store.Provider{Name: "SeekAI", BaseURL: "http://127.0.0.1:1", TimeoutMs: 3000}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := store.Model{ProviderID: p.ID, Name: "deepseek-v4-flash-vision-exp", Protocol: "completions"}
	if err := st.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-x", Status: "active"}
	if err := st.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.ModelKeyBan{ModelID: m.ID, KeyID: k.ID, Status: "perm_banned", BanReason: "403"}).Error; err != nil {
		t.Fatal(err)
	}

	body := map[string]any{
		"model":    "SeekAI/deepseek-v4-flash-vision-exp",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}
	resp := postWithAuth(t, h, body, vkToken)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expect 503, got %d — %s", resp.StatusCode, readAll(t, resp))
	}
	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("logs = %d, want 1", len(ls))
	}
	if ls[0].ErrorCode != "all_backends_unavailable" {
		t.Fatalf("error_code = %q", ls[0].ErrorCode)
	}
	if ls[0].Route != "SeekAI/deepseek-v4-flash-vision-exp" {
		t.Fatalf("route = %q", ls[0].Route)
	}
	if ls[0].Provider != "SeekAI" || ls[0].Model != "deepseek-v4-flash-vision-exp" {
		t.Fatalf("provider/model = %s/%s", ls[0].Provider, ls[0].Model)
	}
}

func TestProviderModelDirectUnknown(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	p := store.Provider{Name: "zhipu", BaseURL: "http://127.0.0.1:1"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	body := chatBody(false)
	body["model"] = "zhipu/nope"
	resp := postWithAuth(t, h, body, vkToken)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expect 404, got %d", resp.StatusCode)
	}
}

func TestProviderModelDirectDeniedByVKAllowlist(t *testing.T) {
	st, h, _ := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer up.Close()
	p := store.Provider{Name: "zhipu", BaseURL: up.URL, TimeoutMs: 3000}
	st.DB.Create(&p)
	m := store.Model{ProviderID: p.ID, Name: "glm-4.6"}
	st.DB.Create(&m)
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-z", Status: "active"}
	st.DB.Create(&k)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})

	denied := &store.VirtualKey{
		Name:          "restricted",
		Status:        "active",
		AllowedRoutes: `[99999]`,
	}
	if err := st.CreateVirtualKey(denied); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{
		"model":    "zhipu/glm-4.6",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}
	resp := postWithAuth(t, h, body, denied.KeyValue)
	if resp.StatusCode != 403 {
		t.Fatalf("restricted VK must not bypass allowlist via provider/model, got %d — %s", resp.StatusCode, readAll(t, resp))
	}
}

func setupSingleUpstream(t *testing.T, st *store.Store, url string, timeoutMs int) {
	t.Helper()
	p := store.Provider{Name: "zhipu", BaseURL: url, TimeoutMs: timeoutMs}
	st.DB.Create(&p)
	m := store.Model{ProviderID: p.ID, Name: "m0"}
	st.DB.Create(&m)
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-to", Status: "active"}
	st.DB.Create(&k)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})
	rt := store.Route{Name: "glm-pool"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})
}

// 流式请求：响应头已到但首字节数据慢于 provider 超时 → 必须记为 timeout（而非 stream_setup_failed）
func TestStreamFirstByteTimeout(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(500 * time.Millisecond)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"late\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer up.Close()
	setupSingleUpstream(t, st, up.URL, 80)

	resp := postWithAuth(t, h, chatBody(true), vkToken)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expect 502 after timeout exhaustion, got %d", resp.StatusCode)
	}
	ls := logs(t, st)
	if len(ls) == 0 {
		t.Fatal("expect at least 1 log row")
	}
	for i, l := range ls {
		if l.Status != "error" || l.ErrorCode != "timeout" {
			t.Fatalf("attempt #%d must be timeout, got %+v", i, l)
		}
	}
}

// 流式请求：首字节立即到达后，总时长超过 provider 超时的长流必须存活到完成
func TestStreamLongOutputSurvivesTimeout(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for i := 0; i < 6; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk%d \"}}]}\n\n", i)
			fl.Flush()
			time.Sleep(100 * time.Millisecond)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	defer up.Close()
	setupSingleUpstream(t, st, up.URL, 250)

	resp := postWithAuth(t, h, chatBody(true), vkToken)
	if resp.StatusCode != 200 {
		t.Fatalf("long stream should survive, got %d", resp.StatusCode)
	}
	sb := readAll(t, resp)
	for i := 0; i < 6; i++ {
		if !strings.Contains(sb, fmt.Sprintf("chunk%d", i)) {
			t.Fatalf("missing chunk%d in stream: %q", i, sb)
		}
	}
	if !strings.Contains(sb, "[DONE]") {
		t.Fatalf("stream not completed: %q", sb)
	}
	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("expect 1 log row, got %d", len(ls))
	}
	if ls[0].Status != "success" || ls[0].TotalMs < 500 {
		t.Fatalf("long stream must succeed with total>=500ms: %+v", ls[0])
	}
}

// 非流式请求：响应头已到但 body 慢于 provider 超时 → 必须记为 timeout（而非 read_failed）
func TestNonStreamBodyTimeout(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(500 * time.Millisecond)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"late"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer up.Close()
	setupSingleUpstream(t, st, up.URL, 80)

	resp := postWithAuth(t, h, chatBody(false), vkToken)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expect 502 after timeout exhaustion, got %d", resp.StatusCode)
	}
	ls := logs(t, st)
	if len(ls) == 0 {
		t.Fatal("expect at least 1 log row")
	}
	for i, l := range ls {
		if l.Status != "error" || l.ErrorCode != "timeout" {
			t.Fatalf("attempt #%d must be timeout, got %+v", i, l)
		}
	}
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func decodeJSONBody(r *http.Request, v *map[string]any) error {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
