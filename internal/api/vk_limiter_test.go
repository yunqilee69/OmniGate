package api

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

// TestVKLimiterRPH 表驱动：未达上限放行、达到上限拒绝、limit<=0 不限流。
func TestVKLimiterRPH(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	tests := []struct {
		name   string
		limit  int64
		record int
		want   bool
	}{
		{"unlimited", 0, 100, true},
		{"under limit", 10, 5, true},
		{"at limit", 10, 10, false},
		{"over limit", 10, 11, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &vkLimiter{now: func() time.Time { return base }, counts: make(map[int64]int64), inflight: make(map[int64]int64)}
			for range tt.record {
				l.recordRPH(1)
			}
			if got := l.allowRPH(1, tt.limit); got != tt.want {
				t.Errorf("allowRPH(vk=1, limit=%d) = %v, want %v", tt.limit, got, tt.want)
			}
		})
	}
}

// TestVKLimiterHourRollover 跨小时窗口自动重置；不同密钥计数相互隔离。
func TestVKLimiterHourRollover(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	l := &vkLimiter{now: func() time.Time { return base }, counts: make(map[int64]int64), inflight: make(map[int64]int64)}

	for range 3 {
		l.recordRPH(1)
	}
	if l.allowRPH(1, 3) {
		t.Fatal("3 records at limit 3 must be denied")
	}
	if !l.allowRPH(2, 3) {
		t.Fatal("vk 2 has no records, must be allowed")
	}

	l.now = func() time.Time { return base.Add(61 * time.Minute) }
	if !l.allowRPH(1, 3) {
		t.Fatal("new hour window must reset counts")
	}
	l.recordRPH(1)
	if l.allowRPH(1, 1) {
		t.Fatal("1 record at limit 1 must be denied")
	}
}

// TestVKLimiterConcurrency 并发槽占满后拒绝，释放后恢复；limit<=0 不占槽。
func TestVKLimiterConcurrency(t *testing.T) {
	l := newVKLimiter()
	release, ok := l.acquire(1, 2)
	if !ok {
		t.Fatal("first slot must be acquired")
	}
	release2, ok := l.acquire(1, 2)
	if !ok {
		t.Fatal("second slot must be acquired")
	}
	if _, ok := l.acquire(1, 2); ok {
		t.Fatal("third slot must be denied")
	}
	if _, ok := l.acquire(2, 2); !ok {
		t.Fatal("another key must not share the slot")
	}
	release()
	release() // 重复释放不得把计数打成负数
	if _, ok := l.acquire(1, 2); !ok {
		t.Fatal("released slot must be reusable")
	}
	release2()

	if _, ok := l.acquire(1, 0); !ok {
		t.Fatal("limit 0 must not constrain")
	}
}

// TestVKRateLimitMiddlewareRejects 每小时 2 次：前 2 个放行，第 3 个 429 并带上限头。
func TestVKRateLimitMiddlewareRejects(t *testing.T) {
	h, st, _ := newTestServerWithStore(t)
	vk := &store.VirtualKey{Name: "limited", Status: "active", RPHLimit: 2}
	if err := st.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if rec := doV1(t, h, "GET", "/v1/models", nil, vk.KeyValue); rec.Code != http.StatusOK {
			t.Fatalf("request %d should pass, got %d", i+1, rec.Code)
		}
	}
	rec := doV1(t, h, "GET", "/v1/models", nil, vk.KeyValue)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd request should be 429, got %d", rec.Code)
	}
	if got := rec.Header().Get("X-RateLimit-Limit-Requests"); got != "2" {
		t.Fatalf("X-RateLimit-Limit-Requests = %q, want %q", got, "2")
	}
}

// TestVKConcurrencyMiddlewareRejects 并发上限 1：第一个请求停在 handler 里不返回，
// 第二个必须 429。用一个会阻塞的 handler 而不是 /v1/models——models 立刻返回，
// 槽在第二个请求发出前就已经释放了，测不到并发。
func TestVKConcurrencyMiddlewareRejects(t *testing.T) {
	_, st, _ := newTestServerWithStore(t)
	vk := &store.VirtualKey{Name: "narrow", Status: "active", ConcurrencyLimit: 1}
	if err := st.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	h := VKAuthMiddleware(st)(VKRateLimitMiddleware(newVKLimiter())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-entered:
		default:
			close(entered)
		}
		<-release
		w.WriteHeader(http.StatusOK)
	})))

	var holder *httptest.ResponseRecorder
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		holder = doV1(t, h, "GET", "/v1/chat/completions", nil, vk.KeyValue)
	}()
	<-entered

	rec := doV1(t, h, "GET", "/v1/chat/completions", nil, vk.KeyValue)
	close(release)
	wg.Wait()

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request: got %d, want 429", rec.Code)
	}
	if got := rec.Header().Get("X-Concurrency-Limit"); got != "1" {
		t.Fatalf("X-Concurrency-Limit = %q, want 1", got)
	}
	if holder.Code != http.StatusOK {
		t.Fatalf("holder request: got %d, want 200", holder.Code)
	}
}

// TestVKRateLimitUnlimited 每小时与并发都为 0 时不受限。
func TestVKRateLimitUnlimited(t *testing.T) {
	h, _, vkToken := newTestServerWithStore(t)
	for i := 0; i < 5; i++ {
		if rec := doV1(t, h, "GET", "/v1/models", nil, vkToken); rec.Code != http.StatusOK {
			t.Fatalf("unlimited request %d should pass, got %d", i+1, rec.Code)
		}
	}
}
