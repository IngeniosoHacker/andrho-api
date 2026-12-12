//go:build integration

//	LIVE_IT_PG=postgres://... go test -tags integration -run TestMetaDataDeletion ./internal/handlers/
package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/config"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/meta"
	"github.com/IngeniosoHacker/andrho-api/internal/secret"
)

func TestMetaDataDeletion(t *testing.T) {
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
	unsub := 0
	graph := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/subscribed_apps") && r.Method == http.MethodDelete {
			unsub++
		}
		w.Write([]byte(`{"success":true}`))
	}))
	defer graph.Close()
	box, _ := secret.New("integration-secret-key-0123456789")
	h := &Handler{Accounts: pool, Secrets: box, Meta: meta.New("app", "appsecret", "v27.0", ""),
		Cfg: &config.Config{JWTSecret: "jwt", DashboardURL: "https://andrho.com/dashboard"}}
	h.Meta.Graph = graph.URL
	acc := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO accounts (id, email, password_hash, company_name, site_id, plan) VALUES ($1, $2, 'x', 'Tienda', $3, 'plataforma')`,
		acc, acc+"@t.dev", "s"+acc[:8]); err != nil {
		t.Fatal(err)
	}
	fbUser := "FB" + acc[:8]
	tok, _ := box.Seal("PT")
	for _, p := range []string{"P1" + acc[:6], "P2" + acc[:6]} {
		if err := db.SaveMetaPage(ctx, pool, db.MetaPage{PageID: p, AccountID: acc, Name: p, Token: tok, FBUserID: fbUser}, ""); err != nil {
			t.Fatal(err)
		}
	}
	other := "P3" + acc[:6]
	_ = db.SaveMetaPage(ctx, pool, db.MetaPage{PageID: other, AccountID: acc, Name: other, Token: tok, FBUserID: "someone-else"}, "")

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/meta/data-deletion", h.MetaDataDeletion)
	r.GET("/public/meta/data-deletion/:code", h.PublicMetaDataDeletion)
	sign := func(payload string) string {
		p := base64.RawURLEncoding.EncodeToString([]byte(payload))
		mac := hmac.New(sha256.New, []byte("appsecret"))
		mac.Write([]byte(p))
		return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) + "." + p
	}
	post := func(sr string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/meta/data-deletion", strings.NewReader(url.Values{"signed_request": {sr}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.ServeHTTP(w, req)
		return w
	}
	if w := post("forged.payload"); w.Code != http.StatusBadRequest {
		t.Fatalf("forged %d", w.Code)
	}
	w := post(sign(`{"algorithm":"HMAC-SHA256","user_id":"` + fbUser + `"}`))
	var res struct {
		URL  string `json:"url"`
		Code string `json:"confirmation_code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if w.Code != http.StatusOK || len(res.Code) != 16 || res.URL != "https://andrho.com/eliminar-datos/?codigo="+res.Code {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	pages, _ := db.ListMetaPages(ctx, pool, acc)
	if len(pages) != 1 || pages[0].PageID != other || unsub != 2 {
		t.Fatalf("left %+v, unsubscribed %d", pages, unsub)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/public/meta/data-deletion/"+res.Code, nil))
	if !strings.Contains(w.Body.String(), `"status":"done"`) {
		t.Fatalf("status %s", w.Body)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM account_events WHERE account_id = $1 AND type = 'meta_data_deletion'`, acc).Scan(&n)
	if n != 1 {
		t.Fatalf("events %d", n)
	}
}
