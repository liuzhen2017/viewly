package router

import (
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"viewly/internal/config"
	"viewly/internal/handler"
	"viewly/internal/middleware"
	"viewly/internal/model"
)

func loadUser(db *gorm.DB) func(uint64) (*model.User, error) {
	return func(uid uint64) (*model.User, error) {
		var u model.User
		if err := db.First(&u, uid).Error; err != nil {
			return nil, err
		}
		return &u, nil
	}
}

func loadAdmin(db *gorm.DB) func(uint64) (*model.AdminUser, error) {
	return func(id uint64) (*model.AdminUser, error) {
		var a model.AdminUser
		if err := db.First(&a, id).Error; err != nil {
			return nil, err
		}
		return &a, nil
	}
}

func Setup(db *gorm.DB, cfg *config.Config, h *handler.Handler) *gin.Engine {
	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery(), middleware.CORS())
	r.MaxMultipartMemory = 8 << 20

	// local static assets (seed posters etc.)
	r.Static("/static", "./static")

	// per-tenant AdSense authorization file, resolved from the Host header
	r.GET("/ads.txt", h.AdsTxt)

	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(200, gin.H{"status": "ok"})
	})

	api := r.Group("/api")
	api.Use(func(c *gin.Context) { c.Set("db", db); c.Next() })
	api.Use(middleware.TenantResolve("main", db))

	// ---- public ----
	auth := api.Group("/auth")
	{
		auth.POST("/guest", h.GuestLogin)
		auth.POST("/register", h.EmailRegister)
		auth.POST("/login", h.EmailLogin)
	}

	optional := api.Group("", middleware.OptionalUserAuth(cfg.Server.JWTSecret, loadUser(db)))
	{
		optional.GET("/home", h.Home)
		optional.GET("/categories", h.Categories)
		optional.GET("/dramas", h.DramaList)
		optional.GET("/dramas/:id", h.DramaDetail)
		optional.GET("/search", h.Search)
		optional.GET("/feed", h.Feed)
		optional.GET("/store", h.Store)
		optional.GET("/ad-config", h.AdConfig)
		optional.GET("/episodes/:id/play", h.Play)
	}

	// ---- authenticated user ----
	user := api.Group("", middleware.UserAuth(cfg.Server.JWTSecret, loadUser(db)))
	{
		user.GET("/user/me", h.Me)
		user.PUT("/user/me", h.UpdateMe)
		user.POST("/auth/bind", h.BindEmail)

		user.POST("/episodes/:id/unlock", h.Unlock)
		user.POST("/episodes/:id/progress", h.Progress)
		user.GET("/history", h.History)

		user.GET("/rewards", h.Rewards)
		user.POST("/rewards/checkin", h.Checkin)
		user.POST("/rewards/tasks/:key/claim", h.ClaimTask)
		user.POST("/rewards/tasks/share/progress", h.ShareProgress)
		user.POST("/rewards/watch-ad/complete", h.WatchAdComplete)
		user.POST("/tkpostai/link", h.TKPostAILink)
		user.GET("/tkpostai/entries", h.TKPostAIEntries)
		user.POST("/tkpostai/synced", h.TKPostAISynced)
		user.POST("/dramacut/import", h.DramaCutImport)
		user.GET("/dramacut/import/status", h.DramaCutImportStatus)

		// TK clone MVP — creator workspace (studio.likeviewly.com).
		// Reuses the public drama/episode listing endpoints above.
		user.GET("/tk/accounts", h.TKUserAccounts)
		user.DELETE("/tk/accounts/:id", h.TKUserAccountDelete)
		user.POST("/tk/connect-url", h.TKUserConnectURL)
		user.POST("/tk/mock-connect", h.TKUserMockConnect) // demo: fake douyin account while unconfigured
		user.POST("/tk/ai-copy", h.TKUserAICopy)
		user.POST("/tk/promos", h.TKUserPromoCreate)
		user.GET("/tk/promos", h.TKUserPromos)
		user.POST("/tk/auth-links", h.TKUserAuthLinkCreate)
		user.GET("/tk/auth-links", h.TKUserAuthLinks)
		user.DELETE("/tk/auth-links/:id", h.TKUserAuthLinkDelete)
		user.GET("/tk/clips", h.TKUserClips)
		user.POST("/tk/clips", h.TKUserClipSave)
		user.DELETE("/tk/clips/:id", h.TKUserClipDelete)
		user.POST("/tk/slice-jobs", h.TKUserSliceJobCreate)
		user.GET("/tk/slice-jobs", h.TKUserSliceJobs)
		user.POST("/tk/tasks/preview", h.TKUserTaskPreview)
		user.POST("/tk/tasks", h.TKUserTaskCreate)
		user.GET("/tk/tasks", h.TKUserTasks)
		user.GET("/tk/tasks/:id", h.TKUserTaskDetail)
		user.POST("/tk/tasks/:id/cancel", h.TKUserTaskCancel)
		user.POST("/tk/posts/:id/check", h.TKUserPostCheck)
		user.GET("/tk/posts", h.TKUserPosts)

		// clip uploads from the workspace: same handlers as admin, scoped by
		// the (user-auth) request's tenant; ownership is set on clip save.
		user.POST("/uploads", h.UploadRelay)
		user.POST("/uploads/mp/init", h.MpInit)
		user.POST("/uploads/mp/chunk", h.MpChunk)
		user.POST("/uploads/mp/complete", h.MpComplete)
		user.POST("/uploads/mp/abort", h.MpAbort)

		// payment/ad provider webhooks are public; auth is signature-based
		api.POST("/webhooks/stripe", h.StripeWebhook)
		api.GET("/webhooks/admob/ssv", h.AdMobSSV)

		user.GET("/wallet", h.Wallet)
		user.GET("/wallet/transactions", h.Transactions)
		user.POST("/orders", h.CreateOrder)
		user.GET("/orders", h.MyOrders)
		user.GET("/orders/:order_no", h.OrderStatus)
		user.POST("/orders/:order_no/mock-pay", h.MockPay)

		user.GET("/favorites", h.FavoriteList)
		user.POST("/favorites/:dramaID", h.FavoriteToggle)
		user.POST("/likes/:dramaID", h.LikeToggle)
		user.POST("/follows/:dramaID", h.FollowToggle)
	}

	// ---- admin ----
	admin := api.Group("/admin")
	{
		admin.POST("/login", h.AdminLogin)
	}
	adminAuth := api.Group("/admin", middleware.AdminAuth(cfg.Server.JWTSecret, loadAdmin(db)))
	{
		adminAuth.GET("/stats", h.AdminStats)

		// platform-level: provision tenant sites (super admin only)
		adminAuth.GET("/tenants", middleware.RequireSuper(), h.AdminTenantsList)
		adminAuth.POST("/tenants", middleware.RequireSuper(), h.AdminTenantCreate)

		// ad monetization settings for the managed tenant
		adminAuth.GET("/ad-settings", h.AdSettingsGet)
		adminAuth.PUT("/ad-settings", h.AdSettingsUpdate)

		// uploads: server-relay (no CORS needed) + presigned variant
		adminAuth.POST("/uploads", h.UploadRelay)
		adminAuth.POST("/uploads/presign", h.PresignUpload)

		// chunked multipart upload for large videos
		adminAuth.POST("/uploads/mp/init", h.MpInit)
		adminAuth.POST("/uploads/mp/chunk", h.MpChunk)
		adminAuth.POST("/uploads/mp/complete", h.MpComplete)
		adminAuth.POST("/uploads/mp/abort", h.MpAbort)

		adminAuth.GET("/dramas", h.AdminDramaList)
		adminAuth.POST("/dramas", h.AdminDramaCreate)
		adminAuth.PUT("/dramas/:id", h.AdminDramaUpdate)
		adminAuth.DELETE("/dramas/:id", h.AdminDramaDelete)

		adminAuth.GET("/episodes", h.AdminEpisodeList)
		adminAuth.POST("/episodes", h.AdminEpisodeSave)
		adminAuth.PUT("/episodes/batch-price", h.AdminEpisodeBatchPrice)
		adminAuth.PUT("/episodes/:id", h.AdminEpisodeSave)
		adminAuth.DELETE("/episodes/:id", h.AdminEpisodeDelete)

		adminAuth.GET("/categories", h.AdminCategoryList)
		adminAuth.POST("/categories", h.AdminCategorySave)
		adminAuth.DELETE("/categories/:id", h.AdminCategoryDelete)

		adminAuth.GET("/banners", h.AdminBannerList)
		adminAuth.POST("/banners", h.AdminBannerSave)
		adminAuth.DELETE("/banners/:id", h.AdminBannerDelete)

		adminAuth.GET("/packages", h.AdminPackageList)
		adminAuth.POST("/packages/:kind", h.AdminPackageSave)
		adminAuth.DELETE("/packages/:kind/:id", h.AdminPackageDelete)

		adminAuth.GET("/users", h.AdminUserList)
		adminAuth.POST("/users/adjust", h.AdminAdjustCoins)
		adminAuth.GET("/orders", h.AdminOrderList)
		adminAuth.POST("/orders/:orderNo/mark-paid", h.AdminMarkPaid)

		// server-to-server integration (own bearer auth inside handlers)
		integ := api.Group("/integration")
		integ.Use(func(c *gin.Context) { h.IntegrationAuth(c) })
		integ.GET("/dramas", h.IntegrationDramas)
		integ.GET("/dramas/:dramaId/episodes", h.IntegrationEpisodes)

		// TikTok account hosting + one-click publishing
		api.GET("/tiktok/callback", h.TikTokCallback)
		api.HEAD("/tiktok/callback", h.TikTokCallback) // URL-property checkers send HEAD
		api.GET("/tiktok/webhook", h.TikTokWebhook)
		api.HEAD("/tiktok/webhook", h.TikTokWebhook)
		api.POST("/tiktok/webhook", h.TikTokWebhook)
		api.GET("/douyin/callback", h.DouyinCallback)
		api.HEAD("/douyin/callback", h.DouyinCallback) // URL checkers send HEAD too
		adminAuth.GET("/tiktok/connect-url", h.TikTokConnectURL)
		adminAuth.GET("/tiktok/accounts", h.TikTokAccounts)
		adminAuth.DELETE("/tiktok/accounts/:id", h.TikTokAccountDelete)
		adminAuth.GET("/tiktok/clips", h.TikTokClips)
		adminAuth.POST("/tiktok/clips", h.TikTokClipSave)
		adminAuth.DELETE("/tiktok/clips/:id", h.TikTokClipDelete)
		adminAuth.POST("/tiktok/publish", h.TikTokPublish)
		adminAuth.GET("/tiktok/posts", h.TikTokPosts)
	}

	return r
}
