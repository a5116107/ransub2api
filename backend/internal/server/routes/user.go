package routes

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// RegisterUserRoutes 除邀请预览外均要求登录。
func RegisterUserRoutes(
	v1 *gin.RouterGroup,
	h *handler.Handlers,
	jwtAuth middleware.JWTAuthMiddleware,
	optionalJWT middleware.OptionalJWTAuthMiddleware,
	auditLog middleware.AuditLogMiddleware,
	settingService *service.SettingService,
	panelRateLimiter *middleware.PanelRateLimiter,
) {
	authenticated := v1.Group("")
	authenticated.Use(gin.HandlerFunc(jwtAuth))
	authenticated.Use(middleware.BackendModeUserGuard(settingService))
	// 面板全局按用户限流：防止单个账号高频刷接口打爆数据库
	authenticated.Use(panelRateLimiter.Global())
	// 用户管理面变更类操作入审计（含 TOTP 启用/禁用、step-up 验证、密码修改等安全事件）
	authenticated.Use(gin.HandlerFunc(auditLog))
	if h.MySites != nil {
		sites := authenticated.Group("/my-sites")
		sites.GET("", h.MySites.List)
		sites.GET("/opening-config", h.MySites.OpeningConfig)
		sites.POST("", panelRateLimiter.Heavy(), h.MySites.Create)
		sites.GET("/:id", h.MySites.Detail)
		sites.PUT("/:id/brand", panelRateLimiter.Heavy(), h.MySites.Brand)
		sites.GET("/:id/domains", h.MySites.Domains)
		sites.POST("/:id/domains", panelRateLimiter.Heavy(), h.MySites.AddDomain)
		sites.POST("/:id/domains/:domain_id/verify", panelRateLimiter.Heavy(), h.MySites.VerifyDomain)
		sites.GET("/:id/groups", h.MySites.Groups)
		sites.PUT("/:id/groups", panelRateLimiter.Heavy(), h.MySites.SetGroup)
		sites.GET("/:id/customers", panelRateLimiter.Heavy(), h.MySites.Customers)
		sites.GET("/:id/ledger", panelRateLimiter.Heavy(), h.MySites.Ledger)
	}
	if h.Team != nil {
		v1.GET("/teams/invitations/preview", panelRateLimiter.PublicIP(), gin.HandlerFunc(optionalJWT),
			middleware.BackendModeUserGuard(settingService), h.Team.PreviewInvitation)
		teams := authenticated.Group("/teams")
		teams.GET("", h.Team.ListMyTeams)
		teams.GET("/invitations/mine", h.Team.ListInvitations)
		teams.POST("/invitations/accept", panelRateLimiter.Heavy(), h.Team.AcceptInvitation)
		teams.POST("/invitations/:invite_id/accept", panelRateLimiter.Heavy(), h.Team.AcceptInvitation)
		teams.POST("/invitations/:invite_id/decline", panelRateLimiter.Heavy(), h.Team.CloseInvitation)
		teams.GET("/:id/invitations", h.Team.ListInvitations)
		teams.POST("/:id/invitations", panelRateLimiter.Heavy(), h.Team.CreateInvitation)
		teams.DELETE("/:id/invitations/:invite_id", panelRateLimiter.Heavy(), h.Team.CloseInvitation)
		teams.POST("", panelRateLimiter.Heavy(), h.Team.SaveTeam)
		teams.GET("/:id", h.Team.GetTeamDetail)
		teams.PATCH("/:id", panelRateLimiter.Heavy(), h.Team.SaveTeam)
		teams.DELETE("/:id", panelRateLimiter.Heavy(), h.Team.DissolveTeam)
		teams.GET("/:id/requests", panelRateLimiter.Heavy(), h.Team.ListAccess)
		teams.POST("/:id/requests", panelRateLimiter.Heavy(), h.Team.CreateAccess)
		teams.POST("/:id/requests/:request_id/decision", panelRateLimiter.Heavy(), h.Team.DecideAccess)
		teams.POST("/:id/requests/:request_id/claim", panelRateLimiter.Heavy(), h.Team.ClaimKey)
		teams.GET("/:id/activity", panelRateLimiter.Heavy(), h.Team.ListActivity)
		teams.GET("/:id/attention", panelRateLimiter.Heavy(), h.Team.Attention)
		teams.GET("/:id/api-keys", panelRateLimiter.Heavy(), h.Team.ListKeys)
		teams.POST("/:id/api-keys", panelRateLimiter.Heavy(), h.Team.CreateKey)
		teams.PUT("/:id/api-keys/:key_id", panelRateLimiter.Heavy(), h.Team.UpdateKey)
		teams.DELETE("/:id/api-keys/:key_id", panelRateLimiter.Heavy(), h.Team.DeleteKey)
		teams.GET("/:id/usage/summary", panelRateLimiter.Heavy(), h.Team.Usage(false))
		teams.GET("/:id/usage/members", panelRateLimiter.Heavy(), h.Team.Usage(true))
		teams.GET("/:id/wallet/deposit/preview", panelRateLimiter.Heavy(), h.Team.DepositPreview)
		teams.POST("/:id/wallet/deposit", panelRateLimiter.Heavy(), h.Team.WalletTransfer(false))
		teams.POST("/:id/wallet/withdraw", panelRateLimiter.Heavy(), h.Team.WalletTransfer(true))
		teams.GET("/:id/wallet/ledger", panelRateLimiter.Heavy(), h.Team.ListWalletLedger)
		teams.GET("/:id/members", panelRateLimiter.Heavy(), h.Team.ListMembers)
		teams.PATCH("/:id/members/:user_id", panelRateLimiter.Heavy(), h.Team.UpdateMember)
		teams.POST("/:id/members/:user_id/reset-quota", panelRateLimiter.Heavy(), h.Team.UpdateMember)
		teams.DELETE("/:id/members/:user_id", panelRateLimiter.Heavy(), h.Team.RemoveMember)
		teams.POST("/:id/leave", panelRateLimiter.Heavy(), h.Team.RemoveMember)
		teams.POST("/:id/transfer-ownership", panelRateLimiter.Heavy(), h.Team.TransferOwnership)
	}
	if h.QQBot != nil {
		bot := authenticated.Group("/user/qqbot")
		bot.GET("/binding", h.QQBot.Binding)
		bot.POST("/binding-code", panelRateLimiter.Heavy(), h.QQBot.CreateBindingCode)
		bot.POST("/binding-confirm", h.QQBot.ConfirmBinding)
	}
	if h.Lottery != nil {
		lottery := authenticated.Group("/lottery")
		lottery.Use(handler.LotteryVisitorContext)
		lottery.GET("/pools", h.Lottery.Pools)
		lottery.GET("/pools/:id/invite", h.Lottery.InviteLink)
		lottery.POST("/invitations/claim", h.Lottery.ClaimInvitation)
		lottery.POST("/pools/:id/draw", h.Lottery.Draw)
		lottery.GET("/records", h.Lottery.Records)
	}
	{
		// 用户接口
		user := authenticated.Group("/user")
		{
			user.GET("/profile", h.User.GetProfile)
			if h.Admin != nil && h.Admin.Setting != nil {
				user.GET("/key-risks", h.Admin.Setting.GetMyKeyRisks)
				user.POST("/key-risks/:id/acknowledge", h.Admin.Setting.AcknowledgeMyKeyRisk)
			}
			if h.Admin != nil && h.Admin.PromptAudit != nil {
				user.GET("/security/summary", h.Admin.PromptAudit.MyPenaltySummary)
				user.GET("/security/events", h.Admin.PromptAudit.MyPenaltyEvents)
				user.GET("/security/events/:id", h.Admin.PromptAudit.MyPenaltyEvent)
			}
			user.PUT("/password", h.User.ChangePassword)
			user.PUT("", h.User.UpdateProfile)
			user.GET("/aff", h.User.GetAffiliate)
			user.GET("/aff/agent/groups", h.User.GetMyAgentGroupRates)
			user.PUT("/aff/agent/groups/:group_id/rate", panelRateLimiter.Heavy(), h.User.UpdateMyAgentSellMultiplier)
			user.GET("/aff/agent/settlements", panelRateLimiter.Heavy(), h.User.GetMyAgentSettlements)
			user.GET("/aff/agent/totals", h.User.GetMyAgentTotals)
			user.POST("/aff/transfer", h.User.TransferAffiliateQuota)
			user.POST("/account-bindings/email/send-code", h.User.SendEmailBindingCode)
			user.POST("/account-bindings/email", h.User.BindEmailIdentity)
			user.DELETE("/account-bindings/:provider", h.User.UnbindIdentity)
			user.POST("/auth-identities/bind/start", h.User.StartIdentityBinding)
			user.GET("/api-keys/:id/usage/daily", panelRateLimiter.Heavy(), h.Usage.GetMyAPIKeyDailyUsage)
			user.GET("/platform-quotas", h.User.GetMyPlatformQuotas)

			// 通知邮箱管理
			notifyEmail := user.Group("/notify-email")
			{
				notifyEmail.POST("/send-code", h.User.SendNotifyEmailCode)
				notifyEmail.POST("/verify", h.User.VerifyNotifyEmail)
				notifyEmail.PUT("/toggle", h.User.ToggleNotifyEmail)
				notifyEmail.DELETE("", h.User.RemoveNotifyEmail)
			}

			// TOTP 双因素认证
			totp := user.Group("/totp")
			{
				totp.GET("/status", h.Totp.GetStatus)
				totp.GET("/verification-method", h.Totp.GetVerificationMethod)
				totp.POST("/send-code", h.Totp.SendVerifyCode)
				totp.POST("/setup", h.Totp.InitiateSetup)
				totp.POST("/enable", h.Totp.Enable)
				totp.POST("/disable", h.Totp.Disable)
				// 敏感操作二次验证：授予当前会话一段时间的 step-up 权限
				totp.POST("/step-up", h.Totp.StepUp)
			}

			passkeys := user.Group("/passkeys")
			{
				passkeys.GET("", h.Passkey.List)
				passkeys.POST("/register/begin", h.Passkey.BeginRegistration)
				passkeys.POST("/register/finish", h.Passkey.FinishRegistration)
				passkeys.PATCH("/:id", h.Passkey.Rename)
				passkeys.DELETE("/:id", h.Passkey.Delete)
			}
		}

		// API Key管理
		keys := authenticated.Group("/keys")
		{
			keys.GET("", func(c *gin.Context) {
				if strings.EqualFold(strings.TrimSpace(c.Query("sort_by")), "usage") {
					panelRateLimiter.Heavy()(c)
					return
				}
				c.Next()
			}, h.APIKey.List)
			// 必须在动态 /:id 路由之前注册，避免被参数路由吞掉。
			keys.GET("/concurrency", h.APIKey.GetConcurrencyQueue)
			keys.GET("/:id", h.APIKey.GetByID)
			keys.POST("", h.APIKey.Create)
			keys.PUT("/:id", h.APIKey.Update)
			keys.DELETE("/:id", h.APIKey.Delete)
		}

		// 用户可用分组（非管理员接口）
		groups := authenticated.Group("/groups")
		{
			groups.GET("/available", h.APIKey.GetAvailableGroups)
			groups.GET("/rates", h.APIKey.GetUserGroupRates)
		}

		// 用户可用渠道（非管理员接口）
		channels := authenticated.Group("/channels")
		{
			channels.GET("/available", h.AvailableChannel.List)
		}

		// 使用记录（聚合统计属重查询，叠加更严格的按用户限流）
		usage := authenticated.Group("/usage")
		usage.Use(panelRateLimiter.Heavy())
		{
			usage.GET("", h.Usage.List)
			usage.GET("/traffic", h.Usage.Traffic)
			usage.GET("/traffic/keys", h.Usage.TrafficKeys)
			usage.POST("/settled-debits", h.Usage.SettledDebits)
			usage.GET("/errors", h.Usage.ListErrors)
			usage.GET("/errors/:id", h.Usage.GetErrorDetail)
			usage.GET("/:id", h.Usage.GetByID)
			usage.GET("/:id/timing", h.Usage.ObserverTiming)
			usage.GET("/filter-options", h.Usage.ObserverFilterOptions)
			usage.GET("/stats", h.Usage.Stats)
			// User dashboard endpoints
			usage.GET("/dashboard/stats", h.Usage.DashboardStats)
			usage.GET("/dashboard/trend", h.Usage.DashboardTrend)
			usage.GET("/dashboard/models", h.Usage.DashboardModels)
			usage.GET("/dashboard/product-models", h.Usage.ProductModelUsage)
			usage.GET("/dashboard/snapshot-v2", h.Usage.DashboardSnapshotV2)
			usage.POST("/dashboard/api-keys-usage", h.Usage.DashboardAPIKeysUsage)
		}

		// 公告（用户可见）
		announcements := authenticated.Group("/announcements")
		{
			announcements.GET("", h.Announcement.List)
			announcements.POST("/:id/read", h.Announcement.MarkRead)
		}

		// 网站工单（关闭时 service 返回 SUPPORT_TICKET_DISABLED）
		tickets := authenticated.Group("/support-tickets")
		{
			tickets.GET("", h.SupportTicket.List)
			tickets.POST("", h.SupportTicket.Create)
			tickets.GET("/summary", h.SupportTicket.Summary)
			tickets.POST("/attachments", h.SupportTicket.UploadAttachment)
			tickets.GET("/attachments/:attachmentId", h.SupportTicket.AttachmentContent)
			tickets.DELETE("/attachments/:attachmentId", h.SupportTicket.DeleteAttachment)
			tickets.GET("/:id", h.SupportTicket.Get)
			tickets.POST("/:id/messages", h.SupportTicket.Reply)
			tickets.POST("/:id/close", h.SupportTicket.Close)
			tickets.POST("/:id/reopen", h.SupportTicket.Reopen)
		}

		// 卡密兑换
		redeem := authenticated.Group("/redeem")
		{
			redeem.POST("", h.Redeem.Redeem)
			redeem.GET("/history", h.Redeem.GetHistory)
		}

		// 用户订阅
		subscriptions := authenticated.Group("/subscriptions")
		{
			subscriptions.GET("", h.Subscription.List)
			subscriptions.GET("/active", h.Subscription.GetActive)
			subscriptions.GET("/progress", h.Subscription.GetProgress)
			subscriptions.GET("/summary", h.Subscription.GetSummary)
		}

		// 渠道监控（用户只读）
		monitors := authenticated.Group("/channel-monitors")
		{
			monitors.GET("", h.ChannelMonitor.List)
			monitors.GET("/:id/status", h.ChannelMonitor.GetStatus)
		}

		// 鹈鹕测智展示（用户只读；功能关闭时返回空画廊）
		showcase := authenticated.Group("/pelican-showcase")
		{
			showcase.GET("", h.PelicanShowcase.List)
			showcase.GET("/items/:id", h.PelicanShowcase.GetItem)
		}

		// V2 passive views require feature on + mode=v2.
		monitorV2 := authenticated.Group("/channel-monitor-v2")
		monitorV2.Use(panelRateLimiter.Heavy())
		monitorV2.Use(channelMonitorModeV2Guard(settingService))
		{
			monitorV2.GET("/dimensions", h.ChannelMonitorV2.Dimensions)
			monitorV2.GET("/snapshot", h.ChannelMonitorV2.Snapshot)
			monitorV2.GET("/models", h.ChannelMonitorV2.Models)
			monitorV2.GET("/matrix", h.ChannelMonitorV2.Matrix)
			monitorV2.GET("/errors", h.ChannelMonitorV2.Errors)
			monitorV2.GET("/users", h.ChannelMonitorV2.Users)
		}

		// V3 component status page requires feature on + mode=v3.
		monitorV3 := authenticated.Group("/channel-monitor-v3")
		monitorV3.Use(panelRateLimiter.Heavy())
		monitorV3.Use(channelMonitorModeV3Guard(settingService))
		{
			monitorV3.GET("/status", h.ChannelMonitorV3.Status)
			monitorV3.GET("/incidents", h.ChannelMonitorV3.Incidents)
		}
	}
}
