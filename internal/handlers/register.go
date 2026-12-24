package handlers

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/analyzer"
	"github.com/IngeniosoHacker/andrho-api/internal/billing"
	"github.com/IngeniosoHacker/andrho-api/internal/brand"
	"github.com/IngeniosoHacker/andrho-api/internal/business"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/discounts"
	"github.com/IngeniosoHacker/andrho-api/internal/plans"
	"github.com/IngeniosoHacker/andrho-api/internal/provision"
	"github.com/IngeniosoHacker/andrho-api/internal/recommend"
)

// POST /auth/register is the signup with setup: the account, the package
// the business picked (plan + modules), what it told us (survey answers or a
// description), its brand ("Cuéntanos de tu negocio") and the provisioning
// of every service that needs it (internal/provision). Both signup paths
// (quick and custom) end here, through the checkout (internal/billing):
// the plan and its add-ons are priced from the catalog (internal/plans)
// and stored in account_plan; with PAYMENTS_ENABLED=false nothing is
// charged (billing_status pending_payment, payment_skipped). The site and
// its Creator task are only created when the plan or an add-on includes a
// website; otherwise it's recorded as offered (todo.md Parte B).

const (
	maxBrandEssence = 1000
	maxLogoBytes    = 1 << 20
)

type registerRequest struct {
	Email       string             `json:"email"`
	Password    string             `json:"password"`
	CompanyName string             `json:"company_name"`
	DisplayName string             `json:"display_name"`
	Setup       string             `json:"setup"`  // rapida | personalizada
	Plan        string             `json:"plan"`   // base | plataforma | despegue | en_orbita | galaxy
	Addons      []plans.Selection  `json:"addons"` // complementos of the next plan
	Modules     []string           `json:"modules"`
	Answers     *recommend.Answers `json:"answers"`
	Description string             `json:"description"`
	Phone       string             `json:"phone"`
	Brand       struct {
		Essence string `json:"essence"`
		Help    bool   `json:"help"` // no brand yet, wants AndRho to propose one
		Logo    string `json:"logo"` // data:image/png|jpeg|webp;base64,...
	} `json:"brand"`
	// The long signup's kit: logo, colors (and the palette kept), data
	// (tengo | crear | despues …); the files go to /account/assets after.
	Kit       *brand.Kit        `json:"kit"`
	Provision provision.Request `json:"provision"`
	// A discount code (internal/discounts), checked again here: the price
	// the browser showed is never trusted.
	DiscountCode string `json:"discount_code"`
	// PayNow: this signup shows the card payment at the end, so the
	// account's setup waits for it (see payFirst). Older signups don't
	// send it; PAY_BEFORE_PREPARE=true makes it the rule for everyone.
	PayNow bool `json:"pay_now"`
	VisitorID string `json:"visitor_id"` // the web tracker's _atrk_vid
}

var opaqueIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

var logoRe = regexp.MustCompile(`^data:(image/(?:png|jpeg|webp));base64,([A-Za-z0-9+/=\s]+)$`)

// Register handles POST /auth/register.
func (h *Handler) Register(c *gin.Context) {
	// The logo travels inside the JSON (base64): cap the body at 2 MB.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	var req registerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	req.CompanyName = strings.TrimSpace(req.CompanyName)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	req.Description = strings.TrimSpace(req.Description)
	req.Brand.Essence = strings.TrimSpace(req.Brand.Essence)
	if req.Setup != "personalizada" {
		req.Setup = "rapida"
	}
	if strings.TrimSpace(req.Plan) == "" {
		req.Plan = "despegue"
	}
	planID := plans.Normalize(req.Plan)
	if req.DisplayName == "" {
		req.DisplayName = req.CompanyName
	}

	switch {
	case !emailRe.MatchString(req.Email):
		respondError(c, http.StatusBadRequest, "invalid email")
		return
	case len(req.Password) < 8:
		respondError(c, http.StatusBadRequest, "password must be at least 8 characters")
		return
	case req.CompanyName == "" || utf8.RuneCountInString(req.CompanyName) > 120:
		respondError(c, http.StatusBadRequest, "company_name is required")
		return
	case planID == "":
		respondError(c, http.StatusBadRequest, "plan must be one of: "+strings.Join(plans.IDs(), ", "))
		return
	case utf8.RuneCountInString(req.Description) > analyzer.MaxDescription:
		respondError(c, http.StatusBadRequest, "la descripción no puede pasar de 2000 caracteres")
		return
	case utf8.RuneCountInString(req.Brand.Essence) > maxBrandEssence:
		respondError(c, http.StatusBadRequest, "la esencia de marca no puede pasar de 1000 caracteres")
		return
	}

	modules := []string{}
	seen := map[string]bool{}
	for _, m := range req.Modules {
		if _, ok := analyzer.Modules[m]; ok && !seen[m] && m != "creators" {
			seen[m] = true
			modules = append(modules, m)
		}
	}
	req.Plan = planID
	selection := billing.Selection{Plan: planID, Addons: req.Addons}
	if _, err := billing.Price(selection); err != nil {
		respondError(c, http.StatusBadRequest, quoteError(err))
		return
	}
	if limit := analyzer.PlanModuleLimit(req.Plan); limit >= 0 && len(modules) > limit {
		respondError(c, http.StatusBadRequest, "ese paquete incluye hasta "+strconv.Itoa(limit)+" módulos")
		return
	}

	var logoType string
	var logo []byte
	if req.Brand.Logo != "" {
		m := logoRe.FindStringSubmatch(req.Brand.Logo)
		if m == nil {
			respondError(c, http.StatusBadRequest, "el logo debe ser PNG, JPG o WebP")
			return
		}
		data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(m[2]), ""))
		if err != nil || len(data) == 0 {
			respondError(c, http.StatusBadRequest, "no pudimos leer el logo")
			return
		}
		if len(data) > maxLogoBytes {
			respondError(c, http.StatusBadRequest, "el logo no puede pesar más de 1 MB")
			return
		}
		if ct := http.DetectContentType(data); ct != m[1] {
			respondError(c, http.StatusBadRequest, "el logo no es la imagen que dice ser")
			return
		}
		logoType, logo = m[1], data
	}

	// A discount code that doesn't apply stops the signup with the reason
	// (the signup checked it on /plans/quote, so this is a race or a
	// hand-made request). It's redeemed once the account exists.
	discountCode := discounts.Normalize(req.DiscountCode)
	if discountCode != "" {
		code, err := db.GetDiscountCode(c.Request.Context(), h.Accounts, discountCode)
		if errors.Is(err, db.ErrNotFound) {
			err = discounts.ErrNotFound
		}
		if err == nil {
			err = code.CanRedeem(planID, time.Now())
		}
		if err != nil {
			respondError(c, http.StatusBadRequest, discounts.Message(err))
			return
		}
	}
	visitorID := ""
	if opaqueIDRe.MatchString(req.VisitorID) {
		visitorID = req.VisitorID
	}

	var answers json.RawMessage = []byte(`{}`)
	var sectors, salesMethods, socialNetworks []string
	hasWebsite := ""
	var kit *brand.Kit
	if req.Kit != nil {
		k := req.Kit.Sanitize()
		kit = &k
	}
	if req.Answers != nil {
		clean := analyzer.Sanitize(*req.Answers)
		sectors = clean.Sectors
		salesMethods, socialNetworks = clean.SalesMethods, clean.SocialNetworks
		hasWebsite = clean.HasWebsite
		answers, _ = json.Marshal(clean)
		if kit != nil {
			kit.TeamSize, kit.AccessUsers = clean.TeamSize, clean.AccessUsers
		}
	}
	var kitRaw json.RawMessage
	if kit != nil && !kit.Empty() {
		kitRaw, _ = json.Marshal(kit)
	} else {
		kit = nil
	}
	// The type of business: the configuration on top of the analysis.
	businessType := business.ClassifyAnswers(sectors, salesMethods, socialNetworks, req.Description)

	ctx := c.Request.Context()
	acc, user, status, msg := h.createAccountWithOwner(ctx, req.Email, req.Password, req.CompanyName, req.DisplayName, req.Plan)
	if status != 0 {
		respondError(c, status, msg)
		return
	}

	setup := db.AccountSetup{
		AccountID: acc.ID, Setup: req.Setup, Answers: answers, Description: req.Description, Modules: modules,
		Phone: strings.TrimSpace(req.Phone), BrandEssence: req.Brand.Essence, BrandHelp: req.Brand.Help,
		LogoType: logoType, Logo: logo, Kit: kitRaw,
		VisitorID: visitorID,
	}
	if err := db.SaveAccountSetup(ctx, h.Accounts, setup); err != nil {
		_ = db.DeleteAccount(ctx, h.Accounts, acc.ID)
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}

	// Checkout: price it, "charge" it (a no-op while payments are off) and
	// keep what was bought.
	checkout, err := billing.Checkout(ctx, h.Payments, acc.ID, selection)
	if err == nil && checkout.Status == "failed" {
		err = errors.New("payment not approved")
	}
	if err == nil {
		addons, _ := json.Marshal(boughtAddons(checkout.Quote))
		err = db.SaveAccountPlan(ctx, h.Accounts, db.AccountPlan{AccountID: acc.ID, Plan: checkout.Quote.Plan, Addons: addons,
			BasePrice: checkout.Quote.BasePrice, AddonsTotal: checkout.Quote.AddonsTotal, Total: checkout.Quote.Total, SetupTotal: checkout.Quote.SetupTotal,
			BillingStatus: checkout.Status, PaymentSkipped: checkout.Charge.Skipped, PaymentProvider: checkout.Charge.Provider,
			PaymentRef: checkout.Charge.Reference})
	}
	if err != nil {
		_ = db.DeleteAccount(ctx, h.Accounts, acc.ID)
		respondError(c, http.StatusPaymentRequired, "no pudimos completar el pago")
		return
	}
	var discount *discounts.Applied
	if discountCode != "" {
		code, err := db.RedeemDiscount(ctx, h.Accounts, acc.ID, discountCode, checkout.Quote.Plan, "", time.Now())
		if err != nil {
			_ = db.DeleteAccount(ctx, h.Accounts, acc.ID)
			respondError(c, http.StatusBadRequest, discounts.Message(err))
			return
		}
		a := discounts.Apply(code, checkout.Quote.Total, checkout.Quote.SetupTotal)
		discount = &a
		if a.Free {
			_ = db.SetComped(ctx, h.Accounts, acc.ID, true)
			checkout.Status = "comped"
		}
	}

	// The ERP always (with the Odoo modules these modules need), and meta,
	// whatsapp and web_page filled from the modules and the phone when the
	// request left them empty.
	_ = db.SetBusinessType(ctx, h.Accounts, acc.ID, businessType)
	pr := req.Provision
	pr.Fill(modules, setup.Phone)
	pr.FillType(businessType, hasWebsite)
	// Parte B: the site is always offered, but only built (service + Creator
	// task) when the plan or an add-on includes it.
	// Facebook e Instagram is locked on plans without Social: no job that
	// could never finish (it appears in the panel once the plan has it).
	if !checkout.Caps.Social {
		pr.Meta = ""
	}
	siteOffered := false
	if pr.WebPage != nil && *pr.WebPage && !checkout.Caps.Website {
		no := false
		pr.WebPage, siteOffered = &no, true
	}
	pacc := provision.Account{ID: acc.ID, ClientID: acc.SiteID, Company: acc.CompanyName, Plan: acc.Plan,
		OwnerEmail: user.Email, OwnerName: user.DisplayName}
	brief := provision.Brief{
		Company: acc.CompanyName, ClientID: acc.SiteID, Essence: req.Brand.Essence, BrandHelp: req.Brand.Help,
		HasLogo: len(logo) > 0, Modules: modules, Sectors: sectors,
		BusinessType: businessType, Site: siteOf(businessType), Kit: kit,
	}
	jobs, err := h.Provision.Plan(ctx, pacc, pr, brief)
	if err != nil {
		_ = db.ReleaseDiscount(ctx, h.Accounts, acc.ID)
		_ = db.DeleteAccount(ctx, h.Accounts, acc.ID)
		respondError(c, http.StatusBadRequest, "revisa el número de WhatsApp")
		return
	}
	// The logo is one of the account's files too (Creators download it;
	// its colors feed the palette), and a logo or colors AndRho has to
	// make is a task for a Creator.
	if len(logo) > 0 {
		_, _, _ = h.storeAsset(ctx, acc.ID, &user.ID, "logo", "logo"+logoExt[logoType], logo)
	}
	// Pay before we prepare: with card payments on, an account that has to
	// pay keeps its ERP, site, WhatsApp and brand task waiting for its
	// first payment (handlers/payments.go). A 100% code is "comped".
	monthlyDue := checkout.Quote.Total
	if discount != nil {
		monthlyDue = discount.MonthlyFinal
	}
	payFirst := h.mustPayFirst(checkout.Status, monthlyDue) && (req.PayNow || payBeforePrepare())
	if payFirst {
		jobs = h.holdForPayment(ctx, acc.ID, brief.Kit != nil)
	} else if err := h.Provision.BrandTask(ctx, pacc, brief); err != nil {
		log.Printf("register: %s brand task: %v", acc.SiteID, err)
	}

	var site any
	if siteOffered {
		if s, err := h.Provision.OfferSite(ctx, pacc); err == nil {
			site = gin.H{"host": s.Host, "status": s.Status}
		}
	}

	tokens, err := h.issueTokenPair(ctx, user, acc)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), acc.ID, &user.ID, "account_created",
		"Cuenta creada con el paquete "+req.Plan+" ("+req.Setup+"), "+plans.FormatQ(checkout.Quote.Total)+" al mes"+discountNote(discount))
	if !payFirst {
		h.Provision.RunAll(pacc, jobs)
	}

	c.JSON(http.StatusCreated, gin.H{
		"access_token": tokens.AccessToken, "refresh_token": tokens.RefreshToken,
		"account": acc.ToPublic(), "plan": acc.Plan, "modules": modules, "provisioning": jobs, "business_type": businessType,
		"discount": discount,
		"checkout": gin.H{"quote": checkout.Quote, "billing_status": checkout.Status, "payment_skipped": checkout.Charge.Skipped && checkout.Status != "comped" && !payFirst,
			// payment_required: pay now (POST /account/billing/checkout);
			// nothing is prepared until then.
			"payment_required": payFirst},
		"site":     site,
		"kit":      kit,
	})
}

// boughtAddons is what account_plan keeps: each add-on once, with its
// quantity as priced (never 0).
func boughtAddons(q plans.Quote) []plans.Selection {
	out := []plans.Selection{}
	for _, l := range q.Addons {
		out = append(out, plans.Selection{FeatureID: l.FeatureID, Qty: l.Qty})
	}
	return out
}

// AccountProvisioning handles GET /account/provisioning: the setup the
// signup recorded (without the logo bytes), every provisioning job and the
// Creators tasks for the account.
func (h *Handler) AccountProvisioning(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		respondError(c, http.StatusUnauthorized, "missing authorization")
		return
	}
	ctx := c.Request.Context()
	jobs, err := db.ListProvisioningJobs(ctx, h.Accounts, claims.AccountID)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	tasks, err := db.ListAccountCreatorTasks(ctx, h.Accounts, claims.AccountID)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "internal error")
		return
	}
	resp := gin.H{"jobs": jobs, "tasks": tasks, "setup": nil}
	if setup, err := db.GetAccountSetup(ctx, h.Accounts, claims.AccountID); err == nil {
		resp["setup"] = setup
	}
	c.JSON(http.StatusOK, resp)
}

// AccountLogo handles GET /account/logo: the logo uploaded at signup.
func (h *Handler) AccountLogo(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		respondError(c, http.StatusUnauthorized, "missing authorization")
		return
	}
	h.serveLogo(c, claims.AccountID)
}

func (h *Handler) serveLogo(c *gin.Context, accountID string) {
	setup, err := db.GetAccountSetup(c.Request.Context(), h.Accounts, accountID)
	if err != nil || len(setup.Logo) == 0 {
		respondError(c, http.StatusNotFound, "sin logo")
		return
	}
	c.Header("Cache-Control", "private, max-age=300")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, setup.LogoType, setup.Logo)
}

var logoExt = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}

func siteOf(businessType string) *business.Site {
	if p, ok := business.Get(businessType); ok {
		return &p.Site
	}
	return nil
}

// discountNote is what the account_created event adds for a code.
func discountNote(d *discounts.Applied) string {
	if d == nil {
		return ""
	}
	return ", con el código " + d.Code + " (" + d.Label + ")"
}
