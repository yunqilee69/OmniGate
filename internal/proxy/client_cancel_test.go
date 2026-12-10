package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

// disconnectWriter 模拟已经断开的客户端连接：第一次写就失败（真实 net/http 在连接
// 关闭后正是如此）。用于锁定「写客户端失败 == 用户主动终止，不是上游故障」。
type disconnectWriter struct {
	header http.Header
	status int
}

func (w *disconnectWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *disconnectWriter) WriteHeader(code int) { w.status = code }

func (w *disconnectWriter) Write([]byte) (int, error) {
	return 0, errors.New("write: connection reset by peer")
}

func countBans(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var n int64
	if err := st.DB.Model(&store.ModelKeyBan{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func attemptsOf(t *testing.T, st *store.Store, requestID string) []store.RequestAttempt {
	t.Helper()
	var rows []store.RequestAttempt
	if err := st.DB.Where("request_id = ?", requestID).Order("attempt asc, id asc").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

// notifyWriter 在第一次写成功时发信号，保证「已经向客户端吐过数据」（committed）之后再取消。
type notifyWriter struct {
	http.ResponseWriter
	wrote chan struct{}
	once  sync.Once
}

func (w *notifyWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.once.Do(func() { close(w.wrote) })
	return n, err
}

func (w *notifyWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// 客户端在流式输出中途断开（用户点了「停止」）：终态必须是 canceled，
// 不是 error，也不能因写客户端失败而熔断模型密钥组合。
func TestClientCancelMidStreamRecordedAsCanceled(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		fl.Flush()
		select {
		case <-r.Context().Done(): // 客户端断开后上游连接被撤销，模拟真实上游行为
		case <-release:
		}
	}))
	defer up.Close()
	defer close(release) // 先放行上游 handler，再 Close（LIFO）
	setupSingleUpstream(t, st, up.URL, 5000)

	body, _ := json.Marshal(chatBody(true))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+vkToken)
	rec := httptest.NewRecorder()
	cw := &notifyWriter{ResponseWriter: rec, wrote: make(chan struct{})}

	done := make(chan struct{})
	go func() {
		h.ServeHTTP(cw, req)
		close(done)
	}()

	select {
	case <-cw.wrote:
	case <-time.After(5 * time.Second):
		t.Fatal("first chunk not forwarded to client")
	}
	cancel() // 用户主动终止

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return after client disconnect")
	}

	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("expect 1 log row, got %d", len(ls))
	}
	l := ls[0]
	if l.Status != "canceled" || l.ErrorCode != "client_disconnected" {
		t.Fatalf("client disconnect must be canceled, got %+v", l)
	}
	if l.Cost != 0 {
		t.Fatalf("canceled stream must not bill, cost=%v", l.Cost)
	}
	if n := countBans(t, st); n != 0 {
		t.Fatalf("client disconnect must not trip breaker, got %d ban rows", n)
	}
	ats := attemptsOf(t, st, l.RequestID)
	if len(ats) != 1 || ats[0].Status != "canceled" {
		t.Fatalf("attempt must be recorded as canceled, got %+v", ats)
	}
}

// 客户端在首字节之前断开：不得当成 connection_failed 继续换密钥重试，
// 也不得给模型密钥组合记一次熔断失败。
func TestClientCancelBeforeFirstByteNotRetried(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	release := make(chan struct{})
	hit := make(chan struct{}, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hit <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer up.Close()
	defer close(release)       // 先放行上游 handler，再 Close（LIFO）
	seedTwoKeys(t, st, up.URL) // 两个密钥：旧行为会继续换密钥重试

	body, _ := json.Marshal(chatBody(false))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+vkToken)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		h.ServeHTTP(rec, req)
		close(done)
	}()

	select {
	case <-hit:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream not called")
	}
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return after client disconnect")
	}

	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("expect 1 log row, got %d", len(ls))
	}
	l := ls[0]
	if l.Status != "canceled" || l.ErrorCode != "client_disconnected" {
		t.Fatalf("client disconnect before first byte must be canceled, got %+v", l)
	}
	if l.Retries != 0 {
		t.Fatalf("client disconnect must not trigger retries, got retries=%d", l.Retries)
	}
	if ats := attemptsOf(t, st, l.RequestID); len(ats) != 1 {
		t.Fatalf("client disconnect must stop after one attempt, got %d", len(ats))
	}
	if n := countBans(t, st); n != 0 {
		t.Fatalf("client disconnect must not trip breaker, got %d ban rows", n)
	}
}

// 写客户端失败（连接已断，但请求上下文还没来得及取消）：同样记 canceled。
func TestClientWriteFailureMidStreamRecordedAsCanceled(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for i := range 3 {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"c%d\"}}]}\n\n", i)
			fl.Flush()
		}
	}))
	defer up.Close()
	setupSingleUpstream(t, st, up.URL, 5000)

	body, _ := json.Marshal(chatBody(true))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+vkToken)

	h.ServeHTTP(&disconnectWriter{}, req)

	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("expect 1 log row, got %d", len(ls))
	}
	l := ls[0]
	if l.Status != "canceled" || l.ErrorCode != "client_disconnected" {
		t.Fatalf("write failure must be canceled, got %+v", l)
	}
	if n := countBans(t, st); n != 0 {
		t.Fatalf("write failure must not trip breaker, got %d ban rows", n)
	}
}

// 音频流式透传（二进制与 SSE）写客户端失败：同样是 canceled，且不得记熔断失败。
func TestAudioClientDisconnectRecordedAsCanceled(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		payload     string
	}{
		{"binary", "audio/mpeg", "fake-mpeg-bytes"},
		{"sse", "text/event-stream", "data: {\"type\":\"speech.audio.delta\",\"audio\":\"QQ==\"}\n\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, h, vkToken := newTestStackWithVK(t)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				fmt.Fprint(w, tc.payload)
			}))
			defer up.Close()
			seedAudioRoute(t, st, up.URL, "speak-cancel-"+tc.name, "tts", "tts-"+tc.name, store.Model{})

			body, _ := json.Marshal(map[string]any{"model": "speak-cancel-" + tc.name, "input": "hi", "voice": "alloy"})
			req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+vkToken)

			h.ServeHTTP(&disconnectWriter{}, req)

			ls := logs(t, st)
			if len(ls) != 1 {
				t.Fatalf("expect 1 log row, got %d", len(ls))
			}
			l := ls[0]
			if l.Status != "canceled" || l.ErrorCode != "client_disconnected" {
				t.Fatalf("audio client disconnect must be canceled, got %+v", l)
			}
			if n := countBans(t, st); n != 0 {
				t.Fatalf("audio client disconnect must not trip breaker, got %d ban rows", n)
			}
		})
	}
}

// 原生协议（/v1/messages）流式写客户端失败：与 chat 同口径，记 canceled。
func TestNativeStreamClientDisconnectRecordedAsCanceled(t *testing.T) {
	st, h, vkToken := newTestStackWithVK(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n")
		fl.Flush()
	}))
	defer up.Close()

	p := store.Provider{Name: "claude-cancel", BaseURL: up.URL + "/v1", TimeoutMs: 5000}
	st.DB.Create(&p)
	m := store.Model{ProviderID: p.ID, Name: "claude", Protocol: "messages", Type: "chat"}
	st.DB.Create(&m)
	k := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-mc"}
	st.DB.Create(&k)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID})
	rt := store.Route{Name: "native-cancel", Endpoint: "messages"}
	st.DB.Create(&rt)
	st.DB.Create(&store.RouteTarget{RouteID: rt.ID, ModelID: m.ID, Weight: 1})

	body, _ := json.Marshal(map[string]any{
		"model": "native-cancel", "max_tokens": 16, "stream": true,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+vkToken)

	h.ServeHTTP(&disconnectWriter{}, req)

	ls := logs(t, st)
	if len(ls) != 1 {
		t.Fatalf("expect 1 log row, got %d", len(ls))
	}
	l := ls[0]
	if l.Status != "canceled" || l.ErrorCode != "client_disconnected" {
		t.Fatalf("native client disconnect must be canceled, got %+v", l)
	}
	if n := countBans(t, st); n != 0 {
		t.Fatalf("native client disconnect must not trip breaker, got %d ban rows", n)
	}
}
