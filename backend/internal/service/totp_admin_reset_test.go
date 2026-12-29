//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

type totpResetCacheStub struct {
	totpRebindCacheStub
	attemptsCleared []int64
}

func (c *totpResetCacheStub) ClearVerifyAttempts(_ context.Context, userID int64) error {
	c.attemptsCleared = append(c.attemptsCleared, userID)
	return nil
}

type totpResetRevokerStub struct {
	revoked []int64
	err     error
	// disabledAtRevoke 记录撤销会话时 2FA 是否已被清除，用于校验执行顺序。
	disabledAtRevoke bool
	repo             *totpRebindUserRepoStub
}

func (r *totpResetRevokerStub) RevokeAllUserTokens(_ context.Context, userID int64) error {
	r.disabledAtRevoke = r.repo.disableCalled
	if r.err != nil {
		return r.err
	}
	r.revoked = append(r.revoked, userID)
	return nil
}

func newTotpResetFixture(t *testing.T, user *User) (*TotpService, *totpRebindUserRepoStub, *totpResetCacheStub, *totpResetRevokerStub) {
	t.Helper()
	// 强制 2FA 开启：用户自己不能停用，但管理员必须能重置。
	svc, repo, _ := newTotpRebindService(t, user, true)
	cache := &totpResetCacheStub{totpRebindCacheStub: totpRebindCacheStub{
		sessions: map[int64]*TotpSetupSession{7: {Secret: "pending", Rebind: true}},
	}}
	svc.cache = cache
	return svc, repo, cache, &totpResetRevokerStub{repo: repo}
}

func TestTotpResetByAdminClearsTotpAndRevokesSessionsWhileForced(t *testing.T) {
	user := newTotpRebindUser(t)
	svc, repo, cache, revoker := newTotpResetFixture(t, user)

	require.NoError(t, svc.ResetByAdmin(context.Background(), 1, user.ID, revoker))

	require.True(t, repo.disableCalled)
	require.Equal(t, []int64{user.ID}, revoker.revoked)
	require.False(t, revoker.disabledAtRevoke, "sessions must be revoked before TOTP is cleared")
	require.Empty(t, cache.sessions)
	require.Equal(t, []int64{user.ID}, cache.attemptsCleared)
}

func TestTotpResetByAdminKeepsTotpWhenRevocationFails(t *testing.T) {
	user := newTotpRebindUser(t)
	svc, repo, _, revoker := newTotpResetFixture(t, user)
	revoker.err = errors.New("redis down")

	require.ErrorIs(t, svc.ResetByAdmin(context.Background(), 1, user.ID, revoker), revoker.err)
	require.False(t, repo.disableCalled)
}

func TestTotpResetByAdminRejectsSelfAndUnboundUsers(t *testing.T) {
	user := newTotpRebindUser(t)
	svc, repo, _, revoker := newTotpResetFixture(t, user)

	require.ErrorIs(t, svc.ResetByAdmin(context.Background(), user.ID, user.ID, revoker), ErrTotpResetSelf)
	require.Error(t, svc.ResetByAdmin(context.Background(), 1, user.ID, nil))

	user.TotpEnabled = false
	require.ErrorIs(t, svc.ResetByAdmin(context.Background(), 1, user.ID, revoker), ErrTotpNotSetup)

	require.False(t, repo.disableCalled)
	require.Empty(t, revoker.revoked)
}
