package handlers

// Meta's privacy callbacks (required to go Live and for App Review):
//
//	POST /meta/data-deletion   the person asked Facebook to delete what AndRho got
//	                           from them: AndRho deletes the Pages they connected
//	                           (and their sealed tokens) and answers {url,
//	                           confirmation_code}
//	POST /meta/deauthorize     they removed AndRho from their Facebook: the same
//	GET  /public/meta/data-deletion/:code   the request's status, for
//	                           andrho.com/eliminar-datos/?codigo=…
//
// Both callbacks carry a signed_request checked with META_APP_SECRET.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/db"
)

func (h *Handler) MetaDataDeletion(c *gin.Context) { h.metaForget(c, "data_deletion") }

func (h *Handler) MetaDeauthorize(c *gin.Context) { h.metaForget(c, "deauthorize") }

func (h *Handler) metaForget(c *gin.Context, source string) {
	if !h.Meta.Enabled() {
		respondError(c, http.StatusServiceUnavailable, "meta not configured")
		return
	}
	userID, err := h.Meta.ParseSignedRequest(c.PostForm("signed_request"))
	if err != nil {
		respondError(c, http.StatusBadRequest, "invalid signed_request")
		return
	}
	ctx := c.Request.Context()
	pages, err := db.DeleteMetaPagesOfUser(ctx, h.Accounts, userID)
	if err != nil {
		log.Printf("meta: %s for %s: %v", source, userID, err)
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	accounts := map[string]bool{}
	for _, p := range pages {
		if tok, err := h.Secrets.Open(p.Token); err == nil {
			_ = h.Meta.Unsubscribe(ctx, p.PageID, tok) // best effort: the token may already be revoked
		}
		accounts[p.AccountID] = true
	}
	for acc := range accounts {
		_ = db.DeleteMetaAccount(ctx, h.Accounts, acc) // the login (user token) that connected them
		msg := "Facebook nos pidió borrar los datos de tu conexión: desconectamos tu página. Puedes volver a conectarla cuando quieras."
		if source == "deauthorize" {
			msg = "Quitaste a AndRho de tu Facebook: desconectamos tu página y borramos su acceso."
		}
		_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), acc, nil, "meta_"+source, msg)
	}
	raw := make([]byte, 8)
	_, _ = rand.Read(raw)
	code := strings.ToUpper(hex.EncodeToString(raw))
	if err := db.RecordMetaDataDeletion(ctx, h.Accounts, code, userID, source, len(pages)); err != nil {
		log.Printf("meta: record %s: %v", source, err)
	}
	if source == "deauthorize" {
		c.JSON(http.StatusOK, gin.H{"ok": true})
		return
	}
	c.JSON(http.StatusOK, gin.H{"url": h.siteOrigin() + "/eliminar-datos/?codigo=" + code, "confirmation_code": code})
}

// PublicMetaDataDeletion handles GET /public/meta/data-deletion/:code.
func (h *Handler) PublicMetaDataDeletion(c *gin.Context) {
	code := strings.ToUpper(strings.TrimSpace(c.Param("code")))
	if len(code) != 16 {
		c.JSON(http.StatusNotFound, gin.H{"status": "unknown"})
		return
	}
	d, err := db.GetMetaDataDeletion(c.Request.Context(), h.Accounts, code)
	if errors.Is(err, db.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"status": "unknown"})
		return
	}
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	status := "pending"
	if d.CompletedAt != nil {
		status = "done"
	}
	c.JSON(http.StatusOK, gin.H{"status": status, "code": d.Code, "requested_at": d.CreatedAt, "completed_at": d.CompletedAt})
}

// siteOrigin is andrho.com (from DASHBOARD_URL, which lives on it).
func (h *Handler) siteOrigin() string {
	if u, err := url.Parse(h.Cfg.DashboardURL); err == nil && u.Scheme != "" && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return "https://andrho.com"
}
