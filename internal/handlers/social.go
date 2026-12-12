package handlers

// "Facebook e Instagram": what accepting a suggestion of the facebook
// section does (insights/facebook.go). The owner approves in the panel
// (the suggestion shows the exact text); AndRho executes; the ERP's
// andrho_social module records what was published, where and when, and
// the staff works the Marketplace drafts there. Meta tokens never reach
// the ERP: andrho-api does all the talking with Meta.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/insights"
	"github.com/IngeniosoHacker/andrho-api/internal/meta"
	"github.com/IngeniosoHacker/andrho-api/internal/odoo"
)

const (
	socialModule    = "andrho_social"
	socialPostModel = "andrho.social.post"
)

// Signed links to product images: Instagram and the catalog download the
// images themselves, and the ERP isn't public. A link names one product of
// one account and expires.
const (
	igMediaTTL      = 2 * time.Hour
	catalogMediaTTL = 400 * 24 * time.Hour // Meta re-reads catalog images; every sync renews them
)

func (h *Handler) mediaKey() []byte {
	k := sha256.Sum256([]byte("andrho-media:" + h.Cfg.JWTSecret))
	return k[:]
}

// mediaToken is base64url(account uuid ‖ product id ‖ expiry) + "." + MAC.
func (h *Handler) mediaToken(accountID string, productID int, ttl time.Duration) string {
	acc, _ := uuid.Parse(accountID)
	payload := make([]byte, 16+8+8)
	copy(payload, acc[:])
	binary.BigEndian.PutUint64(payload[16:], uint64(productID))
	binary.BigEndian.PutUint64(payload[24:], uint64(time.Now().Add(ttl).Unix()))
	mac := hmac.New(sha256.New, h.mediaKey())
	mac.Write(payload)
	enc := base64.RawURLEncoding
	return enc.EncodeToString(payload) + "." + enc.EncodeToString(mac.Sum(nil)[:16])
}

func (h *Handler) parseMediaToken(tok string) (string, int, bool) {
	enc := base64.RawURLEncoding
	p, s, ok := strings.Cut(strings.TrimSuffix(tok, ".png"), ".")
	if !ok {
		return "", 0, false
	}
	payload, err1 := enc.DecodeString(p)
	sig, err2 := enc.DecodeString(s)
	if err1 != nil || err2 != nil || len(payload) != 32 {
		return "", 0, false
	}
	mac := hmac.New(sha256.New, h.mediaKey())
	mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)[:16]) {
		return "", 0, false
	}
	if time.Now().Unix() > int64(binary.BigEndian.Uint64(payload[24:])) {
		return "", 0, false
	}
	acc, _ := uuid.FromBytes(payload[:16])
	return acc.String(), int(binary.BigEndian.Uint64(payload[16:24])), true
}

func (h *Handler) mediaURL(accountID string, productID int, ttl time.Duration) string {
	return h.Cfg.PublicURL + "/public/media/" + h.mediaToken(accountID, productID, ttl) + ".png"
}

// PublicMedia serves a product's image to Meta from a signed link.
func (h *Handler) PublicMedia(c *gin.Context) {
	accountID, productID, ok := h.parseMediaToken(c.Param("token"))
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	cl, err := h.odooFor(c.Request.Context(), accountID)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	imgs, err := productImages(c.Request.Context(), cl, []int{productID})
	if err != nil || len(imgs[productID]) == 0 {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "public, max-age=3600")
	c.Data(http.StatusOK, http.DetectContentType(imgs[productID]), imgs[productID])
}

// --- The ERP side (andrho_social) --------------------------------------------

type erpProduct struct {
	ID          int
	Name        string
	Price       float64
	Qty         float64
	Description string
}

func erpProducts(ctx context.Context, cl *odoo.Client, ids []int) ([]erpProduct, error) {
	var rows []map[string]any
	if err := cl.SearchRead(ctx, "product.product", []any{[]any{"id", "in", ids}},
		[]string{"id", "name", "list_price", "qty_available", "description_sale"}, "", len(ids), &rows); err != nil {
		return nil, err
	}
	byID := map[int]erpProduct{}
	for _, r := range rows {
		p := erpProduct{ID: int(odoo.Num(r["id"])), Name: odoo.Str(r["name"]), Price: odoo.Num(r["list_price"]),
			Qty: odoo.Num(r["qty_available"]), Description: odoo.Str(r["description_sale"])}
		byID[p.ID] = p
	}
	out := []erpProduct{}
	for _, id := range ids { // keep the suggestion's order
		if p, ok := byID[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// productImages are the products' main images (image_1024), decoded.
func productImages(ctx context.Context, cl *odoo.Client, ids []int) (map[int][]byte, error) {
	var rows []map[string]any
	if err := cl.SearchRead(ctx, "product.product", []any{[]any{"id", "in", ids}}, []string{"id", "image_1024"}, "", len(ids), &rows); err != nil {
		return nil, err
	}
	out := map[int][]byte{}
	for _, r := range rows {
		if b64 := odoo.Str(r["image_1024"]); b64 != "" {
			if img, err := base64.StdEncoding.DecodeString(b64); err == nil {
				out[int(odoo.Num(r["id"]))] = img
			}
		}
	}
	return out, nil
}

// socialLog records one action in the ERP and returns the record's id.
func socialLog(ctx context.Context, cl *odoo.Client, vals map[string]any) int {
	var id int
	if err := cl.Exec(ctx, socialPostModel, "andrho_log", []any{vals}, nil, &id); err != nil {
		log.Printf("social: log in ERP: %v", err)
	}
	return id
}

func socialSetResult(ctx context.Context, cl *odoo.Client, id int, vals map[string]any) {
	if id == 0 {
		return
	}
	if err := cl.Exec(ctx, socialPostModel, "andrho_set_result", []any{[]int{id}, vals}, nil, nil); err != nil {
		log.Printf("social: update ERP record %d: %v", id, err)
	}
}

func odooTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

// --- Accepting a suggestion ----------------------------------------------------

var socialActions = map[string]bool{"meta_post": true, "meta_catalog_sync": true, "marketplace_draft": true}

// errSocialUser is a failure the owner can act on: its text is the report.
type errSocialUser struct{ msg string }

func (e errSocialUser) Error() string { return e.msg }

// runSocialAction executes an accepted facebook suggestion and closes it
// with the outcome. Runs detached from the request.
func (h *Handler) runSocialAction(accountID string, s db.Suggestion, act insights.Action) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	report, err := h.doSocialAction(ctx, accountID, s, act)
	if err != nil {
		msg := "No pudimos hacerlo todavía; vuelve a aceptarla en un momento."
		var u errSocialUser
		if errors.As(err, &u) {
			msg = u.msg
		} else if errors.Is(err, meta.ErrTokenInvalid) {
			msg = "Tu conexión con Facebook venció. Vuelve a conectar tu página y acepta la sugerencia otra vez."
		}
		log.Printf("social: %s for %s: %v", act.Type, accountID, err)
		_, _ = h.Accounts.Exec(ctx, `UPDATE suggestions SET status = 'sugerida', report = $2, updated_at = now() WHERE id = $1`, s.ID, msg)
		_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), accountID, nil, "suggestion_failed", msg)
		return
	}
	if err := db.FinishSuggestion(ctx, h.Accounts, s.ID, report); err != nil {
		log.Printf("social: finish %s: %v", s.ID, err)
	}
	_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), accountID, nil, "social_"+act.Type, report)
}

func (h *Handler) doSocialAction(ctx context.Context, accountID string, s db.Suggestion, act insights.Action) (string, error) {
	if len(act.ProductIDs) == 0 {
		return "", errSocialUser{"La sugerencia ya no tiene productos; espera la siguiente."}
	}
	cl, err := h.odooFor(ctx, accountID)
	if err != nil {
		return "", errSocialUser{"No pudimos entrar a tu ERP; vuelve a aceptarla en un momento."}
	}
	if !cl.HasModel(ctx, socialPostModel) {
		if _, err := cl.InstallModules(ctx, []string{socialModule}); err != nil {
			return "", fmt.Errorf("install %s: %w", socialModule, err)
		}
		odooClients.Delete(accountID)
		if cl, err = h.odooFor(ctx, accountID); err != nil {
			return "", err
		}
	}
	products, err := erpProducts(ctx, cl, act.ProductIDs)
	if err != nil {
		return "", err
	}
	if len(products) == 0 {
		return "", errSocialUser{"Esos productos ya no están en tu ERP."}
	}
	switch act.Type {
	case "meta_post":
		return h.socialPost(ctx, cl, accountID, s, act, products)
	case "meta_catalog_sync":
		return h.catalogSync(ctx, cl, accountID, s, products)
	case "marketplace_draft":
		var ids []int
		if err := cl.Exec(ctx, socialPostModel, "andrho_marketplace_drafts", []any{act.ProductIDs, s.ID}, nil, &ids); err != nil {
			return "", err
		}
		return fmt.Sprintf("Listo: %s en tu ERP (Redes sociales → Marketplace). Cópialo en Marketplace y márcalo como publicado.",
			plural(len(ids), "anuncio preparado", "anuncios preparados")), nil
	}
	return "", fmt.Errorf("unknown action %q", act.Type)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func productIDs(ps []erpProduct) []int {
	out := make([]int, len(ps))
	for i, p := range ps {
		out[i] = p.ID
	}
	return out
}

// socialPost publishes (or schedules) the approved caption with the
// products' photos on the Page and on Instagram.
func (h *Handler) socialPost(ctx context.Context, cl *odoo.Client, accountID string, s db.Suggestion, act insights.Action, products []erpProduct) (string, error) {
	page, err := h.selectedPage(ctx, accountID)
	if errors.Is(err, errNoPage) {
		return "", errSocialUser{"Conecta tu página de Facebook en AndRho y acepta la sugerencia otra vez."}
	}
	if err != nil {
		return "", err
	}
	imgs, err := productImages(ctx, cl, productIDs(products))
	if err != nil {
		return "", err
	}
	withPhoto := []erpProduct{}
	photos := []meta.Photo{}
	for _, p := range products {
		if img := imgs[p.ID]; len(img) > 0 && len(photos) < meta.IGMaxCarousel {
			withPhoto = append(withPhoto, p)
			photos = append(photos, meta.Photo{Data: img, Filename: fmt.Sprintf("producto-%d.png", p.ID)})
		}
	}
	if len(withPhoto) == 0 {
		return "", errSocialUser{"Ninguno de esos productos tiene foto en tu ERP. Agrégales una y acepta la sugerencia otra vez."}
	}
	caption := act.Caption // exactly what the owner approved
	var at time.Time
	if act.ScheduleAt != nil && time.Until(*act.ScheduleAt) > meta.MinScheduleAhead && time.Until(*act.ScheduleAt) < meta.MaxScheduleAhead {
		at = *act.ScheduleAt
	}
	ids := productIDs(withPhoto)
	base := func(channel string) map[string]any {
		v := map[string]any{"channel": channel, "caption": caption, "product_ids": ids, "suggestion_ref": s.ID, "page_ref": page.Name}
		if !at.IsZero() {
			v["kind"], v["state"], v["scheduled_at"] = "scheduled", "scheduled", odooTime(at)
		} else {
			v["kind"], v["state"] = "post", "published"
		}
		return v
	}
	done := []string{}
	igFailed := false
	wantFB, wantIG := false, false
	for _, ch := range act.Channels {
		wantFB = wantFB || ch == "facebook"
		wantIG = wantIG || ch == "instagram"
	}
	if !wantFB && !wantIG {
		wantFB = true
	}
	if wantFB {
		postID, err := h.Meta.PagePost(ctx, page.PageID, page.token, caption, photos, at)
		vals := base("facebook")
		if err != nil {
			vals["state"], vals["error"] = "failed", err.Error()
			socialLog(ctx, cl, vals)
			return "", err
		}
		vals["external_id"], vals["url"] = postID, "https://www.facebook.com/"+postID
		if at.IsZero() {
			vals["published_at"] = odooTime(time.Now())
		}
		socialLog(ctx, cl, vals)
		done = append(done, "tu página")
	}
	if wantIG && page.IGUserID != "" {
		vals := base("instagram")
		if !at.IsZero() {
			odooID := socialLog(ctx, cl, vals)
			pids := make([]int32, len(ids))
			for i, id := range ids {
				pids[i] = int32(id)
			}
			if _, err := db.QueueScheduledPost(ctx, h.Accounts, db.ScheduledPost{AccountID: accountID, PageID: page.PageID, IGID: page.IGUserID,
				Caption: caption, ProductIDs: pids, PublishAt: at, OdooPostID: odooID}); err != nil {
				// The ERP record must not stay "Programada" for a post that
				// will never go out.
				vals["state"], vals["error"] = "failed", err.Error()
				if odooID > 0 {
					socialSetResult(ctx, cl, odooID, map[string]any{"state": "failed", "error": err.Error()})
				}
				// The Page already has it: report what was done instead of
				// failing, or accepting again would post it twice there.
				if len(done) == 0 {
					return "", err
				}
				log.Printf("social: queue IG post for %s: %v", accountID, err)
			}
		} else {
			mediaID, err := h.igPublish(ctx, accountID, page.IGUserID, page.token, caption, ids)
			if err != nil {
				vals["state"], vals["error"] = "failed", err.Error()
				socialLog(ctx, cl, vals)
				if len(done) == 0 {
					return "", err
				}
			} else {
				vals["external_id"], vals["published_at"] = mediaID, odooTime(time.Now())
				socialLog(ctx, cl, vals)
			}
		}
		if vals["state"] != "failed" {
			done = append(done, "Instagram")
		} else {
			igFailed = true
		}
	}
	what := plural(len(withPhoto), "producto", "productos")
	note := ""
	if igFailed {
		note = " En Instagram no se pudo: el detalle queda en tu ERP."
	}
	if at.IsZero() {
		return fmt.Sprintf("Listo: publicamos %s en %s. Queda registrado en tu ERP (Redes sociales → Publicaciones).%s", what, strings.Join(done, " y "), note), nil
	}
	return fmt.Sprintf("Listo: programamos %s en %s para el %s. Queda registrado en tu ERP (Redes sociales → Publicaciones).%s",
		what, strings.Join(done, " y "), at.In(time.FixedZone("GT", -6*3600)).Format("02/01 a las 15:04"), note), nil
}

func (h *Handler) igPublish(ctx context.Context, accountID, igUserID, token, caption string, productIDs []int) (string, error) {
	if h.Cfg.PublicURL == "" {
		return "", errors.New("social: API_PUBLIC_URL is not set: Instagram can't download the images")
	}
	urls := []string{}
	for _, id := range productIDs {
		urls = append(urls, h.mediaURL(accountID, id, igMediaTTL))
	}
	return h.Meta.IGPublish(ctx, igUserID, token, caption, urls)
}

// catalogSync adds the products to the business's Meta catalog, creating
// the catalog the first time.
func (h *Handler) catalogSync(ctx context.Context, cl *odoo.Client, accountID string, s db.Suggestion, products []erpProduct) (string, error) {
	if h.Cfg.PublicURL == "" {
		return "", errors.New("social: API_PUBLIC_URL is not set: Meta can't download the images")
	}
	ma, err := db.GetMetaAccount(ctx, h.Accounts, accountID)
	if errors.Is(err, db.ErrNotFound) {
		return "", errSocialUser{"Vuelve a conectar tu Facebook para darle a AndRho permiso de manejar tu catálogo, y acepta la sugerencia otra vez."}
	}
	if err != nil {
		return "", err
	}
	userToken, err := h.Secrets.Open(ma.UserToken)
	if err != nil {
		return "", err
	}
	page, err := h.selectedPage(ctx, accountID)
	if err != nil {
		return "", errSocialUser{"Conecta tu página de Facebook en AndRho y acepta la sugerencia otra vez."}
	}
	if ma.CatalogID == "" {
		biz, err := h.Meta.PageBusiness(ctx, page.PageID, userToken)
		if err != nil {
			return "", err
		}
		if biz == "" {
			return "", errSocialUser{"Tu página no está en un portafolio comercial de Meta. Agrégala a uno (business.facebook.com) y acepta la sugerencia otra vez."}
		}
		cat, err := h.Meta.CreateCatalog(ctx, biz, userToken, "AndRho · "+page.Name)
		if err != nil {
			return "", err
		}
		if err := db.SetMetaCatalog(ctx, h.Accounts, accountID, biz, cat); err != nil {
			return "", err
		}
		ma.BusinessID, ma.CatalogID = biz, cat
	}
	imgs, err := productImages(ctx, cl, productIDs(products))
	if err != nil {
		return "", err
	}
	items, synced := []meta.CatalogItem{}, []int{}
	for _, p := range products {
		if len(imgs[p.ID]) == 0 {
			continue // Meta rejects items without an image
		}
		desc := p.Description
		if desc == "" {
			desc = p.Name
		}
		items = append(items, meta.CatalogItem{RetailerID: fmt.Sprintf("odoo-%d", p.ID), Title: p.Name, Description: desc,
			Price: p.Price, Currency: "GTQ", InStock: p.Qty > 0, Link: "https://www.facebook.com/" + page.PageID,
			ImageLink: h.mediaURL(accountID, p.ID, catalogMediaTTL)})
		synced = append(synced, p.ID)
	}
	if len(items) == 0 {
		return "", errSocialUser{"Ninguno de esos productos tiene foto en tu ERP. Agrégales una y acepta la sugerencia otra vez."}
	}
	handles, err := h.Meta.SyncCatalog(ctx, ma.CatalogID, userToken, items)
	vals := map[string]any{"channel": "catalog", "kind": "catalog_sync", "product_ids": synced, "suggestion_ref": s.ID,
		"external_id": strings.Join(handles, ","), "page_ref": page.Name}
	if err != nil {
		vals["state"], vals["error"] = "failed", err.Error()
		socialLog(ctx, cl, vals)
		return "", err
	}
	vals["state"], vals["published_at"] = "published", odooTime(time.Now())
	socialLog(ctx, cl, vals)
	if err := cl.Exec(ctx, "product.product", "andrho_mark_catalog_synced", []any{synced}, nil, nil); err != nil {
		log.Printf("social: mark synced: %v", err)
	}
	skipped := ""
	if n := len(products) - len(synced); n > 0 {
		skipped = fmt.Sprintf(" %s sin foto quedaron fuera.", plural(n, "producto", "productos"))
	}
	return fmt.Sprintf("Listo: agregamos %s a tu catálogo de Meta.%s", plural(len(synced), "producto", "productos"), skipped), nil
}

// --- Scheduled Instagram posts ------------------------------------------------

// SocialLoop publishes the Instagram posts whose time came (the API can't
// schedule them; the Page posts are scheduled by Meta itself).
func (h *Handler) SocialLoop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			h.publishDue(ctx)
		}
	}
}

func (h *Handler) publishDue(ctx context.Context) {
	if !h.Meta.Enabled() {
		return
	}
	// Interrupted ones (a redeploy mid-publish): failed, the owner and the
	// ERP are told; not retried, since Instagram may already have them.
	if stuck, err := db.FailStuckScheduledPosts(ctx, h.Accounts, 15*time.Minute); err != nil {
		log.Printf("social: stuck posts: %v", err)
	} else {
		for _, p := range stuck {
			if cl, err := h.odooFor(ctx, p.AccountID); err == nil {
				socialSetResult(ctx, cl, p.OdooPostID, map[string]any{"state": "failed", "error": "Se interrumpió al publicar; revisa tu Instagram y prográmala otra vez si no salió."})
			}
			_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), p.AccountID, nil, "social_failed", "Una publicación programada en Instagram se interrumpió: revisa si salió.")
		}
	}
	due, err := db.ClaimDueScheduledPosts(ctx, h.Accounts, time.Now(), 20)
	if err != nil {
		log.Printf("social: due posts: %v", err)
		return
	}
	for i, p := range due {
		if ctx.Err() != nil {
			// Shutting down: what wasn't started goes back to the queue.
			for _, rest := range due[i:] {
				_ = db.ReleaseScheduledPost(context.WithoutCancel(ctx), h.Accounts, rest.ID)
			}
			return
		}
		h.publishScheduled(ctx, p)
	}
}

// publishScheduled publishes one claimed post. It runs on a context cut
// off from shutdown (with its own limit), so a redeploy doesn't leave it
// half done: Railway's grace period lets it finish and record the result.
func (h *Handler) publishScheduled(parent context.Context, p db.ScheduledPost) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Minute)
	defer cancel()
	ids := make([]int, len(p.ProductIDs))
	for i, id := range p.ProductIDs {
		ids[i] = int(id)
	}
	var cl *odoo.Client
	if c, err := h.odooFor(ctx, p.AccountID); err == nil {
		cl = c
	}
	page, err := h.pageFor(ctx, p.PageID)
	var mediaID string
	if err == nil {
		mediaID, err = h.igPublish(ctx, p.AccountID, p.IGID, page.token, p.Caption, ids)
	}
	if err != nil {
		log.Printf("social: scheduled post %d: %v", p.ID, err)
		_ = db.FinishScheduledPost(ctx, h.Accounts, p.ID, "failed", err.Error())
		if cl != nil {
			socialSetResult(ctx, cl, p.OdooPostID, map[string]any{"state": "failed", "error": err.Error()})
		}
		_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), p.AccountID, nil, "social_failed", "No pudimos publicar en Instagram la publicación programada.")
		return
	}
	_ = db.FinishScheduledPost(ctx, h.Accounts, p.ID, "published", "")
	if cl != nil {
		socialSetResult(ctx, cl, p.OdooPostID, map[string]any{"state": "published", "external_id": mediaID, "published_at": odooTime(time.Now())})
	}
}

// socialSources fills the insights' Facebook inputs from the selected Page.
func (h *Handler) socialSources(ctx context.Context, accountID string, src *insights.Sources) {
	if !h.Meta.Enabled() {
		return
	}
	page, err := h.selectedPage(ctx, accountID)
	if err != nil {
		return
	}
	src.HasPage, src.HasIG = true, page.IGUserID != ""
	posts, err := h.Meta.RecentPosts(ctx, page.PageID, page.token, 60)
	if err != nil {
		log.Printf("social: recent posts for %s: %v", accountID, err)
		return
	}
	for _, p := range posts {
		src.Posts = append(src.Posts, insights.SocialPost{Created: p.Created, Format: p.Format, Engagement: p.Engagement()})
	}
}
