package handlers

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/models"
)

// AndRho's customers, for staff admins ("Clientes AndRho" in the
// dashboard): the list and each one's detail. Read only, except for the
// discount code (discounts.go) and the ERP retry (admin_erp.go).

// AdminListClients handles GET /admin/accounts?q=&plan=&status=&limit=&offset=.
func (h *Handler) AdminListClients(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if limit < 1 || limit > 200 {
		limit = 50
	}
	offset = max(offset, 0)
	f := db.ClientFilter{Query: c.Query("q"), Plan: c.Query("plan"), Status: c.Query("status"), Limit: limit, Offset: offset}
	rows, total, err := db.ListClients(c.Request.Context(), h.Accounts, f)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"accounts": rows, "total": total, "limit": limit, "offset": offset})
}

// adminAccount reads the :site_id account, answering 404/500 itself.
func (h *Handler) adminAccount(c *gin.Context) (models.Account, bool) {
	acc, err := db.GetAccountBySiteID(c.Request.Context(), h.Accounts, c.Param("site_id"))
	if errors.Is(err, db.ErrNotFound) {
		respondError(c, http.StatusNotFound, "no existe esa cuenta")
		return acc, false
	}
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return acc, false
	}
	return acc, true
}

// AdminGetClient handles GET /admin/accounts/:site_id: everything staff
// needs about one customer, without secrets (no tokens, passwords or
// provisioning results).
func (h *Handler) AdminGetClient(c *gin.Context) {
	ctx := c.Request.Context()
	acc, ok := h.adminAccount(c)
	if !ok {
		return
	}

	users, err := db.ListUsersByAccount(ctx, h.Accounts, acc.ID)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	people := make([]gin.H, 0, len(users))
	for _, u := range users {
		people = append(people, gin.H{"email": u.Email, "name": u.DisplayName, "role": u.Role,
			"pending": u.PasswordHash == "", "created_at": u.CreatedAt})
	}

	var purchase any
	if p, err := db.GetAccountPlan(ctx, h.Accounts, acc.ID); err == nil {
		purchase = p
	}
	var discount any
	if d, applied := h.accountDiscount(ctx, acc.ID); d != nil {
		discount = gin.H{"code": d.Code, "label": d.Code.Label(), "periods_left": d.PeriodsLeft, "applied_by": d.AppliedBy,
			"redeemed_at": d.RedeemedAt, "applied": applied}
	}
	var setup any
	if s, err := db.GetAccountSetup(ctx, h.Accounts, acc.ID); err == nil {
		setup = gin.H{"setup": s.Setup, "answers": s.Answers, "description": s.Description, "modules": s.Modules,
			"phone": s.Phone, "brand_essence": s.BrandEssence, "brand_help": s.BrandHelp, "has_logo": s.HasLogo, "kit": s.Kit}
	}
	var site any
	if s, err := db.GetAccountSite(ctx, h.Accounts, acc.ID); err == nil {
		site = s
	}
	connections, _ := db.GetClientConnections(ctx, h.Accounts, acc.ID)

	jobs := []gin.H{}
	if list, err := db.ListProvisioningJobs(ctx, h.Accounts, acc.ID); err == nil {
		for _, j := range list {
			jobs = append(jobs, gin.H{"kind": j.Kind, "status": j.Status, "detail": j.Detail, "progress": j.Progress,
				"attempts": j.Attempts, "updated_at": j.UpdatedAt})
		}
	}
	events := []db.PublicAccountEvent{}
	if list, _, err := db.ListEvents(ctx, h.Accounts, acc.ID, 30, 0); err == nil {
		for _, e := range list {
			events = append(events, e.ToPublic())
		}
	}
	businessType, _ := db.BusinessType(ctx, h.Accounts, acc.ID)

	c.JSON(http.StatusOK, gin.H{
		"account": gin.H{"site_id": acc.SiteID, "company_name": acc.CompanyName, "email": acc.Email, "plan": acc.Plan,
			"business_type": businessType, "created_at": acc.CreatedAt},
		"users": people, "purchase": purchase, "discount": discount, "setup": setup, "site": site,
		"connections": connections, "provisioning": jobs, "events": events,
	})
}
