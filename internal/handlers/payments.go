package handlers

// Card payments with Recurrente (internal/billing/recurrente.go):
//
//   GET  /account/billing           what the account pays and its state
//   POST /account/billing/checkout  (owner) a checkout for the final amount
//   POST /account/billing/confirm   (owner) ask Recurrente if it was paid
//   POST /webhooks/recurrente       Recurrente's events (Svix-signed)
//
// We never trust the browser for "paid": confirm and the webhook both read
// the checkout from Recurrente's API before activating the plan.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/billing"
	"github.com/IngeniosoHacker/andrho-api/internal/brand"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/plans"
	"github.com/IngeniosoHacker/andrho-api/internal/provision"
)

// amountsDue is what the account pays with its discount code: monthly and
// the one-time website construction, in quetzales.
func (h *Handler) amountsDue(ctx context.Context, accountID string, p db.AccountPlan) (monthly, setup int, code string) {
	monthly, setup = p.Total, p.SetupTotal
	if d, applied := h.accountDiscount(ctx, accountID); applied != nil {
		monthly, setup, code = applied.MonthlyFinal, applied.SetupFinal, d.Code.Code
	}
	return monthly, setup, code
}

// annualAmount is a year paid at once: plans.AnnualMonths months, or 12
// with a discount code (the code and the free month don't add up).
func annualAmount(monthly int, code string) int {
	if code != "" {
		return monthly * 12
	}
	return monthly * plans.AnnualMonths
}

// GetBilling handles GET /account/billing.
func (h *Handler) GetBilling(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		respondError(c, http.StatusUnauthorized, "missing authorization")
		return
	}
	ctx := c.Request.Context()
	resp := gin.H{
		"enabled":     h.Recurrente.Enabled(),
		"sandbox":     h.Recurrente.Enabled() && h.Recurrente.Sandbox(),
		"test_amount": h.Recurrente.TestAmount,
	}
	p, err := db.GetAccountPlan(ctx, h.Accounts, claims.AccountID)
	if err != nil {
		resp["status"] = ""
		c.JSON(http.StatusOK, resp)
		return
	}
	monthly, setup, code := h.amountsDue(ctx, claims.AccountID, p)
	resp["status"] = p.BillingStatus
	resp["grace"] = billing.Grace(p.BillingStatus, p.FailedAt, time.Now())
	resp["grace_days"] = billing.GraceDays
	resp["provider"] = p.PaymentProvider
	resp["plan"] = p.Plan
	resp["monthly"] = monthly
	resp["annual"] = annualAmount(monthly, code)
	resp["annual_months"] = plans.AnnualMonths
	resp["billing_interval"] = p.Interval
	resp["setup"] = setup
	resp["code"] = code
	resp["setup_paid"], _ = db.SetupPaid(ctx, h.Accounts, claims.AccountID)
	// held: the account's setup waits for this payment.
	resp["held"], _ = db.HasHeldJobs(ctx, h.Accounts, claims.AccountID)
	list, _ := db.ListBillingCheckouts(ctx, h.Accounts, claims.AccountID, 10)
	resp["checkouts"] = list
	c.JSON(http.StatusOK, resp)
}

// returnURL is where Recurrente sends people back: the dashboard page that
// asked (must be an allowed origin), else DASHBOARD_URL.
func (h *Handler) returnURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err == nil && u.Host != "" && (u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"))) {
		origin := u.Scheme + "://" + u.Host
		if h.Cfg.AllowAllOrigins() {
			return u.String()
		}
		for _, o := range h.Cfg.AllowedOrigins {
			if strings.TrimRight(o, "/") == origin {
				return u.String()
			}
		}
	}
	return h.Cfg.DashboardURL
}

func withParam(raw, key, value string) string {
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return raw
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

type checkoutRequest struct {
	// Kind: plan (the monthly subscription, default) or setup (the
	// website's construction, once). Recurrente can't mix both.
	Kind      string `json:"kind"`
	ReturnURL string `json:"return_url"`
	// Interval: month (default) or year, for kind plan.
	Interval string `json:"interval"`
}

// CreateBillingCheckout handles POST /account/billing/checkout (owner).
func (h *Handler) CreateBillingCheckout(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		respondError(c, http.StatusUnauthorized, "missing authorization")
		return
	}
	if !h.Recurrente.Enabled() {
		respondError(c, http.StatusServiceUnavailable, "Los pagos con tarjeta todavía no están activos.")
		return
	}
	var req checkoutRequest
	_ = c.ShouldBindJSON(&req)
	ctx := c.Request.Context()
	acc, err := db.GetAccountByID(ctx, h.Accounts, claims.AccountID)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	p, err := db.GetAccountPlan(ctx, h.Accounts, acc.ID)
	if err != nil {
		respondError(c, http.StatusConflict, "Tu cuenta no tiene un paquete que cobrar.")
		return
	}
	if p.BillingStatus == "comped" {
		respondError(c, http.StatusConflict, "Tu cuenta no tiene costo: no hay nada que pagar.")
		return
	}
	monthly, setup, code := h.amountsDue(ctx, acc.ID, p)
	planName := plans.MustGet(p.Plan).Name
	test := h.Recurrente.TestAmount > 0
	var item billing.CheckoutItem
	switch req.Kind {
	case "", "plan":
		req.Kind = "plan"
		if p.BillingStatus == "active" {
			respondError(c, http.StatusConflict, "Tu plan ya está pagado.")
			return
		}
		setup = 0
		item = billing.CheckoutItem{Name: "AndRho " + planName, Amount: monthly, Recurring: true}
		if req.Interval == "year" {
			item.Name += " (anual)"
			item.Amount, item.Yearly = annualAmount(monthly, code), true
		} else {
			req.Interval = "month"
		}
	case "setup":
		if paid, _ := db.SetupPaid(ctx, h.Accounts, acc.ID); paid {
			respondError(c, http.StatusConflict, "La construcción de tu sitio ya está pagada.")
			return
		}
		monthly = 0
		item = billing.CheckoutItem{Name: "Construcción de tu sitio web", Amount: setup}
	default:
		respondError(c, http.StatusBadRequest, "kind: plan o setup")
		return
	}
	if item.Amount <= 0 {
		respondError(c, http.StatusConflict, "No hay nada que cobrar.")
		return
	}
	if test {
		item.Amount = h.Recurrente.TestAmount
		item.Name += " (prueba)"
		if req.Kind == "plan" {
			monthly = item.Amount
		} else {
			setup = item.Amount
		}
	}
	back := h.returnURL(req.ReturnURL)
	// Prefill the payer with who is paying; without it the checkout still works.
	var customer string
	if u, err := db.GetUserByID(ctx, h.Accounts, claims.Sub); err == nil && u.Email != "" {
		if customer, err = h.Recurrente.Customer(ctx, u.Email, u.DisplayName); err != nil {
			log.Printf("billing: customer %s: %v", acc.ID, err)
		}
	}
	ch, err := h.Recurrente.CreateCheckout(ctx, billing.CheckoutRequest{
		CustomerID: customer,
		Items:      []billing.CheckoutItem{item},
		SuccessURL: withParam(back, "pago", "ok"),
		CancelURL:  withParam(back, "pago", "cancelado"),
		Metadata:   map[string]string{"account_id": acc.ID, "site_id": acc.SiteID, "plan": p.Plan, "code": code, "kind": req.Kind, "interval": req.Interval},
	})
	if err != nil {
		log.Printf("billing: checkout %s: %v", acc.ID, err)
		respondError(c, http.StatusBadGateway, "No pudimos abrir el pago. Intenta de nuevo en un momento.")
		return
	}
	row := db.BillingCheckout{ID: ch.ID, AccountID: acc.ID, Kind: req.Kind, Interval: req.Interval, Plan: p.Plan, Monthly: monthly, Setup: setup, Code: code, Test: test, LiveMode: ch.LiveMode, Status: "unpaid"}
	if err := db.CreateBillingCheckout(ctx, h.Accounts, row, claims.Sub); err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.JSON(http.StatusCreated, gin.H{"checkout_id": ch.ID, "checkout_url": ch.CheckoutURL, "kind": req.Kind, "interval": req.Interval, "amount": item.Amount, "monthly": monthly, "setup": setup, "test": test, "sandbox": !ch.LiveMode})
}

// confirmCheckout asks Recurrente about a checkout of ours and, if paid,
// activates the account's plan (once).
func (h *Handler) confirmCheckout(ctx context.Context, id string) (bool, error) {
	row, err := db.GetBillingCheckout(ctx, h.Accounts, id)
	if err != nil {
		return false, err
	}
	if row.Status == "paid" {
		return true, nil
	}
	ch, err := h.Recurrente.GetCheckout(ctx, id)
	if err != nil {
		return false, err
	}
	if !ch.Paid() {
		return false, nil
	}
	if ch.Metadata["account_id"] != "" && ch.Metadata["account_id"] != row.AccountID {
		return false, fmt.Errorf("billing: checkout %s is for another account", id)
	}
	changed, err := db.MarkCheckoutPaid(ctx, h.Accounts, id, ch.LiveMode)
	if err != nil {
		return false, err
	}
	if changed {
		desc := fmt.Sprintf("Pago con tarjeta recibido: Q%d al mes", row.Monthly)
		if row.Interval == "year" {
			desc = fmt.Sprintf("Pago con tarjeta recibido: plan anual (Q%d al mes)", row.Monthly)
		}
		if row.Kind == "setup" {
			desc = fmt.Sprintf("Pago con tarjeta recibido: Q%d de la construcción del sitio", row.Setup)
		}
		if row.Test {
			desc += " (prueba)"
		}
		_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), row.AccountID, nil, "payment_received", desc)
		h.releaseAfterPayment(ctx, row.AccountID, "Pago confirmado")
	}
	return true, nil
}

type confirmRequest struct {
	CheckoutID string `json:"checkout_id"`
}

// ConfirmBillingCheckout handles POST /account/billing/confirm (owner).
func (h *Handler) ConfirmBillingCheckout(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		respondError(c, http.StatusUnauthorized, "missing authorization")
		return
	}
	if !h.Recurrente.Enabled() {
		respondError(c, http.StatusServiceUnavailable, "Los pagos con tarjeta todavía no están activos.")
		return
	}
	var req confirmRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.CheckoutID == "" {
		respondError(c, http.StatusBadRequest, "falta checkout_id")
		return
	}
	ctx := c.Request.Context()
	row, err := db.GetBillingCheckout(ctx, h.Accounts, req.CheckoutID)
	if err != nil || row.AccountID != claims.AccountID {
		respondError(c, http.StatusNotFound, "no existe ese pago")
		return
	}
	paid, err := h.confirmCheckout(ctx, req.CheckoutID)
	if err != nil {
		log.Printf("billing: confirm %s: %v", req.CheckoutID, err)
		respondError(c, http.StatusBadGateway, "No pudimos confirmar el pago con Recurrente. Intenta de nuevo en un momento.")
		return
	}
	status := ""
	if p, err := db.GetAccountPlan(ctx, h.Accounts, claims.AccountID); err == nil {
		status = p.BillingStatus
	}
	c.JSON(http.StatusOK, gin.H{"paid": paid, "billing_status": status})
}

// findCheckoutID finds our checkout id (ch_…) anywhere in a webhook body.
func findCheckoutID(v any) string {
	switch t := v.(type) {
	case map[string]any:
		if co, ok := t["checkout"].(map[string]any); ok {
			if id, ok := co["id"].(string); ok && strings.HasPrefix(id, "ch_") {
				return id
			}
		}
		for _, x := range t {
			if id := findCheckoutID(x); id != "" {
				return id
			}
		}
	case []any:
		for _, x := range t {
			if id := findCheckoutID(x); id != "" {
				return id
			}
		}
	case string:
		if strings.HasPrefix(t, "ch_") {
			return t
		}
	}
	return ""
}

// RecurrenteWebhook handles POST /webhooks/recurrente.
func (h *Handler) RecurrenteWebhook(c *gin.Context) {
	secret := strings.TrimSpace(os.Getenv("RECURRENTE_WEBHOOK_SECRET"))
	if secret == "" || !h.Recurrente.Enabled() {
		respondError(c, http.StatusServiceUnavailable, "webhook not configured")
		return
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		respondError(c, http.StatusBadRequest, "bad body")
		return
	}
	svixID := c.GetHeader("svix-id")
	if !billing.VerifySvix(secret, svixID, c.GetHeader("svix-timestamp"), c.GetHeader("svix-signature"), body, time.Now()) {
		respondError(c, http.StatusUnauthorized, "bad signature")
		return
	}
	var ev map[string]any
	if err := json.Unmarshal(body, &ev); err != nil {
		respondError(c, http.StatusBadRequest, "bad json")
		return
	}
	evType, _ := ev["event_type"].(string)
	if evType == "" {
		evType, _ = ev["type"].(string)
	}
	ctx := c.Request.Context()
	// Handling is idempotent; the delivery is recorded only once handled,
	// so a failure here is retried by Svix.
	if seen, err := db.WebhookDeliverySeen(ctx, h.Accounts, svixID); err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	} else if seen {
		c.JSON(http.StatusOK, gin.H{"ok": true, "duplicate": true})
		return
	}
	defer func() {
		if c.Writer.Status() == http.StatusOK {
			_ = db.RecordWebhookDelivery(context.WithoutCancel(ctx), h.Accounts, svixID, evType)
		}
	}()
	chID := findCheckoutID(ev)
	log.Printf("billing: webhook %s %s checkout=%s", svixID, evType, chID)
	if chID == "" {
		c.JSON(http.StatusOK, gin.H{"ok": true})
		return
	}
	if _, err := db.GetBillingCheckout(ctx, h.Accounts, chID); errors.Is(err, db.ErrNotFound) {
		c.JSON(http.StatusOK, gin.H{"ok": true}) // not ours (another integration)
		return
	}
	lower := strings.ToLower(evType)
	switch {
	case strings.Contains(lower, "fail") || strings.Contains(lower, "past_due") || strings.Contains(lower, "cancel"):
		// A monthly charge failed or the subscription ended: the plan
		// stops being active (only plans paid through this checkout).
		if acc, err := db.SetBillingStatusByRef(ctx, h.Accounts, chID, "failed"); err == nil && acc != "" {
			_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), acc, nil, "payment_failed", "Recurrente: "+evType)
		}
	default:
		if _, err := h.confirmCheckout(ctx, chID); err != nil {
			log.Printf("billing: webhook confirm %s: %v", chID, err)
			respondError(c, http.StatusBadGateway, "confirm failed") // Svix retries
			return
		}
		// A later monthly charge paid: a failed plan comes back.
		if strings.Contains(lower, "succeed") || strings.Contains(lower, "paid") {
			_, _ = db.SetBillingStatusByRef(ctx, h.Accounts, chID, "active")
		}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// mustPayFirst: with card payments on, an account still to pay gets
// nothing costly prepared until its first payment (pay before we prepare).
// Without RECURRENTE_SECRET_KEY nothing is held (accounts would wait
// forever).
func (h *Handler) mustPayFirst(billingStatus string, monthlyDue int) bool {
	return h.Recurrente.Enabled() && billingStatus == "pending_payment" && monthlyDue > 0
}

// payBeforePrepare: PAY_BEFORE_PREPARE=true holds every new account until
// it pays, not only those whose signup asked (pay_now). Turn it on once
// every site shows the payment.
func payBeforePrepare() bool { return os.Getenv("PAY_BEFORE_PREPARE") == "true" }

// accountMustPayFirst is mustPayFirst for a stored account: one already
// waiting for its payment, or any with PAY_BEFORE_PREPARE.
func (h *Handler) accountMustPayFirst(ctx context.Context, accountID string) bool {
	p, err := db.GetAccountPlan(ctx, h.Accounts, accountID)
	if err != nil {
		return false
	}
	if !payBeforePrepare() {
		if held, err := db.HasHeldJobs(ctx, h.Accounts, accountID); err != nil || !held {
			return false
		}
	}
	monthly, _, _ := h.amountsDue(ctx, accountID, p)
	return h.mustPayFirst(p.BillingStatus, monthly)
}

// holdForPayment keeps the account's runnable jobs waiting for payment
// (and its brand task, when there is one to open).
func (h *Handler) holdForPayment(ctx context.Context, accountID string, brandTask bool) []db.ProvisioningJob {
	jobs, err := db.HoldJobsForPayment(ctx, h.Accounts, accountID)
	if err != nil {
		log.Printf("billing: hold %s: %v", accountID, err)
	}
	if brandTask {
		_, _ = db.SetBrandTaskHeld(ctx, h.Accounts, accountID, true)
	}
	return jobs
}

// setupDue: the website's construction is still to pay (payments on).
func (h *Handler) setupDue(ctx context.Context, accountID string) bool {
	if !h.Recurrente.Enabled() {
		return false
	}
	p, err := db.GetAccountPlan(ctx, h.Accounts, accountID)
	if err != nil {
		return false
	}
	_, setup, _ := h.amountsDue(ctx, accountID, p)
	if setup <= 0 {
		return false
	}
	paid, err := db.SetupPaid(ctx, h.Accounts, accountID)
	return err == nil && !paid
}

// releaseAfterPayment starts what was waiting for the account's payments
// (paid, or a 100% code): everything once the plan is paid, except the
// website while its construction is still to pay.
func (h *Handler) releaseAfterPayment(ctx context.Context, accountID, why string) {
	ctx = context.WithoutCancel(ctx)
	p, err := db.GetAccountPlan(ctx, h.Accounts, accountID)
	if err != nil || (h.Recurrente.Enabled() && p.BillingStatus == "pending_payment") {
		return // the plan isn't paid yet: nothing starts
	}
	var keep []string
	if h.setupDue(ctx, accountID) {
		keep = []string{"website"}
	}
	jobs, err := db.ReleaseJobsAfterPayment(ctx, h.Accounts, accountID, keep)
	if err != nil {
		log.Printf("billing: release %s: %v", accountID, err)
		return
	}
	held, _ := db.SetBrandTaskHeld(ctx, h.Accounts, accountID, false)
	if len(jobs) == 0 && !held {
		return
	}
	pacc, err := h.ProvisionAccount(ctx, accountID)
	if err != nil {
		log.Printf("billing: release %s: %v", accountID, err)
		return
	}
	if held {
		if setup, err := db.GetAccountSetup(ctx, h.Accounts, accountID); err == nil {
			var kit brand.Kit
			if json.Unmarshal(setup.Kit, &kit) == nil {
				if err := h.Provision.BrandTask(ctx, pacc, provision.Brief{Company: pacc.Company, ClientID: pacc.ClientID, Essence: setup.BrandEssence, Kit: &kit}); err != nil {
					log.Printf("billing: brand task %s: %v", accountID, err)
				}
			}
		}
	}
	_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), accountID, nil, "provisioning_released", why+": empezamos a preparar "+releasedWhat(jobs)+".")
	h.Provision.RunAll(pacc, jobs)
}

func releasedWhat(jobs []db.ProvisioningJob) string {
	if len(jobs) == 1 && jobs[0].Kind == "website" {
		return "tu sitio web"
	}
	return "tu cuenta"
}
