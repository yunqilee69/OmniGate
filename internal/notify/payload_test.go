package notify

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

func TestValidTypeAndTypes(t *testing.T) {
	for _, typ := range Types() {
		if !ValidType(typ) {
			t.Errorf("Types() 里的 %q 应当通过 ValidType", typ)
		}
	}
	for _, bad := range []string{"", "email", "FEISHU", "serverchan"} {
		if ValidType(bad) {
			t.Errorf("%q 不应被视为合法类型", bad)
		}
	}
	// 返回副本，调用方改不动内部白名单
	got := Types()
	got[0] = "mutated"
	if Types()[0] == "mutated" {
		t.Error("Types() 应返回副本")
	}
}

func TestNewQuotaMessage(t *testing.T) {
	at := time.Date(2026, 9, 28, 15, 4, 0, 0, time.Local)

	warn := NewQuotaMessage(store.AlertLevelWarn, "团队A", 7, "day", 8.23, 10, 80, at)
	if warn.Event != EventQuotaWarn {
		t.Errorf("event = %q, want %q", warn.Event, EventQuotaWarn)
	}
	for _, want := range []string{"配额预警", "团队A", "日限额", "8.23", "10", "82.3%", "80%", "2026-09-28 15:04"} {
		if !strings.Contains(warn.Text, want) {
			t.Errorf("预警文案缺少 %q: %s", want, warn.Text)
		}
	}
	if warn.VKID != 7 || warn.WarnPct != 80 {
		t.Errorf("结构化字段不对: %+v", warn)
	}

	exceeded := NewQuotaMessage(store.AlertLevelExceeded, "团队B", 8, "month", 10, 10, 80, at)
	if exceeded.Event != EventQuotaExceeded {
		t.Errorf("event = %q, want %q", exceeded.Event, EventQuotaExceeded)
	}
	for _, want := range []string{"配额超限", "团队B", "月限额", "402"} {
		if !strings.Contains(exceeded.Text, want) {
			t.Errorf("超限文案缺少 %q: %s", want, exceeded.Text)
		}
	}

	if got := SampleQuotaMessage(at); got.Level != store.AlertLevelWarn || got.Text == "" {
		t.Errorf("样例消息不合法: %+v", got)
	}
}

func TestEncodePayload(t *testing.T) {
	msg := NewQuotaMessage(store.AlertLevelWarn, "k", 1, "day", 8, 10, 80, time.Now())
	tests := []struct {
		name    string
		ch      Channel
		wantKey string // 报文里必须出现的 JSON 路径文本
		absent  string
	}{
		{"webhook 用结构化字段", Channel{Type: TypeWebhook}, `"event":"quota.warn"`, "msg_type"},
		{"feishu 用 msg_type", Channel{Type: TypeFeishu}, `"msg_type":"text"`, ""},
		{"dingtalk 用 msgtype", Channel{Type: TypeDingtalk}, `"msgtype":"text"`, ""},
		{"wecom 用 msgtype", Channel{Type: TypeWecom}, `"msgtype":"text"`, ""},
		{"slack 用 text", Channel{Type: TypeSlack}, `"text":`, "msgtype"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, contentType, err := encodePayload(tt.ch, msg)
			if err != nil {
				t.Fatal(err)
			}
			if contentType != "application/json; charset=utf-8" {
				t.Errorf("content-type = %q", contentType)
			}
			if !strings.Contains(string(body), tt.wantKey) {
				t.Errorf("body 缺少 %q: %s", tt.wantKey, body)
			}
			if tt.absent != "" && strings.Contains(string(body), tt.absent) {
				t.Errorf("body 不该包含 %q: %s", tt.absent, body)
			}
			if !json.Valid(body) {
				t.Errorf("body 不是合法 JSON: %s", body)
			}
		})
	}

	// 飞书带密钥时要加签
	body, _, err := encodePayload(Channel{Type: TypeFeishu, Secret: "s3cret"}, msg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"sign":`) || !strings.Contains(string(body), `"timestamp":`) {
		t.Errorf("飞书带 secret 时必须加签: %s", body)
	}
}

// TestFeishuSign 锁定飞书加签算法。期望值由独立的 Python 实现算出，
// 不依赖本包代码，因此能真正发现算法写错（例如把 key/data 弄反）。
func TestFeishuSign(t *testing.T) {
	got := feishuSign("s3cret", "1700000000")
	want := "IX3eHI0/v/Td7jqJ0ynSEK3Dq5JY3HUZeoeMgVZeZGo="
	if got != want {
		t.Errorf("feishuSign = %q, want %q", got, want)
	}
}

// TestDingtalkSignedURL 锁定钉钉加签算法与 query 编码。
func TestDingtalkSignedURL(t *testing.T) {
	at := time.UnixMilli(1700000000000)
	got, err := dingtalkSignedURL("https://oapi.dingtalk.com/robot/send?access_token=tok", "s3cret", at)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "https://oapi.dingtalk.com/robot/send?") {
		t.Fatalf("base url 被破坏: %s", got)
	}
	if !strings.Contains(got, "access_token=tok") {
		t.Errorf("原有 query 参数丢失: %s", got)
	}
	if !strings.Contains(got, "timestamp=1700000000000") {
		t.Errorf("timestamp 缺失: %s", got)
	}
	// base64 里的 + / = 必须被百分号转义，钉钉要求 URL 编码后的 sign
	if !strings.Contains(got, "sign=MT7bXSNfVTPzQMEuLWvmMNbmZSCUY1X6YKn9AxBnLsI%3D") {
		t.Errorf("sign 未按预期编码: %s", got)
	}

	if _, err := dingtalkSignedURL("://bad", "s", at); err == nil {
		t.Error("非法 URL 应当报错")
	}
}

func TestParseHeadersAndValidate(t *testing.T) {
	h := parseHeaders(`{"Authorization":"Bearer x","X-Trace":"1"}`)
	if len(h) != 2 || h["Authorization"] != "Bearer x" {
		t.Errorf("parseHeaders = %+v", h)
	}
	if parseHeaders("") != nil {
		t.Error("空字符串应返回 nil")
	}
	if parseHeaders("{not json") != nil {
		t.Error("非法 JSON 应返回 nil（投递时不因头部格式整体失败）")
	}

	norm, err := ValidateHeaders(`{"B":"2","A":"1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if norm != `{"A":"1","B":"2"}` {
		t.Errorf("ValidateHeaders 应规范化输出，got %s", norm)
	}
	if norm, err := ValidateHeaders("  "); err != nil || norm != "" {
		t.Errorf("空白应规范化为空串, got %q err=%v", norm, err)
	}
	if _, err := ValidateHeaders(`["a"]`); err == nil {
		t.Error("数组不是合法请求头对象，应报错")
	}
}

func TestBuildRequest(t *testing.T) {
	msg := SampleQuotaMessage(time.Now())

	if _, err := buildRequest(t.Context(), Channel{Type: TypeWebhook, URL: "  "}, msg); err == nil {
		t.Error("空 URL 应报错")
	}
	if _, err := buildRequest(t.Context(), Channel{Type: "nope", URL: "https://x"}, msg); err == nil {
		t.Error("未知类型应报错")
	}

	req, err := buildRequest(t.Context(), Channel{
		Type:    TypeWebhook,
		URL:     "https://example.com/hook",
		Headers: `{"Authorization":"Bearer tok"}`,
	}, msg)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodPost {
		t.Errorf("method = %s, want POST", req.Method)
	}
	if req.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Errorf("content-type = %q", req.Header.Get("Content-Type"))
	}
	if req.Header.Get("Authorization") != "Bearer tok" {
		t.Errorf("自定义头未透传: %q", req.Header.Get("Authorization"))
	}
}

func TestSend(t *testing.T) {
	msg := SampleQuotaMessage(time.Now())

	t.Run("成功", func(t *testing.T) {
		var gotBody string
		var gotCT string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			gotCT = r.Header.Get("Content-Type")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		res := Send(t.Context(), Channel{Type: TypeWebhook, URL: srv.URL}, msg)
		if !res.OK {
			t.Fatalf("want ok, got %+v", res)
		}
		if res.StatusCode != 200 {
			t.Errorf("status = %d", res.StatusCode)
		}
		if !strings.Contains(gotBody, `"event":"quota.warn"`) || gotCT == "" {
			t.Errorf("请求体/头不对: body=%s ct=%s", gotBody, gotCT)
		}
	})

	t.Run("非 2xx", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()

		res := Send(t.Context(), Channel{Type: TypeWebhook, URL: srv.URL}, msg)
		if res.OK {
			t.Fatal("500 不能算成功")
		}
		if res.StatusCode != 500 || !strings.Contains(res.Error, "boom") {
			t.Errorf("错误细节丢失: %+v", res)
		}
	})

	// 飞书/钉钉/企业微信失败时返回 HTTP 200 + 业务错误码，必须识别为失败，
	// 否则「发送测试」永远显示成功而消息根本没到。
	t.Run("HTTP 200 但平台报错", func(t *testing.T) {
		tests := []struct {
			name string
			typ  string
			body string
		}{
			{"feishu", TypeFeishu, `{"code":19021,"msg":"sign match fail"}`},
			{"dingtalk", TypeDingtalk, `{"errcode":310000,"errmsg":"keywords not in content"}`},
			{"wecom", TypeWecom, `{"errcode":93000,"errmsg":"invalid webhook url"}`},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(tt.body))
				}))
				defer srv.Close()

				res := Send(t.Context(), Channel{Type: tt.typ, URL: srv.URL}, msg)
				if res.OK {
					t.Fatalf("HTTP 200 + 业务错误码必须判为失败: %+v", res)
				}
				if !strings.Contains(res.Error, tt.name) {
					t.Errorf("错误信息应带平台名: %q", res.Error)
				}
			})
		}
	})

	t.Run("平台成功码", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
		}))
		defer srv.Close()

		if res := Send(t.Context(), Channel{Type: TypeFeishu, URL: srv.URL}, msg); !res.OK {
			t.Fatalf("code=0 应判为成功: %+v", res)
		}
	})

	t.Run("网络错误", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := srv.URL
		srv.Close() // 立刻关闭，制造连接失败

		res := Send(t.Context(), Channel{Type: TypeWebhook, URL: url}, msg)
		if res.OK || res.Error == "" {
			t.Fatalf("连接失败必须报错: %+v", res)
		}
	})

	t.Run("非 JSON 响应体不误判", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("<html>ok</html>"))
		}))
		defer srv.Close()

		if res := Send(t.Context(), Channel{Type: TypeWebhook, URL: srv.URL}, msg); !res.OK {
			t.Fatalf("非 JSON 响应不应被判为平台错误: %+v", res)
		}
	})
}

func TestTruncate(t *testing.T) {
	if got := truncate("short"); got != "short" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("x", maxErrLen+100)
	got := truncate(long)
	if len(got) != maxErrLen+3 || !strings.HasSuffix(got, "...") {
		t.Errorf("截断错误，len=%d", len(got))
	}
}

func TestMoney(t *testing.T) {
	tests := []struct {
		in   float64
		want string
	}{
		{10, "10"},
		{8.23, "8.23"},
		{0.0089, "0.0089"},
		{0, "0"},
		{1.20, "1.2"},
	}
	for _, tt := range tests {
		if got := money(tt.in); got != tt.want {
			t.Errorf("money(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
