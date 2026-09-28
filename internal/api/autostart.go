package api

import (
	"net/http"

	"github.com/cloudomni/omnigate/internal/autostart"
)

func (s *Server) autostartCommand() (autostart.Command, error) {
	if s.autostartCmd != nil {
		return s.autostartCmd()
	}
	// 兜底（main 未注入构造器时，例如测试）：只用运行中实例的库目标复现注册。
	// 远程库这条路会因缺 --config 报错——连接串不能写进自启注册，见 autostart.NewCommand。
	return autostart.NewCommand(autostart.Params{
		Anchor: s.store.Anchor(),
		DBPath: s.store.Path,
		DSN:    s.store.DSN,
	})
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
