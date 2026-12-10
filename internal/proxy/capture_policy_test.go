package proxy

import (
	"testing"

	"github.com/cloudomni/omnigate/internal/config"
)

func TestShouldWriteCapture(t *testing.T) {
	off := &config.Runtime{CaptureEnabled: false}
	on := &config.Runtime{CaptureEnabled: true}
	tests := []struct {
		name      string
		rt        *config.Runtime
		status    string
		errCode   string
		forwarded bool
		want      bool
	}{
		{"off success", off, "success", "", true, false},
		{"off forwarded error", off, "error", "500", true, true},
		{"off client_error", off, "client_error", "400", true, true},
		{"off canceled", off, "canceled", errClientDisconnected, true, false},
		{"on canceled", on, "canceled", errClientDisconnected, true, true},
		{"off all backends", off, "error", errAllBackendsUnavailable, false, false},
		{"on success", on, "success", "", true, true},
		{"on forwarded error", on, "error", "500", true, true},
		{"on all backends", on, "error", errAllBackendsUnavailable, false, false},
		{"on all backends even if flagged forwarded", on, "error", errAllBackendsUnavailable, true, false},
		{"off error never forwarded", off, "error", "timeout", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := shouldWriteCapture(tt.rt, tt.status, tt.errCode, tt.forwarded)
			if got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
