package api

import (
	"net/http"

	"github.com/cloudomni/omnigate/internal/autostart"
)

func (s *Server) autostartCommand() (autostart.Command, error) {
	if s.autostartCmd != nil {
		return s.autostartCmd()
	}
	return autostart.CurrentCommand(s.store.Path)
}

func (s *Server) getAutostart(w http.ResponseWriter, _ *http.Request) {
	cmd, err := s.autostartCommand()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "autostart_invalid", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, autostart.State(cmd.Name))
}

func (s *Server) putAutostart(w http.ResponseWriter, r *http.Request) {
	cmd, err := s.autostartCommand()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "autostart_invalid", err.Error())
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Enabled {
		err = autostart.Install(cmd)
	} else {
		err = autostart.Uninstall(cmd.Name)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "autostart_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, autostart.State(cmd.Name))
}
