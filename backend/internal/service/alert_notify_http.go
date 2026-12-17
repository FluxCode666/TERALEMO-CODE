package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const alertNotifyResponseLimit = 64 << 10

func formatAlertNotifyLocalTime(at time.Time) string {
	return at.In(time.Local).Format("2006-01-02 15:04:05 MST")
}

type alertNotifyHTTPClient interface {
	Do(*http.Request) (*http.Response, error)
}

func rejectAlertNotifyRedirect(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

func (s *AlertNotifyService) send(ctx context.Context, endpoint alertNotifyEndpoint, alert AlertNotification) (retry bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, alertNotifyTimeout)
	defer cancel()
	timestamp := strconv.FormatInt(s.now().Unix(), 10)
	var body []byte
	if endpoint.typ == alertNotifyFeishu {
		body, err = json.Marshal(buildAlertNotifyFeishuPayload(alert, timestamp, endpoint.secret))
	} else {
		body, err = json.Marshal(buildAlertNotifyWebhookPayload(alert))
	}
	if err != nil {
		return false, errors.New("could not encode notification")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.url, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("request failed: invalid channel URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "AlertNotify/1.0")
	if endpoint.typ == alertNotifyWebhook {
		req.Header.Set("X-Webhook-Event", alert.Event)
		req.Header.Set("X-Webhook-Timestamp", timestamp)
		if endpoint.secret != "" {
			req.Header.Set("X-Webhook-Signature", alertNotifyWebhookSignature(timestamp, endpoint.secret, body))
		}
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return alertNotifyRequestError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	limited := io.LimitReader(resp.Body, alertNotifyResponseLimit)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, limited)
		return resp.StatusCode >= 500 && resp.StatusCode < 600, fmt.Errorf("%s returned HTTP %d", endpoint.typ, resp.StatusCode)
	}
	if endpoint.typ == alertNotifyWebhook {
		_, _ = io.Copy(io.Discard, limited)
		return false, nil
	}
	response, err := io.ReadAll(limited)
	if err != nil {
		return alertNotifyRequestError(err)
	}
	return false, checkAlertNotifyFeishuResponse(response)
}

func alertNotifyRequestError(err error) (bool, error) {
	var dnsErr *net.DNSError
	var networkErr *net.OpError
	switch {
	case errors.Is(err, context.Canceled):
		return false, errors.New("request failed: canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return true, errors.New("request failed: timed out")
	case errors.As(err, &dnsErr):
		return true, errors.New("request failed: could not resolve the target")
	case errors.As(err, &networkErr):
		return true, errors.New("request failed: network connection error")
	default:
		return true, errors.New("request failed: target unreachable or blocked by outbound policy")
	}
}

type alertNotifyWebhookPayload struct {
	Version    string             `json:"version"`
	Event      string             `json:"event"`
	Status     string             `json:"status"`
	Severity   string             `json:"severity"`
	Title      string             `json:"title"`
	Summary    string             `json:"summary"`
	Fields     []AlertNotifyField `json:"fields"`
	OccurredAt string             `json:"occurred_at"`
	SiteName   string             `json:"site_name"`
	Source     AlertNotifySource  `json:"source"`
	Test       bool               `json:"test"`
	Groups     []AlertNotifyGroup `json:"groups,omitempty"`
	// Cause is "interception" when most of the window's errors were interceptions.
	Cause       string                  `json:"cause,omitempty"`
	ErrorTotals *AlertNotifyErrorTotals `json:"error_totals,omitempty"`
}

func buildAlertNotifyWebhookPayload(alert AlertNotification) alertNotifyWebhookPayload {
	fields := alert.Fields
	if fields == nil {
		fields = []AlertNotifyField{}
	}
	return alertNotifyWebhookPayload{
		Version: "1", Event: alert.Event, Status: alert.Status, Severity: alert.Severity, Title: alert.Title,
		Summary: alert.Summary, Fields: fields, OccurredAt: alert.OccurredAt.UTC().Format(time.RFC3339),
		SiteName: alert.SiteName, Source: alert.Source, Test: alert.Test, Groups: alertNotifyUTCGroups(alert.Groups),
		Cause: alert.Cause, ErrorTotals: alert.ErrorTotals,
	}
}

func alertNotifyUTCGroups(groups []AlertNotifyGroup) []AlertNotifyGroup {
	if len(groups) == 0 {
		return nil
	}
	out := make([]AlertNotifyGroup, len(groups))
	for i, group := range groups {
		out[i] = group
		if group.RecentErrors == nil {
			out[i].RecentErrors = []AlertNotifyErrorRecord{}
			continue
		}
		out[i].RecentErrors = make([]AlertNotifyErrorRecord, len(group.RecentErrors))
		for j, record := range group.RecentErrors {
			record.OccurredAt = record.OccurredAt.UTC()
			out[i].RecentErrors[j] = record
		}
	}
	return out
}

func alertNotifyWebhookSignature(timestamp, secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = io.WriteString(mac, timestamp+".")
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func alertNotifyFeishuSignature(timestamp, secret string) string {
	mac := hmac.New(sha256.New, []byte(timestamp+"\n"+secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func buildAlertNotifyFeishuPayload(alert AlertNotification, timestamp, secret string) map[string]any {
	color, title := "blue", "【告警】"+alert.Title
	switch alert.Severity {
	case "critical":
		color = "red"
	case "warning":
		color = "orange"
	}
	if alert.Event == AlertNotifyEventOps {
		title = "【告警中】" + alert.Title
		if alert.Cause == AlertNotifyCauseInterception {
			// Violet keeps interception-driven alerts visually apart from real outages.
			color, title = "violet", "【告警中·拦截导致】"+alert.Title
		}
	}
	if alert.Status == OpsAlertStatusResolved {
		color, title = "green", "【已恢复】"+alert.Title
	}
	if alert.Test {
		color, title = "turquoise", "【测试】告警通知渠道连通性测试"
	}
	markdown := html.EscapeString(alert.Summary)
	if alert.Event == AlertNotifyEventOps && markdown != "" {
		markdown = "**" + markdown + "**"
	}
	for _, field := range alert.Fields {
		markdown += "\n**" + field.Label + "**：" + html.EscapeString(field.Value)
	}
	elements := []map[string]any{
		{"tag": "div", "text": map[string]string{"tag": "lark_md", "content": markdown}},
	}
	elements = append(elements, alertNotifyFeishuGroupElements(alert.Groups)...)
	elements = append(elements, map[string]any{
		"tag": "note", "elements": []map[string]string{{"tag": "plain_text", "content": alert.SiteName + " · " + formatAlertNotifyLocalTime(alert.OccurredAt)}},
	})
	card := map[string]any{
		"header": map[string]any{
			"template": color,
			"title":    map[string]string{"tag": "plain_text", "content": title},
		},
		"elements": elements,
	}
	payload := map[string]any{"msg_type": "interactive", "card": card}
	if secret != "" {
		payload["timestamp"] = timestamp
		payload["sign"] = alertNotifyFeishuSignature(timestamp, secret)
	}
	return payload
}

const alertNotifyFeishuMessageRunes = 160

// alertNotifyFeishuGroupElements renders group headers as markdown and error
// records as plain text, so upstream error messages cannot inject card markup.
func alertNotifyFeishuGroupElements(groups []AlertNotifyGroup) []map[string]any {
	if len(groups) == 0 {
		return nil
	}
	elements := []map[string]any{{"tag": "hr"}}
	for i, group := range groups {
		header := fmt.Sprintf("**问题分组 %d：%s**\n错误 %d / 请求 %d，错误率 %s%%",
			i+1, html.EscapeString(alertNotifyGroupLabel(group)), group.Errors, group.Requests, formatAlertNotifyNumber(group.ErrorRate))
		if group.Intercepted > 0 {
			header += fmt.Sprintf("，其中拦截 %d", group.Intercepted)
		}
		elements = append(elements, map[string]any{"tag": "div", "text": map[string]string{"tag": "lark_md", "content": header}})
		if len(group.RecentErrors) == 0 {
			continue
		}
		lines := make([]string, 0, len(group.RecentErrors)*2+1)
		lines = append(lines, fmt.Sprintf("最近 %d 条错误调用：", len(group.RecentErrors)))
		for _, record := range group.RecentErrors {
			lines = append(lines, formatAlertNotifyErrorRecord(record))
		}
		elements = append(elements, map[string]any{"tag": "div", "text": map[string]string{"tag": "plain_text", "content": strings.Join(lines, "\n")}})
	}
	return elements
}

// alertNotifyGroupLabel names a group for humans; GroupID 0 is the "no group" bucket.
func alertNotifyGroupLabel(group AlertNotifyGroup) string {
	switch {
	case group.GroupID <= 0:
		return "未分配分组的请求"
	case strings.TrimSpace(group.GroupName) == "":
		return fmt.Sprintf("分组 #%d", group.GroupID)
	default:
		return fmt.Sprintf("%s（#%d）", strings.TrimSpace(group.GroupName), group.GroupID)
	}
}

func formatAlertNotifyErrorRecord(record AlertNotifyErrorRecord) string {
	prefix := "· "
	if record.Intercepted {
		prefix = "· [拦截] "
	}
	parts := []string{prefix + record.OccurredAt.In(time.Local).Format("15:04:05")}
	if record.StatusCode > 0 {
		parts = append(parts, strconv.Itoa(record.StatusCode))
	}
	for _, part := range []string{record.Model, record.AccountName} {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	if record.Phase != "" {
		parts = append(parts, record.Phase)
	}
	line := strings.Join(parts, " | ")
	if message := truncateScheduledQuestionText(strings.Join(strings.Fields(record.Message), " "), alertNotifyFeishuMessageRunes); message != "" {
		line += "\n  " + message
	}
	return line
}

func formatAlertNotifyNumber(value float64) string {
	return strconv.FormatFloat(math.Round(value*100)/100, 'f', -1, 64)
}

func checkAlertNotifyFeishuResponse(body []byte) error {
	var result struct {
		Code       *int `json:"code"`
		StatusCode *int `json:"StatusCode"`
	}
	if json.Unmarshal(body, &result) != nil || (result.Code == nil && result.StatusCode == nil) {
		return errors.New("feishu returned an invalid response")
	}
	code := result.Code
	if code == nil {
		code = result.StatusCode
	}
	switch *code {
	case 0:
		return nil
	case 19021:
		return errors.New("feishu returned code 19021: signature verification failed")
	case 19022:
		return errors.New("feishu returned code 19022: request IP not in the bot allowlist")
	case 19024:
		return errors.New("feishu returned code 19024: message does not contain the bot's custom keyword")
	default:
		return fmt.Errorf("feishu returned code %d", *code)
	}
}
