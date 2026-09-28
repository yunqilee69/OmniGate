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
// 处理函数直接挂在 Server 上（与 notify_channels.go 一致），不额外引入 handler 结构体。

const (
	notifDefaultSize = 20
	notifMaxSize     = 200
)

// listNotifications GET /api/notifications?unread=1&page=1&size=20
// 返回 {total, unread, items}：unread 随列表一起给，抽屉打开只需一个请求。
func (s *Server) listNotifications(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	unreadOnly := q.Get("unread") == "1" || q.Get("unread") == "true"

	page, size := 1, notifDefaultSize
	if v, err := strconv.Atoi(q.Get("page")); err == nil && v > 0 {
		page = v
	}
	if v, err := strconv.Atoi(q.Get("size")); err == nil && v > 0 && v <= notifMaxSize {
		size = v
	}

	items, total, err := s.store.ListNotifications(unreadOnly, size, (page-1)*size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if items == nil {
		items = []store.Notification{}
	}
	unread, err := s.store.CountUnreadNotifications()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "unread": unread, "items": items})
}

// unreadNotificationCount GET /api/notifications/unread-count，供顶栏角标轮询。
func (s *Server) unreadNotificationCount(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.CountUnreadNotifications()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unread": n})
}

// markNotificationRead POST /api/notifications/{id}/read
// 影响行数为 0 表示 id 不存在（SQLite 对「值未变」的 UPDATE 仍计为已改行），故可据此报 404。
func (s *Server) markNotificationRead(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	at := time.Now().Unix()
	n, err := s.store.MarkNotificationRead(id, at)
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
	n, err := s.store.MarkNotificationUnread(id)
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
	n, err := s.store.MarkAllNotificationsRead(time.Now().Unix())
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

// deleteReadNotifications DELETE /api/notifications/read，清空已读（未读不动）。
func (s *Server) deleteReadNotifications(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.DeleteReadNotifications()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": n})
}
