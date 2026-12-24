// Package router registers all Gin routes for andrho-api.
package router

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/IngeniosoHacker/andrho-api/internal/handlers"
	"github.com/IngeniosoHacker/andrho-api/internal/middleware"
)

// New builds the Gin engine with every route wired up.
func New(h *handlers.Handler) *gin.Engine {
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(gin.Logger())
	// Registered globally (not on a route group) so it also runs for the
	// browser's CORS preflight OPTIONS requests: Gin only invokes a route
	// group's .Use() middleware for methods that group actually registers a
	// handler for, and no OPTIONS handler is registered below. A group-scoped
	// CORS middleware never sees a real preflight -- it falls through to
	// Gin's default 404 (no CORS headers), which the browser reports to the
	// caller as a generic network failure. Global engine middleware, by
	// contrast, is part of the handler chain Gin uses even for unmatched
	// routes, so it reliably intercepts and answers every OPTIONS request.
	r.Use(middleware.CORS(h.Cfg))

	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	requireAuth := middleware.RequireAuth(h.Cfg.JWTSecret)

	authGroup := r.Group("/auth")
	{
		authGroup.POST("/signup", h.Signup)
		// Signup with setup: package, modules, brand and provisioning.
		authGroup.POST("/register", middleware.RegisterRateLimit(h.Redis), h.Register)
		authGroup.POST("/login", middleware.LoginRateLimit(h.Redis), h.Login)
		authGroup.POST("/refresh", h.Refresh)
		authGroup.POST("/logout", h.Logout)
		authGroup.POST("/accept-invite", h.AcceptInvite)
		authGroup.GET("/me", requireAuth, h.Me)
	}

	// Public, unauthenticated: andrho's pre-launch waiting-list survey
	// (andrho's waitlist.html). /recommendation matches the answers so far to
	// a plan (internal/recommend) before the survey's plan question.
	r.POST("/waitlist", middleware.WaitlistRateLimit(h.Redis), h.CreateWaitlistSubmission)
	r.POST("/waitlist/recommendation", middleware.RecommendationRateLimit(h.Redis), h.RecommendPlan)

	// Public: the Analyzer (internal/analyzer). The quick setup's paragraph
	// is read by /describe; once everything is asked, /suggest blends the
	// rules with Claude into the needed modules and three packages.
	r.POST("/analyzer", middleware.AnalyzerRateLimit(h.Redis), h.Analyze)
	r.POST("/analyzer/describe", middleware.DescribeRateLimit(h.Redis), h.Describe)
	r.POST("/analyzer/suggest", middleware.SuggestRateLimit(h.Redis), h.Suggest)
	// The colors of the logo and brand images, for the long signup.
	r.POST("/analyzer/palette", middleware.AnalyzerRateLimit(h.Redis), h.Palette)

	// Public: the plan catalog (internal/plans) and, after picking a plan,
	// what the next one adds and the price with add-ons.
	r.GET("/plans", h.ListPlans)
	// Recurrente's events (Svix-signed; handlers/payments.go).
	r.POST("/webhooks/recurrente", h.RecurrenteWebhook)
	// Web Push: the public key for the browser to subscribe with.
	r.GET("/push/key", h.PushKey)
	r.POST("/plans/quote", middleware.AnalyzerRateLimit(h.Redis), h.Quote)

	// Public: the development progress shown on andrho's landing -- commits
	// of every AndRho repo, merged and cached (internal/progress).
	r.GET("/progress", h.Progress)

	// Team/plan management -- the dashboard's "Configuración" tab. Every
	// route requires auth; user/plan *mutations* additionally require a
	// minimum role (see internal/auth/roles.go).
	accountGroup := r.Group("/account")
	accountGroup.Use(requireAuth)
	{
		accountGroup.GET("/users", h.ListUsers)
		accountGroup.POST("/users/invite", middleware.RequireRole("admin"), h.InviteUser)
		accountGroup.PATCH("/users/:id/role", middleware.RequireRole("admin"), h.UpdateUserRole)
		accountGroup.DELETE("/users/:id", middleware.RequireRole("admin"), h.RemoveUser)
		accountGroup.GET("/plan", h.GetPlan)
		// Card payments (Recurrente): see handlers/payments.go.
		accountGroup.GET("/billing", h.GetBilling)
		accountGroup.POST("/billing/checkout", middleware.RequireRole("owner"), h.CreateBillingCheckout)
		accountGroup.POST("/billing/confirm", middleware.RequireRole("owner"), h.ConfirmBillingCheckout)
		accountGroup.PATCH("/plan", middleware.RequireRole("owner"), h.UpdatePlan)
		accountGroup.POST("/site/buy", middleware.RequireRole("owner"), h.BuySite)
		accountGroup.GET("/events", h.ListEvents)
		accountGroup.GET("/provisioning", h.AccountProvisioning)
		accountGroup.GET("/presence", h.TeamPresence)
		accountGroup.PATCH("/me/status", h.SetMyStatus)
		accountGroup.POST("/me/heartbeat", h.Heartbeat)
		accountGroup.GET("/me/preferences", h.GetPreferences)
		accountGroup.PUT("/me/preferences", h.SavePreferences)
		accountGroup.GET("/business-type", h.GetBusinessType)
		accountGroup.PUT("/business-type", middleware.RequireRole("admin"), h.SetBusinessType)
		accountGroup.GET("/site", h.AccountSite)
		accountGroup.PUT("/site/seo", middleware.RequireRole("admin"), h.SetSiteSEO)
		accountGroup.GET("/logo", h.AccountLogo)
		// Logo, brand images and data (signup and "Subir después").
		accountGroup.POST("/push", h.SubscribePush)
		accountGroup.DELETE("/push", h.UnsubscribePush)
		accountGroup.GET("/assets", h.ListAssets)
		accountGroup.POST("/assets", middleware.RequireRole("editor"), h.UploadAsset)
		accountGroup.GET("/assets/:id/file", h.AssetFile)
		accountGroup.DELETE("/assets/:id", middleware.RequireRole("admin"), h.DeleteAsset)
		accountGroup.PUT("/kit", middleware.RequireRole("admin"), h.UpdateKit)
		accountGroup.POST("/erp", middleware.RequireRole("admin"), h.ConnectERP)
		// Features by account: on only when the plan has them and the
		// business uses them (live sales: en_vivo, or turned on here).
		accountGroup.PUT("/features/:feature", middleware.RequireRole("admin"), h.SetAccountFeature)
		// AndRho's WhatsApp: each user links their own number (a code they
		// send from it), then talks to AndRho with their role's permissions.
		accountGroup.GET("/me/whatsapp", h.MyWhatsApp)
		accountGroup.POST("/me/whatsapp/link", h.LinkMyWhatsApp)
		accountGroup.DELETE("/me/whatsapp", h.UnlinkMyWhatsApp)
	}

	// The store's own WhatsApp (Embedded Signup): buyers get its number and
	// name, never AndRho's. 404 unless WHATSAPP_EMBEDDED_SIGNUP_ENABLED.
	waGroup := r.Group("/whatsapp/business")
	waGroup.Use(requireAuth)
	{
		waGroup.GET("", h.WhatsAppBusiness)
		waGroup.GET("/signup-config", middleware.RequireRole("admin"), h.WhatsAppSignupConfig)
		waGroup.POST("/connect", middleware.RequireRole("admin"), h.WhatsAppConnect)
		waGroup.POST("/refresh", middleware.RequireRole("admin"), h.WhatsAppRefresh)
		waGroup.DELETE("", middleware.RequireRole("admin"), h.WhatsAppDisconnect)
	}

	// Suggestions -- the per-view "Sugerencias" button and the global
	// "Sugerencias" tab in the dashboard. Viewers can read; acting on a
	// suggestion (generating a new one, changing its status) requires editor+.
	suggestionsGroup := r.Group("/suggestions")
	suggestionsGroup.Use(requireAuth)
	{
		suggestionsGroup.GET("", h.ListSuggestions)
		suggestionsGroup.POST("", middleware.RequireRole("editor"), h.CreateSuggestion)
		suggestionsGroup.PATCH("/:id/status", middleware.RequireRole("editor"), h.UpdateSuggestionStatus)
	}

	// Articles -- the dashboard's Web > Artículos tab. Anyone on the account
	// can read; writing requires editor+.
	articlesGroup := r.Group("/articles")
	articlesGroup.Use(requireAuth)
	{
		articlesGroup.GET("", h.ListArticles)
		articlesGroup.GET("/:id", h.GetArticle)
		articlesGroup.POST("", middleware.RequireRole("editor"), h.CreateArticle)
		articlesGroup.PUT("/:id", middleware.RequireRole("editor"), h.UpdateArticle)
		articlesGroup.DELETE("/:id", middleware.RequireRole("editor"), h.DeleteArticle)
	}

	// Public: a site's published articles, read by the site itself (its
	// /articulos/ pages). site_id is the same public id the tracker uses.
	r.GET("/public/sites/:siteId/articles", h.PublicArticles)
	r.GET("/public/sites/:siteId/logo", h.PublicLogo)
	r.GET("/public/site", h.PublicSite)
	r.GET("/public/sites/:siteId", h.PublicSiteByID)
	r.GET("/public/sites/:siteId/articles/:slug", h.PublicArticle)

	// The AndRho panel: analysis of a section when it's opened.
	r.POST("/insights/:section", requireAuth, h.RunInsights)

	// The account's ERP (Odoo): what the Inventario, Clientes, Prospectos,
	// Sucursales and Resumen sections show.
	erpGroup := r.Group("/erp")
	erpGroup.Use(requireAuth)
	{
		erpGroup.GET("/status", h.ERPStatus)
		erpGroup.POST("/sso", h.ERPSSO)
		erpGroup.GET("/inventory", h.ERPInventory)
		erpGroup.GET("/customers", h.ERPCustomers)
		erpGroup.GET("/leads", h.ERPLeads)
		erpGroup.GET("/branches", h.ERPBranches)
		erpGroup.GET("/history", h.ERPHistory)
		erpGroup.GET("/imports", h.ListImports)
		erpGroup.POST("/import", middleware.RequireRole("editor"), h.ImportERP)
		// The dashboard's search bar (like locate): "productos" -> Inventario.
		erpGroup.GET("/locate", h.ERPLocate)
	}

	// Personal en obra: work sites, their supervisors and the staff the
	// supervisors report by WhatsApp. Supervisors reach only this (and
	// their own session); managing sites needs admin.
	wfGroup := r.Group("/workforce")
	wfGroup.Use(requireAuth)
	{
		wfGroup.GET("/status", h.WorkforceStatus)
		wfGroup.POST("/setup", middleware.RequireRole("admin"), h.WorkforceSetup)
		wfGroup.POST("/sites", middleware.RequireRole("admin"), h.WorkforceCreateSite)
		wfGroup.PUT("/sites/:id", middleware.RequireRole("admin"), h.WorkforceUpdateSite)
		wfGroup.PUT("/sites/:id/supervisors", middleware.RequireRole("admin"), h.WorkforceSetSupervisors)
		wfGroup.PUT("/settings", middleware.RequireRole("admin"), h.WorkforceSettings)
		wfGroup.GET("/staff", h.WorkforceStaff)
		wfGroup.POST("/employees/:id/terminate", h.WorkforceTerminate)
	}

	// Venta en vivo (founder/live-sale-spec.md): the dashboard's "En vivo".
	// Plan-gated inside (live_sale, Plataforma and up).
	liveGroup := r.Group("/live")
	liveGroup.Use(requireAuth)
	{
		liveGroup.GET("/status", h.LiveStatus)
		liveGroup.POST("/setup", middleware.RequireRole("admin"), h.LiveSetup)
		liveGroup.GET("/meta/connect", middleware.RequireRole("admin"), h.LiveMetaConnect)
		liveGroup.PUT("/meta/page", middleware.RequireRole("admin"), h.LiveSelectPage)
		liveGroup.DELETE("/meta", middleware.RequireRole("admin"), h.LiveDisconnect)
		liveGroup.GET("/products", h.LiveProducts)
		liveGroup.GET("/sessions", h.LiveList)
		liveGroup.POST("/sessions", middleware.RequireRole("editor"), h.LiveCreate)
		liveGroup.GET("/sessions/:id", h.LiveGet)
		liveGroup.POST("/sessions/:id/start", middleware.RequireRole("editor"), h.LiveStart)
		liveGroup.POST("/sessions/:id/end", middleware.RequireRole("editor"), h.LiveEnd)
		liveGroup.POST("/sessions/:id/publish", middleware.RequireRole("editor"), h.LivePublish)
		liveGroup.GET("/cards", h.LiveCards)
		liveGroup.POST("/cards/print", middleware.RequireRole("editor"), h.LiveCardsPrint)
		liveGroup.GET("/settings", h.LiveSettings)
		liveGroup.PUT("/settings", middleware.RequireRole("admin"), h.LiveSaveSettings)
		liveGroup.GET("/metrics", h.LiveMetrics)
		// CRM from the lives: each live's customers and prospects, and all
		// of them with preferred channel and conversion.
		liveGroup.GET("/sessions/:id/people", h.LivePeople)
		liveGroup.GET("/contacts", h.LiveContacts)
	}

	// Facebook e Instagram: the dashboard's section (social_api.go); the
	// suggestions come from POST /insights/facebook. Plan-gated inside
	// (Social, Plataforma and up).
	socialGroup := r.Group("/social")
	socialGroup.Use(requireAuth)
	{
		socialGroup.GET("/status", h.SocialStatus)
		socialGroup.GET("/meta/connect", middleware.RequireRole("admin"), h.SocialMetaConnect)
		socialGroup.GET("/posts", h.SocialPosts)
		socialGroup.GET("/catalog", h.SocialCatalog)
		socialGroup.GET("/metrics", h.SocialMetrics)
		socialGroup.POST("/marketplace/:id/published", middleware.RequireRole("editor"), h.SocialMarketplacePublished)
	}

	// Orders by WhatsApp (orders.go): sales whose link goes in a post, and
	// the orders buyers complete in the chat. Plan-gated inside (OwnNumber,
	// Plataforma and up).
	ordersGroup := r.Group("/orders")
	ordersGroup.Use(requireAuth)
	{
		ordersGroup.GET("", h.ListWAOrders)
		ordersGroup.GET("/products", h.WAOrderProducts)
		ordersGroup.GET("/sales", h.ListWASales)
		ordersGroup.POST("/sales", middleware.RequireRole("editor"), h.CreateWASale)
		ordersGroup.PUT("/sales/:id", middleware.RequireRole("editor"), h.UpdateWASale)
		ordersGroup.PUT("/sales/:id/active", middleware.RequireRole("editor"), h.SetWASaleActive)
		ordersGroup.POST("/sales/:id/publish", middleware.RequireRole("editor"), h.PublishWASale)
		ordersGroup.PUT("/:id/status", middleware.RequireRole("editor"), h.SetWAOrderStatus)
		ordersGroup.POST("/:id/message", middleware.RequireRole("editor"), h.SendWAOrderMessage)
	}

	// "Conectar Meta" (meta_connect.go): the connection's state, and the
	// single-use link the owner opens on the phone.
	metaGroup := r.Group("/meta")
	metaGroup.Use(requireAuth)
	{
		metaGroup.GET("/connection", h.MetaConnection)
		metaGroup.POST("/links", middleware.RequireRole("admin"), h.CreateMetaLink)
		metaGroup.DELETE("/links", middleware.RequireRole("admin"), h.RevokeMetaLinks)
		metaGroup.PUT("/page", middleware.RequireRole("admin"), h.MetaSelectPage)
	}
	r.GET("/public/meta/link", h.PublicMetaLink)
	r.POST("/public/meta/link/start", h.PublicMetaLinkStart)
	r.GET("/public/meta/link/pages", h.PublicMetaLinkPages)
	r.POST("/public/meta/link/pages", h.PublicMetaLinkSelect)

	// Meta (public): Facebook Login's return and the Page webhook (signed
	// with the app secret).
	r.GET("/meta/callback", h.MetaCallback)
	r.GET("/meta/webhook", h.MetaWebhookVerify)
	// Product images for Instagram and the Meta catalog, by signed link
	// (handlers/social.go): Meta downloads them; the ERP isn't public.
	r.GET("/public/media/:token", h.PublicMedia)
	// Meta's privacy callbacks (signed_request) and the deletion status
	// page's lookup (meta_privacy.go).
	r.POST("/meta/data-deletion", h.MetaDataDeletion)
	r.POST("/meta/deauthorize", h.MetaDeauthorize)
	r.GET("/public/meta/data-deletion/:code", h.PublicMetaDataDeletion)
	r.POST("/meta/webhook", h.MetaWebhook)

	// AndRho's own team (staff table): admins see AndRho's metrics,
	// creators work on customer tasks.
	adminGroup := r.Group("/admin")
	adminGroup.Use(requireAuth, h.RequireStaff("admin"))
	{
		adminGroup.GET("/overview", h.AdminOverview)
		adminGroup.GET("/waitlist", h.AdminWaitlist)
		adminGroup.GET("/game", h.AdminGame)
		adminGroup.GET("/tokens", h.AdminTokens)
		adminGroup.POST("/tokens", h.ImportTokens)
		adminGroup.POST("/accounts/:site_id/erp", h.AdminProvisionERP)
		adminGroup.GET("/billing/skipped", h.AdminPaymentSkipped)
		// AndRho's customers and its discount codes (dashboard: "Clientes
		// AndRho", "Códigos de descuento").
		adminGroup.GET("/accounts", h.AdminListClients)
		adminGroup.GET("/accounts/:site_id", h.AdminGetClient)
		adminGroup.PUT("/accounts/:site_id/discount", h.AdminApplyDiscount)
		adminGroup.DELETE("/accounts/:site_id/discount", h.AdminRemoveDiscount)
		adminGroup.GET("/discounts", h.AdminListDiscounts)
		adminGroup.POST("/discounts", h.AdminCreateDiscount)
		adminGroup.GET("/discounts/:code", h.AdminGetDiscount)
		adminGroup.PATCH("/discounts/:code", h.AdminUpdateDiscount)
	}
	creatorsGroup := r.Group("/creators")
	creatorsGroup.Use(requireAuth, h.RequireStaff("creator"))
	{
		creatorsGroup.GET("/tasks", h.CreatorTasks)
		creatorsGroup.GET("/skills", h.CreatorSkills)
		creatorsGroup.PUT("/skills", h.SetCreatorSkills)
		creatorsGroup.PATCH("/tasks/:id", h.UpdateCreatorTask)
		creatorsGroup.GET("/tasks/:id/logo", h.CreatorTaskLogo)
		creatorsGroup.GET("/tasks/:id/assets/:assetId", h.CreatorTaskAsset)
	}

	return r
}
