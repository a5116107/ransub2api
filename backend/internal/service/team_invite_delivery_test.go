//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTeamInvitationURL(t *testing.T) {
	for _, bad := range []string{"", "http://portal.invalid", "https://user@portal.invalid", "https://portal.invalid?url=x", "https://portal.invalid#redirect", "https://portal.invalid?"} {
		_, err := invitationURL(bad, "tinv_fixture")
		require.ErrorIs(t, err, ErrEmailNotConfigured)
	}
	link, err := invitationURL("https://portal.invalid/base/", "tinv_fixture")
	require.NoError(t, err)
	require.Equal(t, "https://portal.invalid/base/teams/invite/tinv_fixture", link)
}

type inviteDeliveryProbe struct {
	TeamInvitationDeliveryStore
	state string
	err   error
}

func (p *inviteDeliveryProbe) FinishInvitationDelivery(_ context.Context, _ int64, status string) error {
	p.state = status
	return p.err
}

func TestTeamInvitationQueueFailure(t *testing.T) {
	settings := &contentModerationTestSettingRepo{values: map[string]string{SettingKeySMTPHost: "localhost", SettingKeySMTPFrom: "fixture@example.invalid"}}
	queue := &EmailQueueService{emailService: NewEmailService(settings, nil), taskChan: make(chan EmailTask, 1), stopChan: make(chan struct{})}
	queue.taskChan <- EmailTask{TaskType: TaskTypeVerifyCode}
	store := &inviteDeliveryProbe{}
	send := func() string {
		created := &TeamInvitationCreated{Invitation: &TeamInvitation{ID: 1, InviteType: "direct", InviteeEmail: "member@example.invalid", DeliveryStatus: "queued"}, Token: "tinv_fixture"}
		queue.EnqueueTeamInvitation(t.Context(), store, NewSettingService(settings, nil), created)
		require.Equal(t, "tinv_fixture", created.Token)
		return created.Invitation.DeliveryStatus
	}
	require.Equal(t, "failed", send())
	require.Equal(t, "failed", store.state)
	require.Equal(t, TaskTypeVerifyCode, (<-queue.taskChan).TaskType)
	close(queue.stopChan)
	require.Equal(t, "unavailable", send())
	require.Empty(t, queue.taskChan)
	store.err = errors.New("state write unavailable")
	require.Equal(t, "unknown", send())
	require.Empty(t, queue.taskChan)
}
