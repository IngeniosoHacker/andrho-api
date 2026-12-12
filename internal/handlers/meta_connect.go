package handlers

// "Conectar Meta" (Phase 3): one Facebook Login for Business flow (with
// META_LOGIN_CONFIG_ID, every permission in one screen: the Page,
// Instagram and the catalog) that also works from a link:
//
//	panel ── POST /meta/links ──▶ andrho.com/conectar/meta/?t=<token>   (72 h, single use,
//	                                  │                                   tied to the account)
//	owner's phone ◀── WhatsApp / email / copy
//	   GET  /public/meta/link?t=        what it is, what it grants and why
//	   POST /public/meta/link/start     Facebook Login (state names the link)
//	   GET  /meta/callback              consumes the link (once), stores the
//	                                    tokens sealed, back to the page with ?s=
//	   GET|POST /public/meta/link/pages choose the Page (1 hour, this account only)
//
// Every step is in the account's events. WhatsApp's Embedded Signup joins
// later as one more product of the same link (products).

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/meta"
)

const (
	metaLinkTTL   = 72 * time.Hour
	metaSelectTTL = time.Hour
	// tokenWarnDays: the panel warns this long before the login stops
	// working (the user token lasts ~60 days, data access 90).
	tokenWarnDays = 14
)

// What each permission lets AndRho do, in the owner's words (the link's
// page and the panel's status read the same list).
var permissionWhy = map[string][2]string{
	"pages_show_list":           {"Ver tus páginas", "Para que elijas con cuál trabaja AndRho."},
	"pages_read_engagement":     {"Ver cómo le va a tu página", "Reacciones, comentarios y compartidos, para sugerirte qué publicar y cuándo."},
	"pages_read_user_content":   {"Leer los comentarios", "Para apartar en tus lives al primero que comenta un artículo."},
	"pages_manage_engagement":   {"Responder comentarios", "Para contestarle en privado a quien apartó en tu live."},
	"pages_manage_metadata":     {"Recibir avisos de tu página", "Para enterarse al momento de comentarios y mensajes nuevos."},
	"pages_messaging":           {"Escribir por Messenger", "Para confirmar compras y pedir los datos de envío a nombre de tu página."},
	"pages_manage_posts":        {"Publicar en tu página", "Solo lo que tú apruebas: tus productos, ahora o programados."},
	"business_management":       {"Usar tu portafolio comercial", "Donde viven tu página y tu catálogo."},
	"instagram_basic":           {"Ver tu cuenta de Instagram", "La cuenta profesional ligada a tu página."},
	"instagram_content_publish": {"Publicar en Instagram", "Solo lo que tú apruebas."},
	"catalog_management":        {"Manejar tu catálogo", "Para copiar tus productos del ERP con precio, foto y existencia."},
}

type permissionView struct {
	Scope string `json:"scope"`
	Title string `json:"title"`
	Why   string `json:"why"`
}

func permissionViews(scopes []string) []permissionView {
	out := []permissionView{}
	for _, s := range scopes {
		w := permissionWhy[s]
		if w[0] == "" {
			w = [2]string{s, ""}
		}
		out = append(out, permissionView{Scope: s, Title: w[0], Why: w[1]})
	}
	return out
}

func hashLinkToken(t string) []byte {
	sum := sha256.Sum256([]byte("meta-link:" + t))
	return sum[:]
}

func (h *Handler) linkBack(result, sel string) string {
	q := url.Values{"r": {result}}
	if sel != "" {
		q.Set("s", sel)
	}
	return h.siteOrigin() + "/conectar/meta/?" + q.Encode()
}

// signSelect lets the link's page choose the Page for an hour after the
// login, for this account only.
func (h *Handler) signSelect(accountID, linkID string) string {
	body := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%s|%s|%d", accountID, linkID, time.Now().Add(metaSelectTTL).Unix())))
	mac := hmac.New(sha256.New, []byte(h.Cfg.JWTSecret))
	mac.Write([]byte("meta-select:" + body))
	return body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (h *Handler) readSelect(s string) (accountID, linkID string, ok bool) {
	body, sig, found := strings.Cut(s, ".")
	if !found {
		return "", "", false
	}
	mac := hmac.New(sha256.New, []byte(h.Cfg.JWTSecret))
	mac.Write([]byte("meta-select:" + body))
	if !hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(mac.Sum(nil))), []byte(sig)) {
		return "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return "", "", false
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 {
		return "", "", false
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// --- The panel -----------------------------------------------------------------

// CreateMetaLink handles POST /meta/links (admin+): {via: copy|whatsapp|email|signup}.
// It returns the link once (only its hash is stored) and revokes older ones.
func (h *Handler) CreateMetaLink(c *gin.Context) {
	accountID, userID, ok := h.socialGate(c)
	if !ok {
		return
	}
	if !h.Meta.Enabled() || h.Cfg.PublicURL == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "meta_not_ready", "message": "La conexión con Facebook se activa cuando Meta apruebe a AndRho."})
		return
	}
	var req struct {
		Via string `json:"via"`
	}
	_ = c.ShouldBindJSON(&req)
	switch req.Via {
	case "copy", "whatsapp", "email", "signup":
	default:
		req.Via = "copy"
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	ctx := c.Request.Context()
	link := db.MetaLink{ID: uuid.NewString(), AccountID: accountID, Products: []string{"facebook", "instagram", "catalog"},
		Via: req.Via, CreatedBy: userID, ExpiresAt: time.Now().Add(metaLinkTTL)}
	if err := db.CreateMetaLink(ctx, h.Accounts, link, hashLinkToken(token)); err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), accountID, &userID, "meta_link_created",
		"Enlace para conectar Facebook creado ("+req.Via+"), vence en 72 horas")
	u := h.siteOrigin() + "/conectar/meta/?t=" + token
	msg := "Conecta el Facebook de tu negocio con AndRho (el enlace vence en 72 horas): " + u
	c.JSON(http.StatusOK, gin.H{
		"url": u, "expires_at": link.ExpiresAt,
		"whatsapp_url": "https://wa.me/?text=" + url.QueryEscape(msg),
		"mailto":       "mailto:?subject=" + url.PathEscape("Conecta tu Facebook con AndRho") + "&body=" + url.PathEscape(msg),
	})
}

// MetaSelectPage handles PUT /meta/page (admin+): {page_id}. The Page
// AndRho posts on, for any account with Facebook e Instagram (the En vivo
// chooser, PUT /live/meta/page, needs live sales).
func (h *Handler) MetaSelectPage(c *gin.Context) {
	accountID, _, ok := h.socialGate(c)
	if !ok {
		return
	}
	var req struct {
		PageID string `json:"page_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.PageID == "" {
		respondError(c, http.StatusBadRequest, "elige una página")
		return
	}
	if err := h.selectPage(c.Request.Context(), accountID, req.PageID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			respondError(c, http.StatusNotFound, "esa página no está conectada")
			return
		}
		log.Printf("meta: select page for %s: %v", accountID, err)
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"selected": req.PageID})
}

// RevokeMetaLinks handles DELETE /meta/links (admin+).
func (h *Handler) RevokeMetaLinks(c *gin.Context) {
	accountID, userID, ok := h.socialGate(c)
	if !ok {
		return
	}
	if err := db.RevokeMetaLinks(c.Request.Context(), h.Accounts, accountID); err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	_ = db.LogEvent(c.Request.Context(), h.Accounts, uuid.NewString(), accountID, &userID, "meta_link_revoked", "Enlace para conectar Facebook anulado")
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// MetaConnection handles GET /meta/connection: connected or not, the
// permissions missing, when the login expires, and the last link.
func (h *Handler) MetaConnection(c *gin.Context) {
	accountID, _, ok := h.socialGate(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	out := gin.H{"meta_ready": h.Meta.Enabled() && h.Cfg.PublicURL != "", "connected": false, "pages": []pageView{},
		"missing": []permissionView{}, "permissions": permissionViews(meta.Scopes)}
	if pages, err := db.ListMetaPages(ctx, h.Accounts, accountID); err == nil {
		views := []pageView{}
		for _, p := range pages {
			views = append(views, pageView{ID: p.PageID, Name: p.Name, Picture: p.Picture, Instagram: p.IGUserID != "", Selected: p.Selected, Subscribed: p.Subscribed})
		}
		out["pages"] = views
		out["connected"] = len(views) > 0
	}
	if link, err := db.LatestMetaLink(ctx, h.Accounts, accountID); err == nil {
		out["link"] = gin.H{"status": link.Status(time.Now()), "via": link.Via, "expires_at": link.ExpiresAt, "opened": link.OpenedAt != nil}
	}
	ma, err := db.GetMetaAccount(ctx, h.Accounts, accountID)
	if err != nil || !h.Meta.Enabled() {
		if out["connected"] == true {
			// Connected before AndRho kept the login (live sales only):
			// reconnecting grants Instagram and the catalog.
			out["reconnect"] = true
			out["missing"] = permissionViews(meta.Missing(meta.Scopes[:8]))
		}
		c.JSON(http.StatusOK, out)
		return
	}
	userToken, err := h.Secrets.Open(ma.UserToken)
	if err != nil {
		c.JSON(http.StatusOK, out)
		return
	}
	status, missing, expires := h.metaLoginHealth(ctx, userToken)
	out["login"] = status
	out["missing"] = permissionViews(missing)
	if !expires.IsZero() {
		out["expires_at"] = expires
	}
	out["reconnect"] = status != "ok" || len(missing) > 0
	c.JSON(http.StatusOK, out)
}

// metaLoginHealth: ok | expiring | expired, the permissions missing, and
// the earliest date the login stops working.
func (h *Handler) metaLoginHealth(ctx context.Context, userToken string) (string, []string, time.Time) {
	info, err := h.Meta.DebugToken(ctx, userToken)
	if err != nil || !info.Valid {
		return "expired", nil, time.Time{}
	}
	expires := info.ExpiresAt
	if !info.DataAccessExpiresAt.IsZero() && (expires.IsZero() || info.DataAccessExpiresAt.Before(expires)) {
		expires = info.DataAccessExpiresAt
	}
	status := "ok"
	if !expires.IsZero() && time.Until(expires) < tokenWarnDays*24*time.Hour {
		status = "expiring"
	}
	granted, err := h.Meta.Granted(ctx, userToken)
	if err != nil {
		return status, nil, expires
	}
	return status, meta.Missing(granted), expires
}

// --- The link's page (public) ---------------------------------------------------

func (h *Handler) linkFromToken(c *gin.Context, token string) (db.MetaLink, bool) {
	if len(token) < 40 || len(token) > 64 {
		c.JSON(http.StatusNotFound, gin.H{"status": "invalid"})
		return db.MetaLink{}, false
	}
	link, err := db.GetMetaLinkByHash(c.Request.Context(), h.Accounts, hashLinkToken(token))
	if errors.Is(err, db.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"status": "invalid"})
		return link, false
	}
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return link, false
	}
	return link, true
}

// PublicMetaLink handles GET /public/meta/link?t=: who it's for, whether it
// still works, and what each permission is for.
func (h *Handler) PublicMetaLink(c *gin.Context) {
	link, ok := h.linkFromToken(c, c.Query("t"))
	if !ok {
		return
	}
	ctx := c.Request.Context()
	status := link.Status(time.Now())
	company := ""
	if acc, err := db.GetAccountByID(ctx, h.Accounts, link.AccountID); err == nil {
		company = acc.CompanyName
	}
	if status == "valid" {
		if first, _ := db.MarkMetaLinkOpened(ctx, h.Accounts, link.ID); first {
			_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), link.AccountID, nil, "meta_link_opened", "Se abrió el enlace para conectar Facebook")
		}
	}
	c.JSON(http.StatusOK, gin.H{"status": status, "company": company, "expires_at": link.ExpiresAt,
		"products": link.Products, "permissions": permissionViews(meta.Scopes), "meta_ready": h.Meta.Enabled() && h.Cfg.PublicURL != ""})
}

// PublicMetaLinkStart handles POST /public/meta/link/start {t}: the
// Facebook Login address. The link is consumed when Meta comes back.
func (h *Handler) PublicMetaLinkStart(c *gin.Context) {
	var req struct {
		T string `json:"t"`
	}
	_ = c.ShouldBindJSON(&req)
	link, ok := h.linkFromToken(c, req.T)
	if !ok {
		return
	}
	if st := link.Status(time.Now()); st != "valid" {
		c.JSON(http.StatusGone, gin.H{"status": st})
		return
	}
	if !h.Meta.Enabled() || h.Cfg.PublicURL == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "meta_not_ready", "message": "La conexión con Facebook se activa cuando Meta apruebe a AndRho."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"url": h.Meta.LoginURL(h.metaRedirectURI(), h.signStateLink(link.AccountID, link.CreatedBy, link.ID))})
}

// PublicMetaLinkPages handles GET /public/meta/link/pages?s=: the Pages the
// login brought, to choose one.
func (h *Handler) PublicMetaLinkPages(c *gin.Context) {
	accountID, _, ok := h.readSelect(c.Query("s"))
	if !ok {
		c.JSON(http.StatusGone, gin.H{"status": "expired"})
		return
	}
	pages, err := db.ListMetaPages(c.Request.Context(), h.Accounts, accountID)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	views := []pageView{}
	for _, p := range pages {
		views = append(views, pageView{ID: p.PageID, Name: p.Name, Picture: p.Picture, Instagram: p.IGUserID != "", Selected: p.Selected, Subscribed: p.Subscribed})
	}
	c.JSON(http.StatusOK, gin.H{"pages": views})
}

// PublicMetaLinkSelect handles POST /public/meta/link/pages {s, page_id}.
func (h *Handler) PublicMetaLinkSelect(c *gin.Context) {
	var req struct {
		S      string `json:"s"`
		PageID string `json:"page_id"`
	}
	_ = c.ShouldBindJSON(&req)
	accountID, linkID, ok := h.readSelect(req.S)
	if !ok || req.PageID == "" {
		c.JSON(http.StatusGone, gin.H{"status": "expired"})
		return
	}
	ctx := c.Request.Context()
	if link, err := db.GetMetaLink(ctx, h.Accounts, linkID); err != nil || link.AccountID != accountID || link.UsedAt == nil {
		c.JSON(http.StatusGone, gin.H{"status": "expired"})
		return
	}
	if err := h.selectPage(ctx, accountID, req.PageID); err != nil {
		respondError(c, http.StatusNotFound, "Esa página no está en tu conexión.")
		return
	}
	_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), accountID, nil, "meta_page_selected", "Página elegida desde el enlace de conexión")
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
