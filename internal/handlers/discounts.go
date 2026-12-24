package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/discounts"
	"github.com/IngeniosoHacker/andrho-api/internal/plans"
)

// Discount codes (internal/discounts): checked on /plans/quote, redeemed at
// signup, and managed by staff admins in the dashboard ("Códigos de
// descuento" and each client's detail).

// previewDiscount applies code to a price for plan without redeeming it:
// the applied discount, or the Spanish reason it doesn't apply.
func (h *Handler) previewDiscount(ctx context.Context, code, plan string, monthly, setup int) (*discounts.Applied, string) {
	c, err := db.GetDiscountCode(ctx, h.Accounts, code)
	if errors.Is(err, db.ErrNotFound) {
		return nil, discounts.Message(discounts.ErrNotFound)
	}
	if err != nil {
		return nil, discounts.Message(err)
	}
	if err := c.CanRedeem(plan, time.Now()); err != nil {
		return nil, discounts.Message(err)
	}
	a := discounts.Apply(c, monthly, setup)
	return &a, ""
}

// accountDiscount is the discount an account has, applied to what it pays
// today (account_plan), or nil. A code for other plans stops applying when
// the account changes plan.
func (h *Handler) accountDiscount(ctx context.Context, accountID string) (*db.AccountDiscount, *discounts.Applied) {
	d, err := db.GetAccountDiscount(ctx, h.Accounts, accountID)
	if err != nil {
		return nil, nil
	}
	p, err := db.GetAccountPlan(ctx, h.Accounts, accountID)
	if err != nil || !d.Code.ForPlan(p.Plan) {
		return &d, nil
	}
	a := discounts.Apply(d.Code, p.Total, p.SetupTotal)
	return &d, &a
}

// ---------------------------------------------------------------------
// /admin/discounts
// ---------------------------------------------------------------------

// AdminListDiscounts handles GET /admin/discounts.
func (h *Handler) AdminListDiscounts(c *gin.Context) {
	list, err := db.ListDiscountCodes(c.Request.Context(), h.Accounts)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]gin.H, 0, len(list))
	for _, d := range list {
		out = append(out, gin.H{"discount": d, "label": d.Label()})
	}
	c.JSON(http.StatusOK, gin.H{"codes": out, "plans": plans.IDs()})
}

// AdminCreateDiscount handles POST /admin/discounts.
func (h *Handler) AdminCreateDiscount(c *gin.Context) {
	var req discounts.Code
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "invalid request body")
		return
	}
	code, err := discounts.Validate(req, func(p string) bool { _, ok := plans.Get(p); return ok })
	if err != nil {
		respondError(c, http.StatusBadRequest, err.Error())
		return
	}
	// Plans are stored by their current id ("galactico" → "galaxy").
	for i, p := range code.Plans {
		code.Plans[i] = plans.Normalize(p)
	}
	claims, _ := currentClaims(c)
	ctx := c.Request.Context()
	if err := db.CreateDiscountCode(ctx, h.Accounts, code, claims.Sub); errors.Is(err, db.ErrDuplicate) {
		respondError(c, http.StatusConflict, "ya existe un código con ese nombre")
		return
	} else if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	saved, err := db.GetDiscountCode(ctx, h.Accounts, code.Code)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.JSON(http.StatusCreated, gin.H{"discount": saved, "label": saved.Label()})
}

// AdminGetDiscount handles GET /admin/discounts/:code: the code and the
// accounts that have it.
func (h *Handler) AdminGetDiscount(c *gin.Context) {
	ctx := c.Request.Context()
	d, err := db.GetDiscountCode(ctx, h.Accounts, c.Param("code"))
	if errors.Is(err, db.ErrNotFound) {
		respondError(c, http.StatusNotFound, "no existe ese código")
		return
	} else if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	accounts, err := db.ListRedemptions(ctx, h.Accounts, d.Code)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"discount": d, "label": d.Label(), "accounts": accounts})
}

// AdminUpdateDiscount handles PATCH /admin/discounts/:code: turn it on or
// off, its note, expiry or maximum uses (never its price).
func (h *Handler) AdminUpdateDiscount(c *gin.Context) {
	var req db.DiscountPatch
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.MaxRedemptions != nil && *req.MaxRedemptions < 0 {
		respondError(c, http.StatusBadRequest, "el máximo de usos no puede ser negativo")
		return
	}
	if req.Note != nil {
		n := strings.TrimSpace(*req.Note)
		req.Note = &n
	}
	ctx := c.Request.Context()
	if err := db.UpdateDiscountCode(ctx, h.Accounts, c.Param("code"), req); errors.Is(err, db.ErrNotFound) {
		respondError(c, http.StatusNotFound, "no existe ese código")
		return
	} else if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	d, err := db.GetDiscountCode(ctx, h.Accounts, c.Param("code"))
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"discount": d, "label": d.Label()})
}

// ---------------------------------------------------------------------
// A client's code: /admin/accounts/:site_id/discount
// ---------------------------------------------------------------------

type applyDiscountRequest struct {
	Code string `json:"code"`
}

// AdminApplyDiscount handles PUT /admin/accounts/:site_id/discount: gives an
// existing account a code (e.g. a test company created before codes
// existed). A 100% code leaves it comped.
func (h *Handler) AdminApplyDiscount(c *gin.Context) {
	var req applyDiscountRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Code) == "" {
		respondError(c, http.StatusBadRequest, "indica el código")
		return
	}
	ctx := c.Request.Context()
	acc, ok := h.adminAccount(c)
	if !ok {
		return
	}
	claims, _ := currentClaims(c)
	code, err := db.RedeemDiscount(ctx, h.Accounts, acc.ID, req.Code, acc.Plan, claims.Sub, time.Now())
	if err != nil {
		if strings.HasPrefix(err.Error(), "db:") {
			respondError(c, http.StatusInternalServerError, "internal error")
			return
		}
		respondError(c, http.StatusBadRequest, discounts.Message(err))
		return
	}
	_, applied := h.accountDiscount(ctx, acc.ID)
	_ = db.SetComped(ctx, h.Accounts, acc.ID, applied != nil && applied.Free)
	// A 100% code is as good as a payment: start what was waiting for it.
	if applied != nil && applied.Free {
		h.releaseAfterPayment(ctx, acc.ID, "Cuenta sin costo (código "+applied.Code+")")
	}
	_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), acc.ID, &claims.Sub, "discount_applied",
		"Código "+code.Code+" aplicado: "+code.Label())
	h.AdminGetClient(c)
}

// AdminRemoveDiscount handles DELETE /admin/accounts/:site_id/discount.
func (h *Handler) AdminRemoveDiscount(c *gin.Context) {
	ctx := c.Request.Context()
	acc, ok := h.adminAccount(c)
	if !ok {
		return
	}
	d, err := db.GetAccountDiscount(ctx, h.Accounts, acc.ID)
	if errors.Is(err, db.ErrNotFound) {
		h.AdminGetClient(c)
		return
	}
	if err != nil || db.RemoveDiscount(ctx, h.Accounts, acc.ID) != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	_ = db.SetComped(ctx, h.Accounts, acc.ID, false)
	claims, _ := currentClaims(c)
	_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), acc.ID, &claims.Sub, "discount_removed", "Código "+d.Code.Code+" quitado")
	h.AdminGetClient(c)
}
