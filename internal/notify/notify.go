package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

// Channel 投递视角的渠道（由 store.NotifyChannel 转换而来，隔离存储层字段）。
type Channel struct {
	ID      int64
	Name    string
	Type    string
	URL     string
	Secret  string
	Headers string
}

// ChannelFromStore 把存储实体转换为投递渠道，隔离存储层字段。
func ChannelFromStore(ch store.NotifyChannel) Channel {
	return Channel{ID: ch.ID, Name: ch.Name, Type: ch.Type, URL: ch.URL, Secret: ch.Secret, Headers: ch.Headers}
}

// Result 一次投递的结果。OK=false 时 Error 一定有值，直接写进渠道的 last_error。
type Result struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code,omitempty"`
	LatencyMS  int64  `json:"latency_ms"`
	Error      string `json:"error,omitempty"`
}

// client 投递专用客户端。超时取短：告警是旁路的，宁可这次失败留到下个周期重试，
// 也不要长期占着扫描 goroutine。
var client = &http.Client{Timeout: 10 * time.Second}

// Send 向单个渠道投递一条消息，单次尝试不重试——周期扫描本身就是重试机制，
// 投递失败时调用方不推进已通知档位，下个周期自然重来。
func Send(ctx context.Context, ch Channel, msg Message) Result {
	req, err := buildRequest(ctx, ch, msg)
	if err != nil {
		return Result{Error: truncate(err.Error())}
	}

	start := time.Now()
	resp, err := client.Do(req)
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return Result{LatencyMS: lat, Error: truncate(err.Error())}
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return Result{
			StatusCode: resp.StatusCode,
			LatencyMS:  lat,
			Error:      truncate(fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))),
		}
	}
	// 飞书/钉钉/企业微信的机器人在加签错误等情况下返回 HTTP 200 + 业务错误码，
	// 不解析响应体就会把失败当成功——「发送测试」按钮会形同虚设。
	if pe := platformError(ch.Type, body); pe != "" {
		return Result{StatusCode: resp.StatusCode, LatencyMS: lat, Error: truncate(pe)}
	}
	return Result{OK: true, StatusCode: resp.StatusCode, LatencyMS: lat}
}

// platformError 检查平台特有的「HTTP 200 但业务失败」响应。
func platformError(typ string, body []byte) string {
	if len(strings.TrimSpace(string(body))) == 0 {
		return ""
	}
	switch typ {
	case TypeFeishu:
		var r struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		if json.Unmarshal(body, &r) == nil && r.Code != 0 {
			return fmt.Sprintf("feishu code=%d: %s", r.Code, r.Msg)
		}
	case TypeDingtalk, TypeWecom:
		var r struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if json.Unmarshal(body, &r) == nil && r.ErrCode != 0 {
			return fmt.Sprintf("%s errcode=%d: %s", typ, r.ErrCode, r.ErrMsg)
		}
	}
	return ""
}

// maxErrLen 落库的错误信息上限，防止把上游整页 HTML 塞进渠道行。
const maxErrLen = 512

func truncate(s string) string {
	if len(s) <= maxErrLen {
		return s
	}
	return s[:maxErrLen] + "..."
}
