package handlers

// The dashboard's "Facebook e Instagram" section: what AndRho published
// (read from the ERP's andrho_social), the catalog, the Marketplace
// listings to publish and the Page's metrics. Gated by the plan's Social
// capability (Plataforma and up). The owner decides here; the staff works
// the same records in the ERP.

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/meta"
	"github.com/IngeniosoHacker/andrho-api/internal/odoo"
)

const featureFacebook = "facebook"

// facebookFeature: available with the plan's Social capability; there is
// nothing to turn on (each action waits for the owner's approval anyway).
func (h *Handler) facebookFeature(ctx context.Context, accountID string) (featureState, error) {
	caps, err := h.accountCaps(ctx, accountID)
	if err != nil {
		return featureState{}, err
	}
	return featureState{Available: caps.Social, Enabled: caps.Social}, nil
}

// socialPostsLeft is how many posts the account may still approve this
// month (plan's SocialPosts; -1 = unlimited, reported as a large number),
// not counting the suggestion `except` (the one being accepted).
func (h *Handler) socialPostsLeft(ctx context.Context, accountID, except string) (left, limit int, err error) {
	caps, err := h.accountCaps(ctx, accountID)
	if err != nil {
		return 0, 0, err
	}
	if caps.SocialPosts < 0 {
		return 1 << 30, -1, nil
	}
	used, err := db.CountSocialPostsThisMonth(ctx, h.Accounts, accountID, except)
	if err != nil {
		return 0, 0, err
	}
	return caps.SocialPosts - used, caps.SocialPosts, nil
}

func (h *Handler) socialGate(c *gin.Context) (accountID, userID string, ok bool) {
	claims, okc := currentClaims(c)
	if !okc {
		respondError(c, http.StatusUnauthorized, "missing authorization")
		return "", "", false
	}
	st, err := h.facebookFeature(c.Request.Context(), claims.AccountID)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return "", "", false
	}
	if !st.Available {
		c.JSON(http.StatusForbidden, gin.H{"error": "plan", "message": "Facebook e Instagram vienen desde el plan Plataforma."})
		return "", "", false
	}
	return claims.AccountID, claims.Sub, true
}

// SocialStatus handles GET /social/status: the connection and what the
// plan includes, for the section's header and tabs.
func (h *Handler) SocialStatus(c *gin.Context) {
	accountID, _, ok := h.socialGate(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	out := gin.H{"meta_ready": h.Meta.Enabled() && h.Cfg.PublicURL != "", "pages": []pageView{}, "catalog": false, "erp": "not_connected"}
	if pages, err := db.ListMetaPages(ctx, h.Accounts, accountID); err == nil {
		views := []pageView{}
		for _, p := range pages {
			views = append(views, pageView{ID: p.PageID, Name: p.Name, Picture: p.Picture, Instagram: p.IGUserID != "", Selected: p.Selected, Subscribed: p.Subscribed})
		}
		out["pages"] = views
	}
	if ma, err := db.GetMetaAccount(ctx, h.Accounts, accountID); err == nil {
		out["catalog"] = ma.CatalogID != ""
		out["catalog_permission"] = true
	}
	if cl, err := h.odooFor(ctx, accountID); err == nil {
		out["erp"] = "connected"
		if cl.HasModel(ctx, socialPostModel) {
			out["erp"] = "ready"
		}
	}
	live, _ := h.liveFeature(ctx, accountID)
	out["live_sale"] = live
	if left, limit, err := h.socialPostsLeft(ctx, accountID, ""); err == nil {
		out["posts_limit"], out["posts_left"] = limit, max(0, left)
		if limit < 0 {
			out["posts_left"] = -1
		}
	}
	c.JSON(http.StatusOK, out)
}

// SocialMetaConnect handles GET /social/meta/connect (admin+): the same
// Facebook Login as the live sales, without needing them on.
func (h *Handler) SocialMetaConnect(c *gin.Context) {
	accountID, userID, ok := h.socialGate(c)
	if !ok {
		return
	}
	if !h.Meta.Enabled() || h.Cfg.PublicURL == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "meta_not_ready", "message": "La conexión con Facebook se activa cuando Meta apruebe a AndRho."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"url": h.Meta.LoginURL(h.metaRedirectURI(), h.signState(accountID, userID))})
}

// socialERP is the account's ERP with andrho_social, or nil when the module
// isn't there yet (nothing published): the section shows an empty state.
func (h *Handler) socialERP(c *gin.Context, accountID string) (*odoo.Client, bool) {
	cl, err := h.odooFor(c.Request.Context(), accountID)
	if errors.Is(err, db.ErrNotFound) {
		respondError(c, http.StatusNotFound, "erp_not_connected")
		return nil, false
	}
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return nil, false
	}
	if !cl.HasModel(c.Request.Context(), socialPostModel) {
		return nil, true
	}
	return cl, true
}

type socialPostView struct {
	ID          int     `json:"id"`
	Channel     string  `json:"channel"`
	Kind        string  `json:"kind"`
	State       string  `json:"state"`
	Title       string  `json:"title"`
	Price       float64 `json:"price"`
	Caption     string  `json:"caption"`
	URL         string  `json:"url"`
	Products    string  `json:"products"`
	ScheduledAt string  `json:"scheduled_at"`
	PublishedAt string  `json:"published_at"`
	CreatedAt   string  `json:"created_at"`
	Error       string  `json:"error"`
}

// SocialPosts handles GET /social/posts?channel=facebook|instagram|catalog|marketplace.
func (h *Handler) SocialPosts(c *gin.Context) {
	accountID, _, ok := h.socialGate(c)
	if !ok {
		return
	}
	cl, ok := h.socialERP(c, accountID)
	if !ok {
		return
	}
	if cl == nil {
		c.JSON(http.StatusOK, gin.H{"posts": []socialPostView{}})
		return
	}
	domain := []any{}
	switch ch := c.Query("channel"); ch {
	case "facebook", "instagram", "catalog", "marketplace":
		domain = append(domain, []any{"channel", "=", ch})
	case "":
		domain = append(domain, []any{"channel", "!=", "marketplace"})
	default:
		respondError(c, http.StatusBadRequest, "invalid channel")
		return
	}
	var rows []map[string]any
	if err := cl.SearchRead(c.Request.Context(), socialPostModel, domain, []string{"id", "channel", "kind", "state", "title", "price", "caption", "url",
		"product_ids", "scheduled_at", "published_at", "create_date", "error", "name"}, "create_date desc", 100, &rows); err != nil {
		respondError(c, http.StatusBadGateway, "erp_error")
		return
	}
	out := make([]socialPostView, 0, len(rows))
	for _, r := range rows {
		out = append(out, socialPostView{ID: int(odoo.Num(r["id"])), Channel: odoo.Str(r["channel"]), Kind: odoo.Str(r["kind"]), State: odoo.Str(r["state"]),
			Title: odoo.Str(r["title"]), Price: odoo.Num(r["price"]), Caption: odoo.Str(r["caption"]), URL: odoo.Str(r["url"]),
			Products: odoo.Str(r["name"]), ScheduledAt: odoo.Str(r["scheduled_at"]), PublishedAt: odoo.Str(r["published_at"]),
			CreatedAt: odoo.Str(r["create_date"]), Error: odoo.Str(r["error"])})
	}
	c.JSON(http.StatusOK, gin.H{"posts": out})
}

// SocialMarketplacePublished handles POST /social/marketplace/:id/published
// (editor+): the owner or a Creator published the listing; {url} optional.
func (h *Handler) SocialMarketplacePublished(c *gin.Context) {
	accountID, userID, ok := h.socialGate(c)
	if !ok {
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		respondError(c, http.StatusBadRequest, "invalid id")
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	_ = c.ShouldBindJSON(&req)
	req.URL = strings.TrimSpace(req.URL)
	if req.URL != "" && !strings.HasPrefix(req.URL, "https://") {
		respondError(c, http.StatusBadRequest, "El enlace del anuncio empieza con https://")
		return
	}
	cl, ok := h.socialERP(c, accountID)
	if !ok {
		return
	}
	if cl == nil {
		respondError(c, http.StatusNotFound, "not found")
		return
	}
	ctx := c.Request.Context()
	var rows []map[string]any
	if err := cl.SearchRead(ctx, socialPostModel, []any{[]any{"id", "=", id}, []any{"channel", "=", "marketplace"}, []any{"state", "=", "draft"}},
		[]string{"id", "title"}, "", 1, &rows); err != nil || len(rows) == 0 {
		respondError(c, http.StatusNotFound, "Ese anuncio ya no está por publicar.")
		return
	}
	if req.URL != "" {
		if err := cl.Exec(ctx, socialPostModel, "write", []any{[]int{id}, map[string]any{"url": req.URL}}, nil, nil); err != nil {
			respondError(c, http.StatusBadGateway, "erp_error")
			return
		}
	}
	if err := cl.Exec(ctx, socialPostModel, "action_mark_published", []any{[]int{id}}, nil, nil); err != nil {
		respondError(c, http.StatusBadGateway, "erp_error")
		return
	}
	_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), accountID, &userID, "social_marketplace_published",
		"Anuncio publicado en Marketplace: "+odoo.Str(rows[0]["title"]))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// SocialCatalog handles GET /social/catalog: the products in the Meta catalog.
func (h *Handler) SocialCatalog(c *gin.Context) {
	accountID, _, ok := h.socialGate(c)
	if !ok {
		return
	}
	cl, ok := h.socialERP(c, accountID)
	if !ok {
		return
	}
	if cl == nil {
		c.JSON(http.StatusOK, gin.H{"products": []any{}})
		return
	}
	var rows []map[string]any
	if err := cl.SearchRead(c.Request.Context(), "product.product", []any{[]any{"andrho_catalog_synced_at", "!=", false}},
		[]string{"id", "display_name", "lst_price", "qty_available", "andrho_catalog_synced_at"}, "andrho_catalog_synced_at desc", 300, &rows); err != nil {
		respondError(c, http.StatusBadGateway, "erp_error")
		return
	}
	out := []gin.H{}
	for _, r := range rows {
		out = append(out, gin.H{"id": int(odoo.Num(r["id"])), "name": odoo.Str(r["display_name"]), "price": odoo.Num(r["lst_price"]),
			"stock": odoo.Num(r["qty_available"]), "synced_at": odoo.Str(r["andrho_catalog_synced_at"])})
	}
	c.JSON(http.StatusOK, gin.H{"products": out})
}

// SocialMetrics handles GET /social/metrics: the Page's last posts and how
// people reacted, by format and by weekday (Guatemala time).
func (h *Handler) SocialMetrics(c *gin.Context) {
	accountID, _, ok := h.socialGate(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	page, err := h.selectedPage(ctx, accountID)
	if errors.Is(err, errNoPage) {
		c.JSON(http.StatusOK, gin.H{"connected": false})
		return
	}
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	posts, err := h.Meta.RecentPosts(ctx, page.PageID, page.token, 60)
	if errors.Is(err, meta.ErrTokenInvalid) {
		c.JSON(http.StatusOK, gin.H{"connected": true, "token_invalid": true})
		return
	}
	if err != nil {
		respondError(c, http.StatusBadGateway, "meta_error")
		return
	}
	c.JSON(http.StatusOK, socialMetrics(posts))
}

func socialMetrics(posts []meta.PostStat) gin.H {
	gt := time.FixedZone("GT", -6*3600)
	type agg struct {
		Label string  `json:"label"`
		Posts int     `json:"posts"`
		Avg   float64 `json:"avg"`
	}
	byFormat, byDay := map[string]*agg{}, map[int]*agg{}
	days := []string{"Domingo", "Lunes", "Martes", "Miércoles", "Jueves", "Viernes", "Sábado"}
	total := 0
	for _, p := range posts {
		e := p.Engagement()
		total += e
		if byFormat[p.Format] == nil {
			byFormat[p.Format] = &agg{Label: p.Format}
		}
		d := int(p.Created.In(gt).Weekday())
		if byDay[d] == nil {
			byDay[d] = &agg{Label: days[d]}
		}
		for _, a := range []*agg{byFormat[p.Format], byDay[d]} {
			a.Avg = (a.Avg*float64(a.Posts) + float64(e)) / float64(a.Posts+1)
			a.Posts++
		}
	}
	formats, weekdays := []agg{}, []agg{}
	for _, a := range byFormat {
		formats = append(formats, *a)
	}
	sort.Slice(formats, func(i, j int) bool { return formats[i].Avg > formats[j].Avg })
	for d := 0; d < 7; d++ {
		if a := byDay[d]; a != nil {
			weekdays = append(weekdays, *a)
		}
	}
	top := append([]meta.PostStat(nil), posts...)
	sort.Slice(top, func(i, j int) bool { return top[i].Engagement() > top[j].Engagement() })
	if len(top) > 5 {
		top = top[:5]
	}
	topOut := []gin.H{}
	for _, p := range top {
		topOut = append(topOut, gin.H{"id": p.ID, "url": "https://www.facebook.com/" + p.ID, "format": p.Format,
			"created": p.Created.In(gt).Format("02/01/2006 15:04"), "reactions": p.Reactions, "comments": p.Comments, "shares": p.Shares})
	}
	avg := 0.0
	if len(posts) > 0 {
		avg = float64(total) / float64(len(posts))
	}
	return gin.H{"connected": true, "posts": len(posts), "engagement": total, "avg": avg, "formats": formats, "weekdays": weekdays, "top": topOut}
}
