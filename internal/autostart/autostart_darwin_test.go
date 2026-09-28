//go:build darwin

package autostart

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestLaunchdPlistContent(t *testing.T) {
	c := Command{
		Name: "omnigate",
		Argv: []string{"/usr/local/bin/omnigate", "start", "--foreground"},
	}
	raw := launchdPlistContent(c)
	if !strings.Contains(raw, "<key>RunAtLoad</key><true/>") {
		t.Fatalf("missing RunAtLoad:\n%s", raw)
	}
	if !strings.Contains(raw, "<key>SuccessfulExit</key><false/>") {
		t.Fatalf("missing SuccessfulExit false:\n%s", raw)
	}
	if !strings.Contains(raw, "<string>com.cloudomni.omnigate</string>") {
		t.Fatalf("missing Label:\n%s", raw)
	}
	// 托管标记：更新后非零退出才能让 KeepAlive 拉起新二进制。
	if !strings.Contains(raw, "<key>OMNIGATE_SUPERVISED</key><string>launchd</string>") {
		t.Fatalf("missing supervised env:\n%s", raw)
	}

	var doc struct {
		XMLName xml.Name `xml:"plist"`
	}
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("xml.Unmarshal: %v\n%s", err, raw)
	}

	// ProgramArguments 首项为 exe
	if !strings.Contains(raw, "<string>/usr/local/bin/omnigate</string>") {
		t.Fatalf("missing exe in ProgramArguments:\n%s", raw)
	}
	idxExe := strings.Index(raw, "<string>/usr/local/bin/omnigate</string>")
	idxStart := strings.Index(raw, "<string>start</string>")
	if idxExe < 0 || idxStart < 0 || idxExe > idxStart {
		t.Fatalf("ProgramArguments order wrong:\n%s", raw)
	}
}
