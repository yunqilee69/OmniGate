package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

func (s *Server) getSettings(w http.ResponseWriter, _ *http.Request) {
	all, err := s.rt.All()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, all)
}

// putSettings 部分更新运行层配置；校验通过后写入 DB 并原子重建快照（热生效）。
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var payload map[string]json.RawMessage
	if err := decodeBody(r, &payload); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	warnPctBefore := s.rt.Snapshot().QuotaWarnPct
	if err := s.rt.Update(payload); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_settings", err.Error())
		return
	}
	// 全局预警阈值上调会让派生档位下降，而重新武装原本只发生在单密钥写路径上。
	// 不在这里补一次，继承全局阈值的密钥会带着旧档位永久静默（见 store.RearmInheritedQuotaAlerts）。
	if after := s.rt.Snapshot().QuotaWarnPct; after > warnPctBefore {
		if err := s.store.RearmInheritedQuotaAlerts(); err != nil {
			slog.Warn("rearm quota alerts failed", "err", err, "warn_pct", after)
		}
	}
	all, err := s.rt.All()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, all)
}
