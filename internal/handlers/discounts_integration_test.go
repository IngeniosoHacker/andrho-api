package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/auth"
	"github.com/IngeniosoHacker/andrho-api/internal/config"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/discounts"
	"github.com/IngeniosoHacker/andrho-api/internal/middleware"
)

// Discount codes and the clients view against a real Postgres:
// DISCOUNTS_IT_PG=postgres://… go test ./internal/handlers -run Discounts
func TestDiscountsAndClients(t *testing.T) {
	pgURL := os.Getenv("DISCOUNTS_IT_PG")
	if pgURL == "" {
		t.Skip("DISCOUNTS_IT_PG not set")
	}
	ctx := context.Background()
	pool, err := db.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	h := &Handler{Accounts: pool, Cfg: &config.Config{JWTSecret: "x"}}
	run := uuid.NewString()[:8]

	newAccount := func(name, plan string, total, setup int) (string, string) {
		acc, user := uuid.NewString(), uuid.NewString()
		site := "s" + run + name
		if _, err := pool.Exec(ctx, `INSERT INTO accounts (id, email, password_hash, company_name, site_id, plan) VALUES ($1, $2, 'x', $3, $4, $5)`,
			acc, name+run+"@t.dev", "Empresa "+name, site, plan); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, account_id, email, password_hash, display_name, role) VALUES ($1, $2, $3, 'x', $4, 'owner')`,
			user, acc, "u"+name+run+"@t.dev", "Dueña "+name); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveAccountPlan(ctx, pool, db.AccountPlan{AccountID: acc, Plan: plan, BasePrice: total, Total: total, SetupTotal: setup,
			BillingStatus: "pending_payment", PaymentSkipped: true, PaymentProvider: "noop"}); err != nil {
			t.Fatal(err)
		}
		return acc, user
	}
	andrho, staff := newAccount("andrho", "galaxy", 2990, 0)
	custAcc, customer := newAccount("cliente", "despegue", 750, 1500)
	if _, err := pool.Exec(ctx, `INSERT INTO staff (user_id, role) VALUES ($1, 'admin')`, staff); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	as := func(user, account string) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Set(middleware.AccountContextKey, &auth.AccessClaims{Sub: user, AccountID: account, Role: "owner"})
		}
	}
	admin := r.Group("/admin", as(staff, andrho), h.RequireStaff("admin"))
	admin.GET("/accounts", h.AdminListClients)
	admin.GET("/accounts/:site_id", h.AdminGetClient)
	admin.PUT("/accounts/:site_id/discount", h.AdminApplyDiscount)
	admin.DELETE("/accounts/:site_id/discount", h.AdminRemoveDiscount)
	admin.GET("/discounts", h.AdminListDiscounts)
	admin.POST("/discounts", h.AdminCreateDiscount)
	admin.GET("/discounts/:code", h.AdminGetDiscount)
	admin.PATCH("/discounts/:code", h.AdminUpdateDiscount)
	r.GET("/outsider/discounts", as(customer, "x"), h.RequireStaff("admin"), h.AdminListDiscounts)
	r.POST("/plans/quote", h.Quote)

	do := func(method, path string, body any) (int, map[string]any) {
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(b)))
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m
	}

	if code, _ := do("GET", "/outsider/discounts", nil); code != http.StatusForbidden {
		t.Fatalf("a customer reached /admin/discounts: %d", code)
	}

	test100, promo := "PRUEBA"+run, "PROMO"+run
	if code, m := do("POST", "/admin/discounts", map[string]any{"code": test100, "kind": "percent", "value": 100, "duration": "forever",
		"applies_to_setup": true, "note": "empresas de prueba"}); code != http.StatusCreated {
		t.Fatalf("create 100%%: %d %v", code, m)
	}
	if code, _ := do("POST", "/admin/discounts", map[string]any{"code": test100, "kind": "percent", "value": 5, "duration": "forever"}); code != http.StatusConflict {
		t.Fatalf("duplicate code: %d", code)
	}
	if code, m := do("POST", "/admin/discounts", map[string]any{"code": "x", "kind": "percent", "value": 5, "duration": "forever"}); code != http.StatusBadRequest {
		t.Fatalf("bad code accepted: %d %v", code, m)
	}
	if code, m := do("POST", "/admin/discounts", map[string]any{"code": promo, "kind": "percent", "value": 50, "duration": "repeating",
		"periods": 3, "plans": []string{"despegue"}, "max_redemptions": 1}); code != http.StatusCreated {
		t.Fatalf("create promo: %d %v", code, m)
	}

	// The quote: with a code, its price; with a bad one, why.
	_, q := do("POST", "/plans/quote", map[string]any{"plan": "despegue", "code": promo})
	if d, ok := q["discount"].(map[string]any); !ok || d["monthly_final"].(float64) != 375 || d["label"] != "50% por 3 meses" {
		t.Fatalf("quote with promo: %v", q)
	}
	_, q = do("POST", "/plans/quote", map[string]any{"plan": "base", "code": promo})
	if q["discount_error"] != "Ese código no aplica al plan que elegiste." {
		t.Fatalf("promo on base: %v", q)
	}
	_, q = do("POST", "/plans/quote", map[string]any{"plan": "base", "code": "NOEXISTE" + run})
	if q["discount_error"] == nil {
		t.Fatalf("unknown code: %v", q)
	}

	// Staff gives the customer the test code: comped, and it shows on the client.
	site := "s" + run + "cliente"
	code, m := do("PUT", "/admin/accounts/"+site+"/discount", map[string]any{"code": test100})
	if code != http.StatusOK {
		t.Fatalf("apply: %d %v", code, m)
	}
	if p := m["purchase"].(map[string]any); p["billing_status"] != "comped" || p["payment_skipped"] != false {
		t.Fatalf("100%% code must comp the account: %v", p)
	}
	if d := m["discount"].(map[string]any); d["applied"].(map[string]any)["free"] != true || d["applied_by"] == "" {
		t.Fatalf("client discount: %v", d)
	}
	// Then the promo instead: back to pending_payment, 50% off 750.
	_, m = do("PUT", "/admin/accounts/"+site+"/discount", map[string]any{"code": promo})
	if p := m["purchase"].(map[string]any); p["billing_status"] != "pending_payment" || p["payment_skipped"] != true {
		t.Fatalf("promo is not free: %v", p)
	}
	if a := m["discount"].(map[string]any)["applied"].(map[string]any); a["monthly_final"].(float64) != 375 || a["setup_final"].(float64) != 1500 {
		t.Fatalf("promo applied: %v", a)
	}
	// The promo had one use: another account can't take it.
	other, _ := newAccount("otra", "despegue", 750, 0)
	if _, err := db.RedeemDiscount(ctx, pool, other, promo, "despegue", "", time.Now()); err != discounts.ErrExhausted {
		t.Fatalf("second use of a 1-use code: %v", err)
	}
	// Re-applying the code an account already has doesn't count again.
	if _, err := db.RedeemDiscount(ctx, pool, custAcc, promo, "despegue", "", time.Now()); err != nil {
		t.Fatalf("same code again: %v", err)
	}
	if _, d := do("GET", "/admin/discounts/"+promo, nil); d["discount"].(map[string]any)["redeemed"].(float64) != 1 || len(d["accounts"].([]any)) != 1 {
		t.Fatalf("promo detail: %v", d)
	}

	// Many signups racing for the last uses of a code: never over the limit.
	race := "RACE" + run
	do("POST", "/admin/discounts", map[string]any{"code": race, "kind": "amount", "value": 100, "duration": "once", "max_redemptions": 3})
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := range 10 {
		acc, _ := newAccount("race"+string(rune('a'+i)), "base", 120, 0)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := db.RedeemDiscount(ctx, pool, acc, race, "base", "", time.Now()); err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if won != 3 {
		t.Fatalf("a 3-use code was redeemed %d times", won)
	}

	// Turned off: no new uses, but the list still shows it.
	off := false
	if code, _ := do("PATCH", "/admin/discounts/"+test100, map[string]any{"active": off}); code != http.StatusOK {
		t.Fatalf("deactivate: %d", code)
	}
	if _, err := db.RedeemDiscount(ctx, pool, other, test100, "despegue", "", time.Now()); err != discounts.ErrInactive {
		t.Fatalf("inactive code redeemed: %v", err)
	}

	// Removing the code.
	_, m = do("DELETE", "/admin/accounts/"+site+"/discount", nil)
	if m["discount"] != nil {
		t.Fatalf("removed discount still there: %v", m["discount"])
	}

	// The clients list: search, filters, and the detail's pieces.
	_, l := do("GET", "/admin/accounts?q="+run+"cliente", nil)
	if l["total"].(float64) != 1 {
		t.Fatalf("search: %v", l)
	}
	row := l["accounts"].([]any)[0].(map[string]any)
	if row["owner_name"] != "Dueña cliente" || row["total"].(float64) != 750 || row["users"].(float64) != 1 {
		t.Fatalf("client row: %v", row)
	}
	_, l = do("GET", "/admin/accounts?q="+run+"&status=comped", nil)
	if l["total"].(float64) != 0 {
		t.Fatalf("no comped accounts left in this run: %v", l)
	}
	if code, _ := do("GET", "/admin/accounts/nope"+run, nil); code != http.StatusNotFound {
		t.Fatalf("unknown site: %d", code)
	}
	_, detail := do("GET", "/admin/accounts/"+site, nil)
	if detail["account"].(map[string]any)["company_name"] != "Empresa cliente" || len(detail["events"].([]any)) < 3 {
		t.Fatalf("detail: %v", detail)
	}
}

func TestReleaseDiscount(t *testing.T) {
	pgURL := os.Getenv("DISCOUNTS_IT_PG")
	if pgURL == "" {
		t.Skip("DISCOUNTS_IT_PG not set")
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
	code := "UNO" + run
	if err := db.CreateDiscountCode(ctx, pool, discounts.Code{Code: code, Kind: "percent", Value: 10, Duration: "forever", Plans: []string{}, MaxRedemptions: 1}, ""); err != nil {
		t.Fatal(err)
	}
	acc := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO accounts (id, email, password_hash, company_name, site_id) VALUES ($1, $2, 'x', 'X', $3)`, acc, run+"@t.dev", "r"+run); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RedeemDiscount(ctx, pool, acc, code, "base", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.ReleaseDiscount(ctx, pool, acc); err != nil {
		t.Fatal(err)
	}
	if c, _ := db.GetDiscountCode(ctx, pool, code); c.Redeemed != 0 {
		t.Fatalf("released use still counted: %d", c.Redeemed)
	}
}
