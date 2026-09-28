package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/cloudomni/omnigate/internal/notify"
	"github.com/cloudomni/omnigate/internal/store"
)

type notifyChannelCreateReq struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	URL     string `json:"url"`
	Secret  string `json:"secret"`
	Headers string `json:"headers"`
	Enabled *bool  `json:"enabled"`
}

type notifyChannelUpdateReq struct {
	Name    *string `json:"name"`
	Type    *string `json:"type"`
	URL     *string `json:"url"`
	Secret  *string `json:"secret"`
	Headers *string `json:"headers"`
	Enabled *bool   `json:"enabled"`
}

// notifyChannelProbeReq 未保存草稿的发送测试请求。
type notifyChannelProbeReq struct {
	Type    string `json:"type"`
	URL     string `json:"url"`
	Secret  string `json:"secret"`
	Headers string `json:"headers"`
}

// validateNotifyChannel 校验渠道配置，返回规范化后的自定义请求头 JSON 文本。
func validateNotifyChannel(typ, rawURL, headers string) (string, error) {
	if !notify.ValidType(typ) {
		return "", errors.New("type must be one of " + strings.Join(notify.Types(), ", "))
	}
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return "", errors.New("url is required")
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		return "", errors.New("url must be an absolute URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("url scheme must be http or https")
	}
	return notify.ValidateHeaders(headers)
}

func (s *Server) listNotifyChannels(w http.ResponseWriter, r *http.Request) {
	chs, err := s.store.ListNotifyChannels()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if chs == nil {
		chs = []store.NotifyChannel{}
	}
	writeJSON(w, http.StatusOK, chs)
}

func (s *Server) createNotifyChannel(w http.ResponseWriter, r *http.Request) {
	var req notifyChannelCreateReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name is required")
		return
	}
	if req.Type == "" {
		req.Type = notify.TypeWebhook
	}
	headers, err := validateNotifyChannel(req.Type, req.URL, req.Headers)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	ch := &store.NotifyChannel{
		Name:    req.Name,
		Type:    req.Type,
		URL:     strings.TrimSpace(req.URL),
		Secret:  strings.TrimSpace(req.Secret),
		Headers: headers,
		Enabled: true,
	}
	if req.Enabled != nil {
		ch.Enabled = *req.Enabled
	}
	if err := s.store.CreateNotifyChannel(ch); err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

// loadNotifyChannel 按路径 ID 加载渠道，失败时已写好响应。
func (s *Server) loadNotifyChannel(w http.ResponseWriter, r *http.Request) (store.NotifyChannel, bool) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return store.NotifyChannel{}, false
	}
	ch, err := s.store.GetNotifyChannel(id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "notify channel not found")
			return store.NotifyChannel{}, false
		}
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return store.NotifyChannel{}, false
	}
	return *ch, true
}

func (s *Server) updateNotifyChannel(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.loadNotifyChannel(w, r)
	if !ok {
		return
	}

	var req notifyChannelUpdateReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Name != nil {
		ch.Name = strings.TrimSpace(*req.Name)
	}
	if ch.Name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name is required")
		return
	}
	if req.Type != nil {
		ch.Type = *req.Type
	}
	if req.URL != nil {
		ch.URL = strings.TrimSpace(*req.URL)
	}
	if req.Secret != nil {
		ch.Secret = strings.TrimSpace(*req.Secret)
	}
	if req.Enabled != nil {
		ch.Enabled = *req.Enabled
	}
	headersRaw := ch.Headers
	if req.Headers != nil {
		headersRaw = *req.Headers
	}
	headers, err := validateNotifyChannel(ch.Type, ch.URL, headersRaw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ch.Headers = headers

	if err := s.store.UpdateNotifyChannel(&ch); err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) deleteNotifyChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := s.store.DeleteNotifyChannel(id); err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// testNotifyChannel 测试一份尚未保存的渠道配置（发送样例告警）。
func (s *Server) testNotifyChannel(w http.ResponseWriter, r *http.Request) {
	var req notifyChannelProbeReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Type == "" {
		req.Type = notify.TypeWebhook
	}
	headers, err := validateNotifyChannel(req.Type, req.URL, req.Headers)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ch := notify.Channel{
		Type:    req.Type,
		URL:     strings.TrimSpace(req.URL),
		Secret:  strings.TrimSpace(req.Secret),
		Headers: headers,
	}
	writeJSON(w, http.StatusOK, notify.Send(r.Context(), ch, notify.SampleQuotaMessage(time.Now())))
}

// testSavedNotifyChannel 测试已保存的渠道，并把结果记到渠道行上——让「最近结果」
// 反映的正是管理台刚点过的这一次测试。
func (s *Server) testSavedNotifyChannel(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.loadNotifyChannel(w, r)
	if !ok {
		return
	}
	res := notify.Send(r.Context(), notify.ChannelFromStore(ch), notify.SampleQuotaMessage(time.Now()))
	status, errMsg := "ok", ""
	if !res.OK {
		status, errMsg = "error", res.Error
	}
	_ = s.store.TouchNotifyChannelResult(ch.ID, status, errMsg, time.Now().Unix())
	writeJSON(w, http.StatusOK, res)
}
