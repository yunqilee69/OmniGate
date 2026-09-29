package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/cloudomni/omnigate/internal/store"
	"github.com/cloudomni/omnigate/internal/vkctx"
)

// VKAuthMiddleware 虚拟 key 鉴权中间件。
// 从 Authorization 头提取 Bearer token，验证并加载虚拟 key，注入到 context。
func VKAuthMiddleware(db *store.Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			if auth == "" {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeErr(w, 401, "missing_auth", "Authorization header required")
				return
			}

			// 提取 Bearer token
			parts := strings.SplitN(auth, " ", 2)
			if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
				writeErr(w, 401, "invalid_auth", "Authorization must be Bearer token")
				return
			}
			keyValue := strings.TrimSpace(parts[1])

			// 验证虚拟 key
			vk, err := db.CheckVKAuth(keyValue)
			if err != nil {
				switch err {
				case store.ErrVKNotFound:
					writeErr(w, 401, "invalid_key", "invalid virtual key")
				case store.ErrVKDisabled:
					writeErr(w, 403, "key_disabled", "virtual key is disabled")
				default:
					writeErr(w, 500, "auth_error", err.Error())
				}
				return
			}

			// 将虚拟 key 注入 context（vkctx 共享键，代理面同键读取）
			ctx := vkctx.With(r.Context(), vk)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// GetVKFromContext 从 context 中获取虚拟 key。
func GetVKFromContext(ctx context.Context) (*store.VirtualKey, bool) {
	return vkctx.From(ctx)
}

// VKRateLimitMiddleware 虚拟 key 限流中间件：每小时请求数 + 并发上限。
//
// 每小时请求数在放行后计数（被这道限制拒绝的不占配额，通过之后即使上游失败也计数）。
// 并发在进入时占槽，请求结束（含流式写完）才释放；被拒绝的不占槽。
// 两者都是进程内计数，进程重启清零，多实例各自计数。
func VKRateLimitMiddleware(l *vkLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			vk, ok := GetVKFromContext(r.Context())
			if !ok {
				writeErr(w, 500, "internal_error", "virtual key not found in context")
				return
			}

			release, ok := l.acquire(vk.ID, vk.ConcurrencyLimit)
			if !ok {
				w.Header().Set("X-Concurrency-Limit", formatInt64(vk.ConcurrencyLimit))
				writeErr(w, 429, "concurrency_exceeded", "too many concurrent requests")
				return
			}
			defer release()

			if !l.allowRPH(vk.ID, vk.RPHLimit) {
				w.Header().Set("X-RateLimit-Limit-Requests", formatInt64(vk.RPHLimit))
				writeErr(w, 429, "rate_limit_exceeded", "hourly request limit exceeded")
				return
			}
			l.recordRPH(vk.ID)

			next.ServeHTTP(w, r)
		})
	}
}

// VKBudgetMiddleware 虚拟 key 配额检查中间件（预检查）。
func VKBudgetMiddleware(db *store.Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			vk, ok := GetVKFromContext(r.Context())
			if !ok {
				writeErr(w, 500, "internal_error", "virtual key not found in context")
				return
			}

			// 检查配额
			if err := db.CheckVKBudget(vk); err != nil {
				if errors.Is(err, store.ErrVKBudgetExceeded) {
					limit, used := vk.MonthlyBudgetUSD, vk.MonthlyUsedUSD
					msg := "monthly budget exceeded"
					if errors.Is(err, store.ErrVKBudgetDay) {
						limit, used = vk.DailyBudgetUSD, vk.DailyUsedUSD
						msg = "daily budget exceeded"
					}
					w.Header().Set("X-Budget-Limit", formatFloat64(limit))
					w.Header().Set("X-Budget-Used", formatFloat64(used))
					writeErr(w, 402, "budget_exceeded", msg)
				} else {
					writeErr(w, 500, "budget_error", err.Error())
				}
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func formatInt64(v int64) string {
	if v == 0 {
		return "unlimited"
	}
	return strconv.FormatInt(v, 10)
}

func formatFloat64(v float64) string {
	if v == 0 {
		return "unlimited"
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}
