package api

import (
	"net/http"

	"github.com/cloudomni/omnigate/internal/store"
)

type healthModel struct {
	ID            int64                `json:"id"`
	ProviderID    int64                `json:"provider_id"`
	Provider      string               `json:"provider"`
	Name          string               `json:"name"`
	Status        string               `json:"status"`
	FailCount     int                  `json:"fail_count"`
	CooldownUntil int64                `json:"cooldown_until"`
	DisableReason string               `json:"disable_reason"`
	LastError     string               `json:"last_error"`
	KeyStats      *store.ModelKeyStats `json:"key_stats,omitempty"`
}

type healthKey struct {
	ID            int64  `json:"id"`
	ProviderID    int64  `json:"provider_id"`
	Name          string `json:"name"`
	Status        string `json:"status"`
	CooldownUntil int64  `json:"cooldown_until"`
	DisableReason string `json:"disable_reason"`
}

type healthResp struct {
	Now    int64         `json:"now"`
	Models []healthModel `json:"models"`
	Keys   []healthKey   `json:"keys"`
}

// getHealth 返回全量健康状态：模型熔断态、密钥态。模型的 status 字段会基于
// “实际可达性”重算（判定在 store.ModelHealth，与通知扫描共用同一套）。
func (s *Server) getHealth(w http.ResponseWriter, _ *http.Request) {
	snap, err := s.store.LoadModelHealth()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}

	resp := healthResp{Now: snap.Now, Models: []healthModel{}, Keys: []healthKey{}}
	for _, m := range snap.Models {
		status, reason, keyStats, failCount, cooldownUntil, lastError := snap.StatusOf(m.ID)
		resp.Models = append(resp.Models, healthModel{
			ID: m.ID, ProviderID: m.ProviderID, Provider: snap.ProviderName(m.ProviderID), Name: m.Name, Status: status,
			FailCount: failCount, CooldownUntil: cooldownUntil,
			DisableReason: reason, LastError: lastError,
			KeyStats: &keyStats,
		})
	}
	for _, k := range snap.Keys {
		resp.Keys = append(resp.Keys, healthKey{
			ID: k.ID, ProviderID: k.ProviderID, Name: k.Name, Status: "active",
		})
	}
	writeJSON(w, http.StatusOK, resp)
}
