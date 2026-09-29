// Package notify 实现软配额告警与站内通知中心：出站投递（Webhook 与国内主流 IM 预设）、
// 站内通知行的渲染（feed.go）与周期扫描（checker.go）。
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

// 受支持的渠道类型。dingtalk 与 wecom 的报文结构相同，仅加签规则不同。
const (
	TypeWebhook  = "webhook"  // 通用 JSON，字段即 Message
	TypeFeishu   = "feishu"   // 飞书自定义机器人
	TypeDingtalk = "dingtalk" // 钉钉自定义机器人
	TypeWecom    = "wecom"    // 企业微信群机器人
	TypeSlack    = "slack"    // Slack Incoming Webhook
)

// 告警事件名（通用 webhook 报文里的 event 字段）。
const (
	EventQuotaWarn     = "quota.warn"
	EventQuotaExceeded = "quota.exceeded"
)

var validTypes = []string{TypeWebhook, TypeFeishu, TypeDingtalk, TypeWecom, TypeSlack}

// Types 返回全部受支持的渠道类型（供 API 与前端提示）。
func Types() []string {
	out := make([]string, len(validTypes))
	copy(out, validTypes)
	return out
}

// ValidType 判断渠道类型是否受支持。
func ValidType(t string) bool {
	for _, v := range validTypes {
		if v == t {
			return true
		}
	}
	return false
}

// Message 一条配额告警。Text 是已渲染好的人读文案（各平台文本消息直接用它）；
// 结构化字段只在通用 webhook 的报文里出现，便于用户侧自行编排。
type Message struct {
	Event     string    `json:"event"`
	Level     int       `json:"level"` // store.AlertLevelWarn / AlertLevelExceeded
	VKID      int64     `json:"vk_id"`
	VKName    string    `json:"vk_name"`
	UsedUSD   float64   `json:"used_usd"`
	BudgetUSD float64   `json:"budget_usd"`
	Window    string    `json:"window"` // day | month
	Pct       float64   `json:"pct"`
	WarnPct   int       `json:"warn_pct"`
	Text      string    `json:"message"`
	At        time.Time `json:"at"`
}

// NewQuotaMessage 构造配额告警消息。事件名与文案集中在这里，周期扫描与
// 管理台的「发送测试」共用同一套，避免测试通过的文案和真实告警长得不一样。
// window 取 "day" / "month"，文案据此说明是日限额还是月限额。
func NewQuotaMessage(level int, vkName string, vkID int64, window string, used, budget float64, warnPct int, at time.Time) Message {
	pct := 0.0
	if budget > 0 {
		pct = used / budget * 100
	}
	label := quotaWindowLabel(window)

	event := EventQuotaWarn
	var text string
	if level >= store.AlertLevelExceeded {
		event = EventQuotaExceeded
		text = fmt.Sprintf("[OmniGate 配额超限] 虚拟密钥「%s」已用满%s %s / %s USD，后续请求将返回 402\n时间：%s",
			vkName, label, money(used), money(budget), at.Format("2006-01-02 15:04"))
	} else {
		text = fmt.Sprintf("[OmniGate 配额预警] 虚拟密钥「%s」%s已用 %s / %s USD（%s%%），预警阈值 %d%%\n时间：%s",
			vkName, label, money(used), money(budget), oneDecimal(pct), warnPct, at.Format("2006-01-02 15:04"))
	}

	return Message{
		Event:     event,
		Level:     level,
		VKID:      vkID,
		VKName:    vkName,
		UsedUSD:   used,
		BudgetUSD: budget,
		Window:    window,
		Pct:       pct,
		WarnPct:   warnPct,
		Text:      text,
		At:        at,
	}
}

// SampleQuotaMessage 构造「发送测试」用的样例消息。
func SampleQuotaMessage(at time.Time) Message {
	return NewQuotaMessage(store.AlertLevelWarn, "示例密钥", 0, "day", 8.23, 10, store.DefaultWarnPct, at)
}

// encodePayload 按渠道类型渲染请求体，返回 body 与 Content-Type。
func encodePayload(ch Channel, msg Message) ([]byte, string, error) {
	jsonType := "application/json; charset=utf-8"
	switch ch.Type {
	case TypeFeishu:
		p := map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": msg.Text},
		}
		if ch.Secret != "" {
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			p["timestamp"] = ts
			p["sign"] = feishuSign(ch.Secret, ts)
		}
		return marshalJSON(p, jsonType)
	case TypeDingtalk, TypeWecom:
		return marshalJSON(map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": msg.Text},
		}, jsonType)
	case TypeSlack:
		return marshalJSON(map[string]string{"text": msg.Text}, jsonType)
	default: // TypeWebhook
		return marshalJSON(msg, jsonType)
	}
}

func marshalJSON(v any, contentType string) ([]byte, string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, "", fmt.Errorf("encode payload: %w", err)
	}
	return b, contentType, nil
}

// buildRequest 构造出站请求（含钉钉加签与自定义请求头）。
func buildRequest(ctx context.Context, ch Channel, msg Message) (*http.Request, error) {
	rawURL := strings.TrimSpace(ch.URL)
	if rawURL == "" {
		return nil, errors.New("channel url is empty")
	}
	if !ValidType(ch.Type) {
		return nil, fmt.Errorf("unsupported channel type %q", ch.Type)
	}

	body, contentType, err := encodePayload(ch, msg)
	if err != nil {
		return nil, err
	}

	if ch.Type == TypeDingtalk && ch.Secret != "" {
		rawURL, err = dingtalkSignedURL(rawURL, ch.Secret, time.Now())
		if err != nil {
			return nil, err
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	for k, v := range parseHeaders(ch.Headers) {
		req.Header.Set(k, v)
	}
	return req, nil
}

// parseHeaders 解析自定义请求头 JSON 对象。非对象或非法 JSON 返回空集：
// 格式问题在 API 层已拦（创建/更新时校验），投递时再失败只会让整条告警发不出去。
func parseHeaders(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	return m
}

// ValidateHeaders 校验自定义请求头字段（API 层用），返回规范化后的 JSON 文本。
func ValidateHeaders(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return "", errors.New(`自定义请求头必须是 JSON 对象，如 {"Authorization":"Bearer xxx"}`)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// feishuSign 飞书自定义机器人加签：
// sign = base64(HMAC-SHA256(key = timestamp+"\n"+secret, data = 空))，
// timestamp 为秒级字符串，与 sign 一同放进报文体。
func feishuSign(secret, timestamp string) string {
	mac := hmac.New(sha256.New, []byte(timestamp+"\n"+secret))
	mac.Write(nil)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// dingtalkSignedURL 钉钉自定义机器人加签：
// sign = base64(HMAC-SHA256(key = secret, data = timestamp+"\n"+secret))，
// timestamp 为毫秒级字符串，sign 需 URL 编码后与 timestamp 一起作为 query 参数。
func dingtalkSignedURL(rawURL, secret string, now time.Time) (string, error) {
	ts := strconv.FormatInt(now.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "\n" + secret))
	sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid channel url: %w", err)
	}
	q := u.Query()
	q.Set("timestamp", ts)
	q.Set("sign", sign)
	u.RawQuery = q.Encode() // Encode 会对 base64 的 +/= 做百分号转义，钉钉要求如此
	return u.String(), nil
}

// money 金额格式化：最多 4 位小数并去掉尾随零，避免 10 显示成 10.0000。
func money(v float64) string {
	s := strconv.FormatFloat(v, 'f', 4, 64)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

func oneDecimal(v float64) string {
	return strconv.FormatFloat(v, 'f', 1, 64)
}
