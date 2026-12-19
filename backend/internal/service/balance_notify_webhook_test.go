//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateBalanceNotifyWebhook(t *testing.T) {
	require.NoError(t, validateBalanceNotifyWebhook("feishu", "https://open.feishu.cn/open-apis/bot/v2/hook/abc"))
	require.NoError(t, validateBalanceNotifyWebhook("feishu", "https://open.larksuite.com/open-apis/bot/v2/hook/abc"))
	require.NoError(t, validateBalanceNotifyWebhook("wecom", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=abc"))

	require.Error(t, validateBalanceNotifyWebhook("slack", "https://open.feishu.cn/open-apis/bot/v2/hook/abc"))
	require.Error(t, validateBalanceNotifyWebhook("feishu", "http://open.feishu.cn/open-apis/bot/v2/hook/abc"))
	require.Error(t, validateBalanceNotifyWebhook("feishu", "https://evil.example.com/hook"))
	require.Error(t, validateBalanceNotifyWebhook("wecom", "https://open.feishu.cn/open-apis/bot/v2/hook/abc"))
	require.Error(t, validateBalanceNotifyWebhook("wecom", ""))
}

func TestBuildBalanceLowWebhookContent(t *testing.T) {
	content := buildBalanceLowWebhookContent("Site", "alice", 3.5, 5, "https://site/recharge")
	require.Contains(t, content, "[Site] 余额不足提醒")
	require.Contains(t, content, "用户：alice")
	require.Contains(t, content, "当前余额：$3.50")
	require.Contains(t, content, "提醒阈值：$5.00")
	require.Contains(t, content, "充值链接：https://site/recharge")
}
