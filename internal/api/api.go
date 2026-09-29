// Package api 实现管理面 REST API 与代理面入口（M1：实体 CRUD + 配置 + 健康）。
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/cloudomni/omnigate/internal/autostart"
	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/store"
	"github.com/cloudomni/omnigate/internal/update"
	"github.com/cloudomni/omnigate/internal/webui"
)

// Server 管理面 HTTP 服务。
type Server struct {
	store        *store.Store
	rt           *config.RuntimeManager
	auth         AdminAuth
	sessions     *sessionStore
	chat         ChatPlane
	typed        TypedPlane
	vkHandler    *VirtualKeyHandler
	vkLimiter    *vkLimiter
	upd          *update.Checker
	autostartCmd func() (autostart.Command, error)
}

// ChatPlane chat 端点族（/v1/chat/completions、/v1/messages、/v1/responses、/v1/gemini:*）+ MCP 的代理处理器集合。
type ChatPlane interface {
	http.Handler
	Messages(w http.ResponseWriter, r *http.Request)
	Responses(w http.ResponseWriter, r *http.Request)
	Gemini(w http.ResponseWriter, r *http.Request)
	Mcp(w http.ResponseWriter, r *http.Request)
}

// TypedPlane 非 chat 端点族（embeddings/rerank/images/audio/video）的代理处理器集合。
type TypedPlane interface {
	Embeddings(w http.ResponseWriter, r *http.Request)
	Rerank(w http.ResponseWriter, r *http.Request)
	Images(w http.ResponseWriter, r *http.Request)
	Speech(w http.ResponseWriter, r *http.Request)
	Transcriptions(w http.ResponseWriter, r *http.Request)
	Videos(w http.ResponseWriter, r *http.Request)
	GetVideo(w http.ResponseWriter, r *http.Request)
	DownloadVideo(w http.ResponseWriter, r *http.Request)
}

// Option 注入可选依赖。用可选参数而非必填参数，是为了不让既有调用点（测试辅助函数等）
// 为了新增能力全部改签名。
type Option func(*Server)

// WithUpdater 注入版本更新检查器。不注入时 /api/version 只返回本机版本、更新接口返回 503
// （测试与只关心代理面的场景无需构造网络依赖）。
func WithUpdater(u *update.Checker) Option { return func(s *Server) { s.upd = u } }

// WithAutostartCommand 注入自启命令构造器。main 注入时会带上本实例真实生效的
// --db/--config/--log（API 通道与 CLI 通道据此产出一致的 ExecStart）；不注入时退化为
// 只带数据库路径的默认构造，供测试使用。
func WithAutostartCommand(fn func() (autostart.Command, error)) Option {
	return func(s *Server) { s.autostartCmd = fn }
}

// New 构造管理面服务。auth 为启动层静态鉴权配置（详见 AdminAuth）；
// chat 为 chat 端点族处理器，typed 为 embeddings/rerank/images/audio/video 处理器（均可为 nil，测试场景）。
func New(st *store.Store, rt *config.RuntimeManager, auth AdminAuth, chat ChatPlane, typed TypedPlane, opts ...Option) *Server {
	s := &Server{store: st, rt: rt, auth: auth, sessions: newSessionStore(), chat: chat, typed: typed,
		vkHandler: NewVirtualKeyHandler(st, func() int { return rt.Snapshot().QuotaWarnPct }),
		vkLimiter: newVKLimiter()}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Router 组装全部 HTTP 路由。
func (s *Server) Router() http.Handler {
	r := chi.NewRouter()

	r.Use(corsMiddleware)

	// 公开端点：登录页引导与凭据校验，不经过 authMW
	r.Get("/api/auth-info", s.handleAuthInfo)
	r.Post("/api/login", s.handleLogin)

	r.Route("/api", func(ar chi.Router) {
		ar.Use(s.authMW)
		ar.Get("/health", s.getHealth)
		ar.Get("/version", s.getVersion)
		ar.Post("/update/apply", s.postUpdateApply)
		ar.Get("/settings", s.getSettings)
		ar.Put("/settings", s.putSettings)
		ar.Get("/settings/autostart", s.getAutostart)
		ar.Put("/settings/autostart", s.putAutostart)

		ar.Get("/stats/overview", s.getStatsOverview)
		ar.Get("/stats/breakdown", s.getStatsBreakdown)
		ar.Get("/stats/vk", s.GetVKStats)
		ar.Get("/stats/timeseries", s.getStatsTimeseries)
		ar.Get("/logs", s.getLogs)
		ar.Get("/logs/routes", s.getLogRoutes)
		ar.Get("/logs/{request_id}/attempts", s.getLogAttempts)
		ar.Get("/logs/{request_id}/content", s.getLogContent)
		ar.Get("/logs/{request_id}", s.getLogByID)

		ar.Post("/maintenance/cleanup", s.postMaintenanceCleanup)
		ar.Post("/maintenance/clear-logs", s.postMaintenanceClearLogs)
		ar.Post("/maintenance/clear-stats", s.postMaintenanceClearStats)
		ar.Post("/logout", s.handleLogout)

		ar.Route("/providers", func(er chi.Router) {
			er.Get("/", s.listProviders)
			er.Post("/", s.createProvider)
			er.Post("/fetch-models", s.fetchProviderModels)
			er.Get("/export", s.exportProviders)
			er.Post("/import", s.importProviders)
			er.Route("/{id}", func(ir chi.Router) {
				ir.Put("/", s.updateProvider)
				ir.Delete("/", s.deleteProvider)
				ir.Post("/test", s.testProvider)
			})
		})
		ar.Route("/keys", func(er chi.Router) {
			er.Get("/", s.listKeys)
			er.Post("/", s.createKeys)
			er.Route("/{id}", func(ir chi.Router) {
				ir.Put("/", s.updateKey)
				ir.Delete("/", s.deleteKey)
			})
		})
		ar.Route("/models", func(er chi.Router) {
			er.Get("/", s.listModels)
			er.Post("/", s.createModel)
			er.Post("/test-by-name", s.testModelKeysByName)
			er.Route("/{id}", func(ir chi.Router) {
				ir.Put("/", s.updateModel)
				ir.Delete("/", s.deleteModel)
				ir.Post("/enable", s.enableModel)
				ir.Post("/disable", s.disableModel)
				ir.Post("/test", s.testModel)
				ir.Post("/test-keys", s.testModelKeys)
				ir.Delete("/bans/{key_id}", s.unbanModelKey)
				ir.Post("/bans/{key_id}", s.banModelKey)
				ir.Get("/bans", s.getModelKeyBans)
			})
		})
		ar.Route("/routes", func(er chi.Router) {
			er.Get("/", s.listRoutes)
			er.Post("/", s.createRoute)
			er.Route("/{id}", func(ir chi.Router) {
				ir.Put("/", s.updateRoute)
				ir.Delete("/", s.deleteRoute)
			})
		})
		ar.Route("/mcp-backends", func(er chi.Router) {
			er.Get("/", s.listMcpBackends)
			er.Post("/", s.createMcpBackend)
			er.Post("/probe", s.probeMcpBackend)
			er.Route("/{id}", func(ir chi.Router) {
				ir.Get("/", s.getMcpBackend)
				ir.Put("/", s.updateMcpBackend)
				ir.Delete("/", s.deleteMcpBackend)
				ir.Post("/probe", s.probeSavedMcpBackend)
				ir.Get("/tools", s.getMcpBackendTools)
			})
		})
		ar.Route("/notify-channels", func(er chi.Router) {
			er.Get("/", s.listNotifyChannels)
			er.Post("/", s.createNotifyChannel)
			er.Post("/test", s.testNotifyChannel) // 未保存草稿
			er.Route("/{id}", func(ir chi.Router) {
				ir.Put("/", s.updateNotifyChannel)
				ir.Delete("/", s.deleteNotifyChannel)
				ir.Post("/test", s.testSavedNotifyChannel)
			})
		})
		ar.Route("/virtual-keys", func(er chi.Router) {
			er.Get("/", s.vkHandler.List)
			er.Post("/", s.vkHandler.Create)
			er.Route("/{id}", func(ir chi.Router) {
				ir.Get("/", s.vkHandler.Get)
				ir.Put("/", s.vkHandler.Update)
				ir.Delete("/", s.vkHandler.Delete)
				ir.Post("/reset-budget", s.vkHandler.ResetBudget)
				ir.Get("/reveal-key", s.vkHandler.RevealKey)
				ir.Get("/spend", s.vkHandler.Spend)
			})
		})
		// 通知中心。read / read-all / unread-count 是静态段，与 /{id} 同层共存
		// （chi 静态优先），路由可达性由 notifications_test.go 驱动真实 Router 验证。
		ar.Route("/notifications", func(nr chi.Router) {
			nr.Get("/", s.listNotifications)
			nr.Get("/unread-count", s.unreadNotificationCount)
			nr.Post("/read-all", s.markAllNotificationsRead)
			nr.Delete("/read", s.deleteReadNotifications)
			nr.Route("/{id}", func(ir chi.Router) {
				ir.Delete("/", s.deleteNotification)
				ir.Post("/read", s.markNotificationRead)
				ir.Post("/unread", s.markNotificationUnread)
			})
		})
	})
	r.Route("/v1", func(vr chi.Router) {
		// 使用虚拟 key 鉴权 + 限流 + 配额中间件
		vr.Use(VKAuthMiddleware(s.store))
		vr.Use(VKRateLimitMiddleware(s.vkLimiter))
		vr.Use(VKBudgetMiddleware(s.store))
		vr.Get("/models", s.v1Models)
		if s.chat != nil {
			vr.Post("/chat/completions", s.chat.ServeHTTP)
			vr.Post("/messages", s.chat.Messages)
			vr.Post("/responses", s.chat.Responses)
			vr.Post("/gemini:generateContent", s.chat.Gemini)
			vr.Post("/gemini:streamGenerateContent", s.chat.Gemini)
			vr.Post("/mcp/{route_name}", s.chat.Mcp)
			vr.Get("/mcp/{route_name}", s.chat.Mcp)
			vr.Delete("/mcp/{route_name}", s.chat.Mcp)
		}
		if s.typed != nil {
			vr.Post("/embeddings", s.typed.Embeddings)
			vr.Post("/rerank", s.typed.Rerank)
			vr.Post("/images/generations", s.typed.Images)
			vr.Post("/audio/speech", s.typed.Speech)
			vr.Post("/audio/transcriptions", s.typed.Transcriptions)
			vr.Post("/videos", s.typed.Videos)
			vr.Get("/videos/{id}", s.typed.GetVideo)
			vr.Get("/videos/{id}/content", s.typed.DownloadVideo)
		}
		vr.NotFound(func(w http.ResponseWriter, r *http.Request) {
			writeErr(w, http.StatusNotFound, "not_found", "endpoint not found")
		})
	})

	// 门户（终端用户只读面）API：仅虚拟密钥鉴权。刻意不挂限流与配额中间件——
	// 被限流或超额时用户仍应能查看自己的用量与配额，否则门户在最需要它的时候打不开。
	// chi 静态段优先于通配符，本组先于下面的 /portal/* SPA 兜底命中。
	r.Route("/portal/api", func(pr chi.Router) {
		pr.Use(VKAuthMiddleware(s.store))
		pr.Get("/me", s.portalMe)
		pr.Get("/models", s.portalModels)
		pr.Get("/stats/overview", s.portalStatsOverview)
		pr.Get("/stats/spend", s.portalSpend)
		pr.Get("/stats/timeseries", s.portalStatsTimeseries)
		pr.Get("/stats/breakdown", s.portalStatsBreakdown)
		pr.Get("/logs", s.portalLogs)
		pr.Get("/logs/filters", s.portalLogFilters)
		// 通知只读，且按当前密钥收窄：配额只看自己的，模型只看白名单路由用得到的。
		// 不挂标记已读 / 删除。静态段优先于通配符。
		pr.Get("/notifications", s.listPortalNotifications)
		pr.Get("/notifications/unread-count", s.portalUnreadNotificationCount)
		pr.NotFound(func(w http.ResponseWriter, r *http.Request) {
			writeErr(w, http.StatusNotFound, "not_found", "endpoint not found")
		})
	})

	// 四层第一级路由：/v1 模型代理、/api 管理 REST、/portal 只读门户、/manage 管理台 SPA
	r.Get("/", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/manage/", http.StatusFound)
	})
	ui := http.StripPrefix("/manage", webui.Handler())
	r.Handle("/manage", ui)
	r.Handle("/manage/*", ui)
	// 门户复用同一份内嵌前端产物：index.html 里的资源是绝对路径 /manage/assets/...，
	// 在 /portal 下同样能加载；前端按 location.pathname 决定渲染管理台还是门户。
	portalUI := http.StripPrefix("/portal", webui.Handler())
	r.Handle("/portal", portalUI)
	r.Handle("/portal/*", portalUI)
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "not found")
	})
	return r
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("write response failed", "err", err)
	}
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	return id, err == nil && id > 0
}

func decodeBody(r *http.Request, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return errors.New("empty request body")
	}
	return json.Unmarshal(body, v)
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// maskKey 密钥脱敏展示：保留前 5 后 4。空值返回空串，调用方据此回退展示（密钥已删除或本请求未用密钥），
// 避免把"没有密钥"渲染成 "****"。
func maskKey(kv string) string {
	if kv == "" {
		return ""
	}
	if len(kv) <= 8 {
		return "****"
	}
	return kv[:5] + "****" + kv[len(kv)-4:]
}
