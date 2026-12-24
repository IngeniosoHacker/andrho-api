package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/auth"
	"github.com/IngeniosoHacker/andrho-api/internal/billing"
	"github.com/IngeniosoHacker/andrho-api/internal/config"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/middleware"
)

// The catalog of 2026-12-24 against a real Postgres: unpaid purchases are
// repriced (Plataforma → Base, old site kept) and a yearly checkout
// charges plans.AnnualMonths months.
// PRICING_IT_PG=postgres://… go test ./internal/handlers -run Pricing
func TestPricingRepriceAndAnnual(t *testing.T) {
	pgURL := os.Getenv("PRICING_IT_PG")
	if pgURL == "" {
		t.Skip("PRICING_IT_PG not set")
	}
	ctx := context.Background()
	pool, err := db.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	run := uuid.NewString()[:8]
	newAccount := func(name, plan, status string, base, total int, addons string) (string, string) {
		acc, user := uuid.NewString(), uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO accounts (id, email, password_hash, company_name, site_id, plan) VALUES ($1, $2, 'x', $3, $4, $5)`,
			acc, name+run+"@t.dev", "Empresa "+name, "s"+run+name, plan); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, account_id, email, password_hash, display_name, role) VALUES ($1, $2, $3, 'x', $4, 'owner')`,
			user, acc, "u"+name+run+"@t.dev", "Dueña "+name); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveAccountPlan(ctx, pool, db.AccountPlan{AccountID: acc, Plan: plan, Addons: json.RawMessage(addons), BasePrice: base,
			AddonsTotal: total - base, Total: total, SetupTotal: 0, BillingStatus: status, PaymentSkipped: true, PaymentProvider: "noop"}); err != nil {
			t.Fatal(err)
		}
		return acc, user
	}
	plat, owner := newAccount("plat", "plataforma", "pending_payment", 349, 409, `[{"feature_id":"usuario_extra","qty":1},{"feature_id":"sucursal_extra","qty":1}]`)
	orbita, _ := newAccount("orbita", "en_orbita", "pending_payment", 1200, 1200, `[]`)
	if _, err := pool.Exec(ctx, `INSERT INTO account_sites (account_id, host, subdomain, status) VALUES ($1, $2, $2, 'live')`, orbita, "o"+run); err != nil {
		t.Fatal(err)
	}
	paid, _ := newAccount("paid", "despegue", "active", 750, 750, `[]`)

	h := &Handler{Accounts: pool, Cfg: &config.Config{JWTSecret: "x", DashboardURL: "https://panel.test/"}}
	h.RepriceUnpaidPlans(ctx)
	h.RepriceUnpaidPlans(ctx) // a second run changes nothing

	get := func(acc string) db.AccountPlan {
		p, err := db.GetAccountPlan(ctx, pool, acc)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Plataforma is Base; the extra user is gone (users are unlimited), the branch stays.
	if p := get(plat); p.Plan != "base" || p.BasePrice != 249 || p.Total != 249+149 || !addonsAre(p.Addons, "sucursal_extra") {
		t.Fatalf("plataforma %+v %s", p, p.Addons)
	}
	if a, _ := db.GetAccountByID(ctx, pool, plat); a.Plan != "base" {
		t.Fatalf("account plan %s", a.Plan)
	}
	// En órbita kept the store it had, now as the site add-on (upkeep only).
	if p := get(orbita); p.BasePrice != 899 || p.Total != 899+199 || p.SetupTotal != 0 {
		t.Fatalf("en_orbita %+v %s", p, p.Addons)
	}
	if caps, _ := h.accountCaps(ctx, orbita); !caps.Store {
		t.Fatal("en_orbita lost its store")
	}
	if p := get(paid); p.Total != 750 {
		t.Fatalf("a paid plan was repriced: %+v", p)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM account_events WHERE account_id = $1 AND type = 'plan_repriced'`, plat).Scan(&n)
	if n != 1 {
		t.Fatalf("plan_repriced events %d", n)
	}

	// The yearly checkout: one recurring item of 11 months, interval year.
	var sent map[string]any
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &sent)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "ch_" + run, "status": "unpaid", "checkout_url": "https://pay.test/ch", "live_mode": false})
	}))
	defer fake.Close()
	h.Recurrente = &billing.Recurrente{Key: "sk_test_x", BaseURL: fake.URL, HTTP: fake.Client()}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/account/billing/checkout", func(c *gin.Context) {
		c.Set(middleware.AccountContextKey, &auth.AccessClaims{Sub: owner, AccountID: plat, Role: "owner"})
	}, h.CreateBillingCheckout)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/account/billing/checkout", bytes.NewBufferString(`{"kind":"plan","interval":"year"}`)))
	if w.Code != http.StatusCreated {
		t.Fatalf("checkout %d %s", w.Code, w.Body)
	}
	item := sent["items"].([]any)[0].(map[string]any)
	if item["amount_in_cents"].(float64) != float64(398*11*100) || item["billing_interval"] != "year" || item["charge_type"] != "recurring" {
		t.Fatalf("item %+v", item)
	}
	ch, err := db.GetBillingCheckout(ctx, pool, "ch_"+run)
	if err != nil || ch.Interval != "year" || ch.Monthly != 398 {
		t.Fatalf("row %+v %v", ch, err)
	}
}

func addonsAre(raw json.RawMessage, ids ...string) bool {
	var list []struct {
		FeatureID string `json:"feature_id"`
	}
	if json.Unmarshal(raw, &list) != nil || len(list) != len(ids) {
		return false
	}
	for i, a := range list {
		if a.FeatureID != ids[i] {
			return false
		}
	}
	return true
}
