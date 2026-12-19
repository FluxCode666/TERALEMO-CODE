package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	balanceWebhookTypeFeishu = "feishu"
	balanceWebhookTypeWeCom  = "wecom"

	balanceWebhookTimeout       = 10 * time.Second
	balanceWebhookResponseLimit = 16 << 10
)

var balanceWebhookHTTPClient = &http.Client{
	Timeout: balanceWebhookTimeout,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// validateBalanceNotifyWebhook validates the webhook type and URL.
func validateBalanceNotifyWebhook(webhookType, rawURL string) error {
	webhookType = strings.TrimSpace(webhookType)
	if webhookType != balanceWebhookTypeFeishu && webhookType != balanceWebhookTypeWeCom {
		return infraerrors.BadRequest("INVALID_WEBHOOK_TYPE", "webhook type must be feishu or wecom")
	}
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return infraerrors.BadRequest("INVALID_WEBHOOK_URL", "webhook URL must be a valid HTTPS URL")
	}
	host := strings.ToLower(parsed.Hostname())
	switch webhookType {
	case balanceWebhookTypeFeishu:
		if host != "open.feishu.cn" && host != "open.larksuite.com" {
			return infraerrors.BadRequest("INVALID_WEBHOOK_URL", "feishu webhook host must be open.feishu.cn or open.larksuite.com")
		}
	case balanceWebhookTypeWeCom:
		if host != "qyapi.weixin.qq.com" {
			return infraerrors.BadRequest("INVALID_WEBHOOK_URL", "wecom webhook host must be qyapi.weixin.qq.com")
		}
	}
	return nil
}

// sendBalanceWebhook sends a balance low message to a Feishu or WeCom group bot.
func sendBalanceWebhook(ctx context.Context, webhookType, webhookURL, content string) error {
	if err := validateBalanceNotifyWebhook(webhookType, webhookURL); err != nil {
		return err
	}
	var payload any
	switch webhookType {
	case balanceWebhookTypeFeishu:
		payload = map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": content},
		}
	case balanceWebhookTypeWeCom:
		payload = map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": content},
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal webhook payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := balanceWebhookHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("webhook request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, balanceWebhookResponseLimit))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		Code    *int   `json:"code"`
		ErrCode *int   `json:"errcode"`
		Msg     string `json:"msg"`
		ErrMsg  string `json:"errmsg"`
	}
	if len(data) > 0 && json.Unmarshal(data, &result) == nil {
		if result.Code != nil && *result.Code != 0 {
			return fmt.Errorf("feishu webhook returned code %d: %s", *result.Code, result.Msg)
		}
		if result.ErrCode != nil && *result.ErrCode != 0 {
			return fmt.Errorf("wecom webhook returned errcode %d: %s", *result.ErrCode, result.ErrMsg)
		}
	}
	return nil
}

func buildBalanceLowWebhookContent(siteName, userName string, balance, threshold float64, rechargeURL string) string {
	lines := []string{fmt.Sprintf("[%s] 余额不足提醒", siteName)}
	if userName != "" {
		lines = append(lines, fmt.Sprintf("用户：%s", userName))
	}
	lines = append(lines,
		fmt.Sprintf("当前余额：$%.2f", balance),
		fmt.Sprintf("提醒阈值：$%.2f", threshold),
	)
	if rechargeURL != "" {
		lines = append(lines, fmt.Sprintf("充值链接：%s", rechargeURL))
	}
	return strings.Join(lines, "\n")
}

// sendBalanceLowWebhook sends the balance low message to the user's configured webhook.
func (s *BalanceNotifyService) sendBalanceLowWebhook(ctx context.Context, user *User, newBalance, threshold float64, rechargeURL string) {
	if user == nil || strings.TrimSpace(user.BalanceNotifyWebhookURL) == "" {
		return
	}
	content := buildBalanceLowWebhookContent(s.getSiteName(ctx), user.Username, newBalance, threshold, rechargeURL)
	webhookType := strings.TrimSpace(user.BalanceNotifyWebhookType)
	webhookURL := strings.TrimSpace(user.BalanceNotifyWebhookURL)
	if err := sendBalanceWebhook(ctx, webhookType, webhookURL, content); err != nil {
		slog.Error("failed to send balance low webhook", "user_id", user.ID, "webhook_type", webhookType, "error", err)
		return
	}
	slog.Info("balance low webhook sent successfully", "user_id", user.ID, "webhook_type", webhookType)
}
