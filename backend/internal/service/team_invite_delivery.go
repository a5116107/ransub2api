package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"
)

// The repository sees only the digest, never the transferable invitation.
type TeamInvitationDeliveryStore interface {
	CheckInvitationDelivery(context.Context, int64, string, string) error
	FinishInvitationDelivery(context.Context, int64, string) error
}

type teamInviteJob struct {
	id             int64
	address, token string
	settings       *SettingService
	store          TeamInvitationDeliveryStore
}

func TeamInvitationDigest(token string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
}

func invitationURL(frontend, token string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(frontend))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.Contains(frontend, "#") {
		return "", ErrEmailNotConfigured
	}
	return u.JoinPath("teams", "invite", token).String(), nil
}

func (job *teamInviteJob) finish(status string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := job.store.FinishInvitationDelivery(ctx, job.id, status); err != nil {
		return "unknown"
	}
	return status
}

func (job *teamInviteJob) run(ctx context.Context, sender *EmailService) {
	link, err := invitationURL(job.settings.GetFrontendURL(ctx), job.token)
	if err != nil {
		job.finish("unavailable")
		return
	}
	config, err := sender.GetSMTPConfig(ctx)
	if err != nil || config.From == "" {
		job.finish("unavailable")
		return
	}
	digest := TeamInvitationDigest(job.token)
	if err = job.store.CheckInvitationDelivery(ctx, job.id, job.address, digest); err != nil {
		job.finish("unavailable")
		return
	}
	body := fmt.Sprintf(`<p>你收到了一份团队邀请。请使用受邀邮箱登录，核对团队信息后再决定是否加入。</p>
<p>You have a team invitation. Sign in with the invited address and review the team before joining.</p>
<p><a href="%s">查看邀请 · Review invitation</a></p>
<p>如不认识邀请人，可忽略此邮件。 If unexpected, ignore this email.</p>`, html.EscapeString(link))
	if err = sender.sendSMTP(config, job.address, "团队邀请 · Team invitation", body, "查看邀请 · Review invitation\n"+link); err != nil {
		job.finish("failed")
		return
	}
	job.finish("submitted")
}

// EnqueueTeamInvitation runs only after creation commits. Never retry an ambiguous send.
func (s *EmailQueueService) EnqueueTeamInvitation(ctx context.Context, store TeamInvitationDeliveryStore, settings *SettingService, created *TeamInvitationCreated) {
	inv := created.Invitation
	if inv.DeliveryStatus != "queued" {
		return
	}
	job := &teamInviteJob{id: inv.ID, address: inv.InviteeEmail, token: created.Token, settings: settings, store: store}
	if s == nil || s.emailService == nil || settings == nil || inv.InviteeUserID != nil || inv.InviteType != "direct" || job.address == "" || job.token == "" {
		inv.DeliveryStatus = job.finish("unavailable")
		return
	}
	if cfg, err := s.emailService.GetSMTPConfig(ctx); err != nil || cfg.From == "" {
		inv.DeliveryStatus = job.finish("unavailable")
		return
	}
	select {
	case <-s.stopChan:
		inv.DeliveryStatus = job.finish("unavailable")
		return
	default:
	}
	select {
	case s.taskChan <- EmailTask{TaskType: TaskTypeTeamInvitation, invitation: job}:
	default:
		inv.DeliveryStatus = job.finish("failed")
	}
}
