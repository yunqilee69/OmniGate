package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

// 通知中心。只有读与「标记/删除」，没有创建入口：通知是系统产生的（见 internal/notify），
// 开放写接口等于允许前端伪造系统事件。
//
// 管理台与门户读的是同一张事实表，但看得见的范围和已读状态各自独立：
// 管理台看见全部，已读受众是 "admin"；门户只看见这把密钥自己的配额通知，
// 以及它能用到的模型的健康通知，已读受众是 "vk:<id>"。
// 门户路由只挂列表与未读数（见 api.go），标记与删除不对门户开放。
//
// 处理函数直接挂在 Server 上（与 notify_channels.go 一致），不额外引入 handler 结构体。

const (
	notifDefaultSize = 20
	notifMaxSize     = 200
)

// adminScope 管理台看见全部通知。
func adminScope() store.NotificationScope { return store.NotificationScope{Admin: true} }

// portalNotificationScope 这把密钥在门户里能看见的通知范围。
// 配额类按 subject=vk:<id> 收窄；模型类只保留白名单路由（含兜底模型）实际用得到的模型。
// 白名单解析失败时不给任何模型通知——此时 /v1 上该密钥的逻辑路由也全部被拒，
// 展示模型健康等于告诉它一些它调用不到的模型的状态。
func (s *Server) portalNotificationScope(vk *store.VirtualKey) (store.NotificationScope, error) {
	scope := store.NotificationScope{VKID: vk.ID}
	allowed, restricted, err := allowedRouteScope(vk)
	if err != nil {
		// 与模型广场同一口径：白名单损坏是配置异常，不是「没有路由」。
		return scope, err
	}
	var routeIDs []int64
	if restricted {
		routeIDs = make([]int64, 0, len(allowed))
		for id := range allowed {
			routeIDs = append(routeIDs, id)
		}
	} else {
		if err := s.store.DB.Model(&store.Route{}).Pluck("id", &routeIDs).Error; err != nil {
			return scope, err
		}
	}
	modelIDs, err := s.store.ModelsReachableByRoutes(routeIDs)
	if err != nil {
		return scope, err
	}
	scope.ModelIDs = modelIDs
	return scope, nil
}

// listNotifications GET /api/notifications?unread=1&page=1&size=20
// 返回 {total, unread, items}：unread 随列表一起给，抽屉打开只需一个请求。
func (s *Server) listNotifications(w http.ResponseWriter, r *http.Request) {
	s.writeNotificationList(w, r, adminScope(), store.NotifyAudienceAdmin)
}

// listPortalNotifications GET /portal/api/notifications。范围与已读都限定在当前密钥。
func (s *Server) listPortalNotifications(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	scope, err := s.portalNotificationScope(vk)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	s.writeNotificationList(w, r, scope, store.VKAudience(vk.ID))
}

func (s *Server) writeNotificationList(w http.ResponseWriter, r *http.Request, scope store.NotificationScope, audience string) {
	q := r.URL.Query()
	unreadOnly := q.Get("unread") == "1" || q.Get("unread") == "true"

	page, size := 1, notifDefaultSize
	if v, err := strconv.Atoi(q.Get("page")); err == nil && v > 0 {
		page = v
	}
	if v, err := strconv.Atoi(q.Get("size")); err == nil && v > 0 && v <= notifMaxSize {
		size = v
	}

	items, total, err := s.store.ListNotifications(scope, audience, unreadOnly, size, (page-1)*size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if items == nil {
		items = []store.NotificationView{}
	}
	unread, err := s.store.CountUnreadNotifications(scope, audience)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "unread": unread, "items": items})
}

// unreadNotificationCount GET /api/notifications/unread-count，供顶栏角标轮询。
func (s *Server) unreadNotificationCount(w http.ResponseWriter, r *http.Request) {
	s.writeUnreadCount(w, adminScope(), store.NotifyAudienceAdmin)
}

// portalUnreadNotificationCount GET /portal/api/notifications/unread-count。
func (s *Server) portalUnreadNotificationCount(w http.ResponseWriter, r *http.Request) {
	vk, ok := portalVK(w, r)
	if !ok {
		return
	}
	scope, err := s.portalNotificationScope(vk)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	s.writeUnreadCount(w, scope, store.VKAudience(vk.ID))
}

func (s *Server) writeUnreadCount(w http.ResponseWriter, scope store.NotificationScope, audience string) {
	n, err := s.store.CountUnreadNotifications(scope, audience)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unread": n})
}

// markNotificationRead POST /api/notifications/{id}/read
// 影响行数为 0 表示 id 不存在（重复标记同一条仍返回 1），故可据此报 404。
func (s *Server) markNotificationRead(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	at := time.Now().Unix()
	n, err := s.store.MarkNotificationRead(id, adminScope(), store.NotifyAudienceAdmin, at)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if n == 0 {
		writeErr(w, http.StatusNotFound, "not_found", "notification not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "read_at": at})
}

// markNotificationUnread POST /api/notifications/{id}/unread
func (s *Server) markNotificationUnread(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	n, err := s.store.MarkNotificationUnread(id, adminScope(), store.NotifyAudienceAdmin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if n == 0 {
		writeErr(w, http.StatusNotFound, "not_found", "notification not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "read_at": 0})
}

// markAllNotificationsRead POST /api/notifications/read-all
func (s *Server) markAllNotificationsRead(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.MarkAllNotificationsRead(adminScope(), store.NotifyAudienceAdmin, time.Now().Unix())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": n})
}

// deleteNotification DELETE /api/notifications/{id}
func (s *Server) deleteNotification(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	n, err := s.store.DeleteNotification(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if n == 0 {
		writeErr(w, http.StatusNotFound, "not_found", "notification not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// deleteReadNotifications DELETE /api/notifications/read，清空管理台已读的事实（未读不动）。
func (s *Server) deleteReadNotifications(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.DeleteReadNotifications(adminScope(), store.NotifyAudienceAdmin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": n})
}
