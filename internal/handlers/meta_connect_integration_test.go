//go:build integration

// The "Conectar Meta" link against a real Postgres and a fake Graph API:
//
//	LIVE_IT_PG=postgres://... go test -tags integration -run TestMetaConnectLink ./internal/handlers/
package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/auth"
	"github.com/IngeniosoHacker/andrho-api/internal/config"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/meta"
	"github.com/IngeniosoHacker/andrho-api/internal/provision"
	"github.com/IngeniosoHacker/andrho-api/internal/middleware"
	"github.com/IngeniosoHacker/andrho-api/internal/secret"
)

func TestMetaConnectLink(t *testing.T) {
	pgURL := os.Getenv("LIVE_IT_PG")
	if pgURL == "" {
		t.Skip("LIVE_IT_PG not set")
	}
	ctx := context.Background()
	pool, err := db.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	graph := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/oauth/access_token") && r.URL.Query().Get("code") == "BAD":
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"error":{"message":"temporarily unavailable"}}`))
		case strings.HasSuffix(r.URL.Path, "/oauth/access_token"):
			w.Write([]byte(`{"access_token":"USERTOKEN"}`))
		case strings.HasSuffix(r.URL.Path, "/me"):
			w.Write([]byte(`{"id":"FBU1"}`))
		case strings.HasSuffix(r.URL.Path, "/me/accounts"):
			w.Write([]byte(`{"data":[{"id":"PG1","name":"Tienda Uno","access_token":"PT1","instagram_business_account":{"id":"IG1"}},{"id":"PG2","name":"Tienda Dos","access_token":"PT2"}]}`))
		case strings.HasSuffix(r.URL.Path, "/subscribed_apps"):
			w.Write([]byte(`{"success":true}`))
		case strings.HasSuffix(r.URL.Path, "/debug_token"):
			w.Write([]byte(`{"data":{"is_valid":true,"expires_at":0,"data_access_expires_at":9999999999}}`))
		case strings.HasSuffix(r.URL.Path, "/me/permissions"):
			w.Write([]byte(`{"data":[{"permission":"pages_show_list","status":"granted"},{"permission":"catalog_management","status":"declined"}]}`))
		default:
			t.Errorf("graph: unexpected %s", r.URL.Path)
		}
	}))
	defer graph.Close()
	box, _ := secret.New("integration-secret-key-0123456789")
	h := &Handler{Accounts: pool, Secrets: box, Meta: meta.New("app", "appsecret", "v27.0", ""),
		Cfg: &config.Config{JWTSecret: "jwt", PublicURL: "https://api.test", DashboardURL: "https://dev.andrho.com/dashboard/"}}
	h.Meta.Graph = graph.URL

	newAccount := func(plan string) (string, string) {
		acc, user := uuid.NewString(), uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO accounts (id, email, password_hash, company_name, site_id, plan) VALUES ($1, $2, 'x', 'Tienda Ana', $3, $4)`,
			acc, acc+"@t.dev", "s"+acc[:8], plan); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, account_id, email, role) VALUES ($1, $2, $3, 'owner')`, user, acc, user+"@t.dev"); err != nil {
			t.Fatal(err)
		}
		return acc, user
	}
	acc, user := newAccount("plataforma")
	baseAcc, baseUser := newAccount("base")
	// The signup's "Facebook e Instagram" job, as an account from before
	// Conectar Meta left it: it moves to the owner, then is done on select.
	metaJob := uuid.NewString()
	if _, err := db.CreateProvisioningJob(ctx, pool, db.ProvisioningJob{ID: metaJob, AccountID: acc, Kind: "meta", Status: provision.StatusWaitingMeta}); err != nil {
		t.Fatal(err)
	}
	baseJob := uuid.NewString()
	if _, err := db.CreateProvisioningJob(ctx, pool, db.ProvisioningJob{ID: baseJob, AccountID: baseAcc, Kind: "meta", Status: provision.StatusWaitingMeta}); err != nil {
		t.Fatal(err)
	}
	if n := h.moveMetaJobsToOwner(ctx); n < 1 {
		t.Fatalf("move meta jobs: %d", n)
	}
	var baseStatus string
	_ = pool.QueryRow(ctx, `SELECT status FROM provisioning_jobs WHERE id = $1`, baseJob).Scan(&baseStatus)
	if baseStatus != provision.StatusWaitingMeta {
		t.Fatalf("Base has no Facebook: its job must not wait for the owner, got %s", baseStatus)
	}
	jobStatus := func() string {
		var st string
		_ = pool.QueryRow(ctx, `SELECT status FROM provisioning_jobs WHERE id = $1`, metaJob).Scan(&st)
		return st
	}
	if st := jobStatus(); st != provision.StatusWaitingClient {
		t.Fatalf("meta job before connecting: %s", st)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	as := func(account, user string) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Set(middleware.AccountContextKey, &auth.AccessClaims{Sub: user, AccountID: account, Role: "owner"})
		}
	}
	r.POST("/meta/links", as(acc, user), h.CreateMetaLink)
	r.GET("/meta/connection", as(acc, user), h.MetaConnection)
	r.POST("/base/meta/links", as(baseAcc, baseUser), h.CreateMetaLink)
	r.GET("/public/meta/link", h.PublicMetaLink)
	r.POST("/public/meta/link/start", h.PublicMetaLinkStart)
	r.GET("/public/meta/link/pages", h.PublicMetaLinkPages)
	r.POST("/public/meta/link/pages", h.PublicMetaLinkSelect)
	r.GET("/meta/callback", h.MetaCallback)
	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(b)))
		return w
	}
	jsonOf := func(w *httptest.ResponseRecorder) map[string]any {
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return m
	}

	// Base doesn't include Facebook: no link.
	if w := do("POST", "/base/meta/links", map[string]string{"via": "whatsapp"}); w.Code != http.StatusForbidden {
		t.Fatalf("base: %d", w.Code)
	}
	// Two links: only the newest works.
	old := jsonOf(do("POST", "/meta/links", map[string]string{"via": "copy"}))
	created := jsonOf(do("POST", "/meta/links", map[string]string{"via": "whatsapp"}))
	link, _ := url.Parse(created["url"].(string))
	tok := link.Query().Get("t")
	if link.Host != "dev.andrho.com" || link.Path != "/conectar/meta/" || !strings.Contains(created["whatsapp_url"].(string), "wa.me") {
		t.Fatalf("link %v", created)
	}
	oldURL, _ := url.Parse(old["url"].(string))
	if st := jsonOf(do("GET", "/public/meta/link?t="+oldURL.Query().Get("t"), nil))["status"]; st != "revoked" {
		t.Fatalf("old link %v", st)
	}
	info := jsonOf(do("GET", "/public/meta/link?t="+tok, nil))
	if info["status"] != "valid" || info["company"] != "Tienda Ana" || len(info["permissions"].([]any)) != len(meta.Scopes) {
		t.Fatalf("info %v", info)
	}
	if w := do("GET", "/public/meta/link?t="+strings.Repeat("x", 43), nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown token %d", w.Code)
	}
	start := jsonOf(do("POST", "/public/meta/link/start", map[string]string{"t": tok}))
	login, _ := url.Parse(start["url"].(string))
	state := login.Query().Get("state")

	// Cancelled at Facebook: the link still works.
	w := do("GET", "/meta/callback?state="+url.QueryEscape(state)+"&error=access_denied", nil)
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "r=cancelled") {
		t.Fatalf("cancel → %s", loc)
	}
	// Meta fails the exchange: the link isn't used up, the owner retries.
	w = do("GET", "/meta/callback?state="+url.QueryEscape(state)+"&code=BAD", nil)
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "r=error") {
		t.Fatalf("failed exchange → %s", loc)
	}
	if st := jsonOf(do("GET", "/public/meta/link?t="+tok, nil))["status"]; st != "valid" {
		t.Fatalf("link after a failed login: %v", st)
	}
	// Back from Facebook: consumed, tokens stored sealed, back with ?s=.
	w = do("GET", "/meta/callback?state="+url.QueryEscape(state)+"&code=C", nil)
	back, _ := url.Parse(w.Header().Get("Location"))
	if back.Query().Get("r") != "ok" || back.Query().Get("s") == "" {
		t.Fatalf("callback → %s", back)
	}
	ma, err := db.GetMetaAccount(ctx, pool, acc)
	if err != nil || bytes.Contains(ma.UserToken, []byte("USERTOKEN")) {
		t.Fatal("user token must be stored sealed", err)
	}
	// Used: a second login with the same link is refused.
	w = do("GET", "/meta/callback?state="+url.QueryEscape(state)+"&code=C", nil)
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "r=used") {
		t.Fatalf("reuse → %s", loc)
	}
	if st := jsonOf(do("GET", "/public/meta/link?t="+tok, nil))["status"]; st != "used" {
		t.Fatalf("status after use %v", st)
	}
	if w := do("POST", "/public/meta/link/start", map[string]string{"t": tok}); w.Code != http.StatusGone {
		t.Fatalf("start after use %d", w.Code)
	}
	// Two Pages: choose one, only among this account's.
	sel := back.Query().Get("s")
	pages := jsonOf(do("GET", "/public/meta/link/pages?s="+url.QueryEscape(sel), nil))["pages"].([]any)
	if len(pages) != 2 {
		t.Fatalf("pages %v", pages)
	}
	if w := do("POST", "/public/meta/link/pages", map[string]string{"s": sel, "page_id": "PG1"}); w.Code != http.StatusOK {
		t.Fatalf("select %d %s", w.Code, w.Body)
	}
	p, err := db.SelectedMetaPage(ctx, pool, acc)
	if err != nil || p.PageID != "PG1" || p.IGUserID != "IG1" {
		t.Fatalf("selected %+v %v", p, err)
	}
	if st := jobStatus(); st != provision.StatusDone {
		t.Fatalf("meta job after choosing the Page: %s", st)
	}
	// Someone else's select token can't pick this account's Page.
	if w := do("POST", "/public/meta/link/pages", map[string]string{"s": h.signSelect(baseAcc, "nope"), "page_id": "PG2"}); w.Code != http.StatusGone {
		t.Fatalf("foreign select %d", w.Code)
	}
	// The panel: connected, the declined permission is missing.
	conn := jsonOf(do("GET", "/meta/connection", nil))
	if conn["connected"] != true || conn["login"] != "ok" || conn["reconnect"] != true || conn["link"].(map[string]any)["status"] != "used" {
		t.Fatalf("connection %v", conn)
	}
	missing := map[string]bool{}
	for _, m := range conn["missing"].([]any) {
		missing[m.(map[string]any)["scope"].(string)] = true
	}
	if !missing["catalog_management"] || missing["pages_show_list"] {
		t.Fatalf("missing %v", missing)
	}
	// Every step is in the account's events.
	var types []string
	rows, _ := pool.Query(ctx, `SELECT type FROM account_events WHERE account_id = $1 ORDER BY created_at`, acc)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		types = append(types, s)
	}
	got := strings.Join(types, ",")
	for _, want := range []string{"meta_link_created", "meta_link_opened", "meta_link_used", "meta_connected", "meta_page_selected"} {
		if !strings.Contains(got, want) {
			t.Fatalf("events %s: missing %s", got, want)
		}
	}
	// Reconnecting: the same Facebook user keeps the catalog, another one
	// starts over (the new token may not manage the old catalog).
	if err := db.SetMetaCatalog(ctx, pool, acc, "BIZ1", "CAT1"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMetaUserToken(ctx, pool, acc, []byte("sealed"), user, "FBU1"); err != nil {
		t.Fatal(err)
	}
	if ma, _ := db.GetMetaAccount(ctx, pool, acc); ma.CatalogID != "CAT1" {
		t.Fatalf("same user lost the catalog: %+v", ma)
	}
	if err := db.SaveMetaUserToken(ctx, pool, acc, []byte("sealed"), user, "FBU2"); err != nil {
		t.Fatal(err)
	}
	if ma, _ := db.GetMetaAccount(ctx, pool, acc); ma.CatalogID != "" || ma.BusinessID != "" {
		t.Fatalf("another user kept the old catalog: %+v", ma)
	}
}
