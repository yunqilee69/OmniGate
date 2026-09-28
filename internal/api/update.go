package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cloudomni/omnigate/internal/update"
)

// 一键更新的下载/校验/替换可能耗时数十秒，给足超时但不要无限等。
const applyTimeout = 5 * time.Minute

// getVersion 返回「当前版本 + 最新版本」，管理台进入页面时调用。
//
// 自动检查受运行层开关 update.auto_check 管：关掉后这里只回本机版本、不产生任何
// 外部请求（本地优先工具不该在用户不知情时敲 GitHub）；管理台的「检查更新」按钮
// 走 force=1，等于用户显式发起，始终放行。
func (s *Server) getVersion(w http.ResponseWriter, r *http.Request) {
	if s.upd == nil {
		writeJSON(w, http.StatusOK, update.Info{Current: "dev"})
		return
	}
	force := r.URL.Query().Get("force") == "1"
	if !force && !s.rt.Snapshot().UpdateAutoCheck {
		writeJSON(w, http.StatusOK, s.upd.Local())
		return
	}
	writeJSON(w, http.StatusOK, s.upd.Info(r.Context(), force))
}

// postUpdateApply 执行一键更新（下载 → 校验 sha256 → 替换可执行文件 / npm 全局升级）。
//
// 响应先写出，随后才触发优雅退出：重启助手在等待本进程释放端口，浏览器要先拿到结果。
func (s *Server) postUpdateApply(w http.ResponseWriter, r *http.Request) {
	if s.upd == nil {
		writeErr(w, http.StatusServiceUnavailable, "not_configured", "当前运行环境未启用更新检查")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), applyTimeout)
	defer cancel()

	res, err := s.upd.Apply(ctx)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, update.ErrNoUpdate) {
			status = http.StatusConflict
		}
		writeErr(w, status, "update_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
	if res.Restarting {
		s.upd.AfterResponse()
	}
}
