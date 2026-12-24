package plans

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Complementos (2026-12-24, Propuesta_final.md). The same list on every
// plan, at the same price: only what adds capacity or uses someone's hours
// is sold apart (the software is in every plan). Prices are monthly, in
// quetzales with IVA.
//
// Capacity add-ons (Capacity: sucursales, pedidos) are capped: together
// they never cost more than the difference with the next plan. Past that
// the quote says to move up (Capped, UpgradeIsCheaper): the next plan
// gives more for the same money. FEL and messages aren't capped: they have
// a direct cost.
//
// A new add-on is one more entry in addonList (with its apply), and a
// price change is its Price: nothing else writes them.

// Addon is one complemento.
type Addon struct {
	FeatureID string `json:"feature_id"`
	Label     string `json:"label"`
	Detail    string `json:"detail"`
	// MaxQty is how many can be bought on a plan (see Addons).
	MaxQty int `json:"max_qty"`
	// Requires are capabilities the account must already have.
	Requires []string `json:"requires,omitempty"`
	// Price is per unit, quetzales al mes.
	Price int `json:"price"`
	// Capacity: counts toward the cap (the difference with the next plan).
	Capacity bool `json:"capacity"`
	// Unit says what one unit gives ("1 sucursal", "100 pedidos").
	Unit  string `json:"unit"`
	apply func(c *Capabilities, qty int)
}

// PerUnit says whether the add-on is bought by quantity.
func (a Addon) PerUnit() bool { return a.MaxQty > 1 }

func addLimit(field func(*Capabilities) *int, per int) func(*Capabilities, int) {
	return func(c *Capabilities, q int) {
		if f := field(c); *f != Unlimited {
			*f += per * q
		}
	}
}

// maxOther is the most of an uncapped add-on one account buys.
const maxOther = 20

var addonList = []Addon{
	{FeatureID: "sucursal_extra", Label: "Sucursal adicional", Unit: "1 sucursal", Price: 149, Capacity: true,
		Detail: "Una sucursal más, con sus ventas, su inventario y su caja.",
		apply:  addLimit(func(c *Capabilities) *int { return &c.Branches }, 1)},
	{FeatureID: "pedidos_extra", Label: "100 pedidos digitales más", Unit: "100 pedidos al mes", Price: 99, Capacity: true,
		Detail: "Cien pedidos más al mes por WhatsApp y en vivo.",
		apply:  addLimit(func(c *Capabilities) *int { return &c.DigitalOrders }, 100)},
	{FeatureID: "comandos_extra", Label: "100 avisos o comandos más", Unit: "100 al mes", Price: 25,
		Detail: "Cien avisos o comandos más de AndRho por WhatsApp al mes.",
		apply:  addLimit(func(c *Capabilities) *int { return &c.WhatsAppCommands }, 100)},
	{FeatureID: "creator_task", Label: "Tarea de Creators", Unit: "1 tarea al mes", Price: 399,
		Detail: "Un diseñador o programador hace una tarea para ti cada mes.",
		apply:  addLimit(func(c *Capabilities) *int { return &c.CreatorTasks }, 1)},
	{FeatureID: "soporte_llamada", Label: "Soporte por llamada", Unit: "1 hora al mes", Price: 175,
		Detail: "Una hora al mes en llamada con una persona de AndRho.",
		apply:  addLimit(func(c *Capabilities) *int { return &c.LiveSupportMinutes }, 60)},
}

// legacyAddons are the add-ons of the catalog before 2026-12-24, still in
// old accounts' account_plan.addons. Their capabilities are in every plan
// now, so they change nothing; the ones that still add capacity map to
// today's.
var legacyAddons = map[string]string{"soporte_vivo": "soporte_llamada"}

func addonByID(id string) (Addon, bool) {
	if to, ok := legacyAddons[id]; ok {
		id = to
	}
	for _, a := range addonList {
		if a.FeatureID == id {
			return a, true
		}
	}
	return Addon{}, false
}

// maxQty is how many of a can be bought on plan p: the capacity ones up to
// what the next plan has (beyond that, the next plan), the rest maxOther.
func maxQty(a Addon, p Plan) int {
	next, ok := Next(p.ID)
	switch a.FeatureID {
	case "sucursal_extra":
		if ok && next.Caps.Branches != Unlimited {
			return max(1, next.Caps.Branches-p.Caps.Branches)
		}
		return 50
	case "pedidos_extra":
		if ok {
			return max(1, (next.Caps.DigitalOrders-p.Caps.DigitalOrders+99)/100)
		}
		return 50
	}
	return maxOther
}

// Addons returns the add-ons offered on planID, with their limits there.
func Addons(planID string) []Addon {
	p := MustGet(planID)
	out := make([]Addon, 0, len(addonList))
	for _, a := range addonList {
		a.MaxQty = maxQty(a, p)
		out = append(out, a)
	}
	return out
}

// has reports whether caps already provide a requirement.
func has(c Capabilities, req string) bool {
	switch req {
	case "website":
		return c.Website
	case "whatsapp_avisos":
		return c.WhatsApp != ""
	case "social":
		return c.Social
	}
	return false
}

// requirementLabel says, for people, what a requirement is.
var requirementLabel = map[string]string{
	"website":         "Sitio web (compra el sitio)",
	"whatsapp_avisos": "AndRho por WhatsApp",
	"social":          "Facebook e Instagram",
}

// Requirement is one dependency of a feature and whether it's met.
type Requirement struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Met   bool   `json:"met"`
}

// AddonOffer is how a feature can be bought alone.
type AddonOffer struct {
	Price    int    `json:"price"` // per unit
	MaxQty   int    `json:"max_qty"`
	PerUnit  bool   `json:"per_unit"`
	Capacity bool   `json:"capacity"`
	Unit     string `json:"unit"`
}

// Feature is one add-on as the signup shows it ("Te puede interesar").
type Feature struct {
	FeatureID string        `json:"featureId"`
	Label     string        `json:"label"`
	Detail    string        `json:"detail"`
	Addon     *AddonOffer   `json:"addon"`
	Requires  []Requirement `json:"requires"`
	// Selectable is false while a requirement is missing.
	Selectable bool `json:"selectable"`
	// Needed: the business said it needs this (the signup's analysis).
	Needed bool `json:"needed"`
}

// NextPlanFeatures returns the plan after planID (nil on Galaxy) and the
// add-ons that can be bought on planID, most needed first: needs are the
// analysis' module keys (internal/analyzer's "necesidades detectadas"), in
// their order. Since every plan has all the software, the next plan only
// adds capacity: the add-ons are what can be bought before moving up.
func NextPlanFeatures(planID string, needs []string) (*Plan, []Feature, error) {
	p, ok := Get(planID)
	if !ok {
		return nil, nil, fmt.Errorf("%w: %q", ErrUnknownPlan, planID)
	}
	var next *Plan
	if n, ok := Next(p.ID); ok {
		next = &n
	}
	rank := needRank(needs)
	list := Addons(p.ID)
	out := make([]Feature, 0, len(list))
	for _, a := range list {
		f := Feature{FeatureID: a.FeatureID, Label: a.Label, Detail: a.Detail, Requires: []Requirement{}, Selectable: true,
			Addon: &AddonOffer{Price: a.Price, MaxQty: a.MaxQty, PerUnit: a.PerUnit(), Capacity: a.Capacity, Unit: a.Unit}}
		for _, r := range a.Requires {
			met := has(p.Caps, r)
			f.Requires = append(f.Requires, Requirement{ID: r, Label: requirementLabel[r], Met: met})
			f.Selectable = f.Selectable && met
		}
		_, f.Needed = rank[a.FeatureID]
		out = append(out, f)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, oki := rank[out[i].FeatureID]
		rj, okj := rank[out[j].FeatureID]
		if oki != okj {
			return oki
		}
		return oki && ri < rj
	})
	return next, out, nil
}

// featuresByNeed maps the analysis' modules (internal/analyzer.Modules) to
// the add-ons that serve them.
var featuresByNeed = map[string][]string{
	"redes":          {"pedidos_extra"},
	"redes_creacion": {"creator_task"},
	"marketing":      {"creator_task"},
	"whatsapp":       {"pedidos_extra", "comandos_extra"},
	"creators":       {"creator_task"},
	"logistica":      {"sucursal_extra"},
	"rutas":          {"sucursal_extra"},
}

func needRank(needs []string) map[string]int {
	rank := map[string]int{}
	for i, n := range needs {
		for _, f := range featuresByNeed[n] {
			if _, ok := rank[f]; !ok {
				rank[f] = i
			}
		}
	}
	return rank
}

// Selection is one add-on picked (Qty defaults to 1).
type Selection struct {
	FeatureID string `json:"feature_id"`
	Qty       int    `json:"qty"`
}

// QuoteLine is one priced add-on (or the website's construction).
type QuoteLine struct {
	FeatureID string `json:"featureId"`
	Label     string `json:"label"`
	Qty       int    `json:"qty"`
	Price     int    `json:"price"` // qty × unit price
}

// Quote is the monthly price of a plan plus add-ons (todo.md C3.1).
type Quote struct {
	Plan        string      `json:"plan"`
	BasePrice   int         `json:"basePrice"`
	Addons      []QuoteLine `json:"addons"`
	AddonsTotal int         `json:"addonsTotal"`
	Total       int         `json:"total"` // al mes
	// Charged once: the website's construction.
	Setup         []QuoteLine `json:"setup"`
	SetupTotal    int         `json:"setupTotal"`
	NextPlan      string      `json:"nextPlan,omitempty"` // "" on Galaxy
	NextPlanPrice int         `json:"nextPlanPrice,omitempty"`
	// UpgradeIsCheaper: the capacity add-ons reach the difference with the
	// next plan; the UI then recommends the next plan.
	UpgradeIsCheaper bool `json:"upgradeIsCheaper"`
	// Capped: the capacity add-ons were charged only up to the difference
	// with the next plan (CapCredit is what was left out).
	Capped    bool `json:"capped"`
	CapCredit int  `json:"capCredit"`
	// AnnualTotal: the monthly total paid yearly (AnnualMonths months).
	AnnualTotal int `json:"annualTotal"`
}

// Errors from CalculateAddonPrice (wrapped with details).
var (
	ErrUnknownPlan    = errors.New("plans: unknown plan")
	ErrNotOffered     = errors.New("plans: add-on not offered on this plan")
	ErrQty            = errors.New("plans: quantity out of range")
	ErrMissingRequire = errors.New("plans: missing requirement")
)

// CalculateAddonPrice prices planID plus the selected add-ons (and a
// website level). Quantities up to Addons' MaxQty; selecting the same
// add-on twice adds the quantities. The capacity add-ons are capped at the
// difference with the next plan.
func CalculateAddonPrice(planID string, selected []Selection) (Quote, error) {
	p, ok := Get(planID)
	if !ok {
		return Quote{}, fmt.Errorf("%w: %q", ErrUnknownPlan, planID)
	}
	q := Quote{Plan: p.ID, BasePrice: p.Price, Addons: []QuoteLine{}, Setup: []QuoteLine{}}
	if next, ok := Next(p.ID); ok {
		q.NextPlan, q.NextPlanPrice = next.ID, next.Price
	}
	byID := map[string]Addon{}
	for _, a := range Addons(p.ID) {
		byID[a.FeatureID] = a
	}
	qty := map[string]int{}
	order := []string{}
	var site *SiteOption
	for _, sel := range selected {
		id := strings.TrimSpace(sel.FeatureID)
		// The website: one level, on any plan that doesn't include it.
		if IsSite(id) {
			o, err := siteOffer(p.ID, id)
			if err != nil {
				return Quote{}, err
			}
			if site != nil && site.ID != o.ID {
				return Quote{}, fmt.Errorf("%w: un solo sitio por cuenta", ErrQty)
			}
			site = &o
			continue
		}
		if to, ok := legacyAddons[id]; ok {
			id = to
		}
		a, ok := byID[id]
		if !ok {
			return Quote{}, fmt.Errorf("%w: %q en %s", ErrNotOffered, id, p.ID)
		}
		n := sel.Qty
		if n == 0 {
			n = 1
		}
		if n < 0 {
			return Quote{}, fmt.Errorf("%w: %s", ErrQty, id)
		}
		if _, seen := qty[id]; !seen {
			order = append(order, id)
		}
		qty[id] += n
		if qty[id] > a.MaxQty {
			return Quote{}, fmt.Errorf("%w: %s admite hasta %d", ErrQty, id, a.MaxQty)
		}
		for _, r := range a.Requires {
			if !has(p.Caps, r) {
				return Quote{}, fmt.Errorf("%w: %s necesita %s", ErrMissingRequire, id, requirementLabel[r])
			}
		}
	}
	capacity := 0
	for _, id := range order {
		a := byID[id]
		line := QuoteLine{FeatureID: id, Label: a.Label, Qty: qty[id], Price: a.Price * qty[id]}
		q.Addons = append(q.Addons, line)
		q.AddonsTotal += line.Price
		if a.Capacity {
			capacity += line.Price
		}
	}
	// The cap: sucursales and pedidos never cost more than moving up.
	if q.NextPlan != "" {
		gap := q.NextPlanPrice - q.BasePrice
		if capacity >= gap {
			q.UpgradeIsCheaper = true
		}
		if capacity > gap {
			q.Capped, q.CapCredit = true, capacity-gap
			q.AddonsTotal -= q.CapCredit
		}
	}
	if site != nil {
		label := site.Label
		if site.Upgrade {
			label += " (mejora)"
		}
		// An upgrade over an included site keeps the same upkeep: no line.
		if site.Monthly > 0 {
			q.Addons = append(q.Addons, QuoteLine{FeatureID: site.FeatureID, Label: "Mantenimiento: " + label, Qty: 1, Price: site.Monthly})
			q.AddonsTotal += site.Monthly
		}
		q.Setup = append(q.Setup, QuoteLine{FeatureID: site.FeatureID, Label: "Construcción: " + label, Qty: 1, Price: site.Setup})
		q.SetupTotal = site.Setup
	}
	q.Total = q.BasePrice + q.AddonsTotal
	q.AnnualTotal = q.Total * AnnualMonths
	return q, nil
}

// Effective is what an account on planID with these add-ons can do. Add-ons
// that aren't sold anymore (the catalog before 2026-12-24) change nothing:
// every plan has their capabilities now.
func Effective(planID string, addons []Selection) Capabilities {
	p := MustGet(planID)
	c := p.Caps
	for _, sel := range addons {
		n := sel.Qty
		if n <= 0 {
			n = 1
		}
		// The website (and the add-ons that sold it before it was a product).
		if l, ok := siteByFeature(sel.FeatureID); ok {
			l.applyTo(&c)
			continue
		}
		a, ok := addonByID(sel.FeatureID)
		if !ok || a.apply == nil {
			continue
		}
		a.apply(&c, n)
		c = keepBest(c, p.Caps)
	}
	return c
}

// keepBest never lets an add-on lower what the plan itself gives.
func keepBest(after, plan Capabilities) Capabilities {
	maxLimit := func(a, b int) int {
		if a == Unlimited || b == Unlimited {
			return Unlimited
		}
		if a > b {
			return a
		}
		return b
	}
	after.Branches = maxLimit(after.Branches, plan.Branches)
	after.Users = maxLimit(after.Users, plan.Users)
	after.SocialPosts = maxLimit(after.SocialPosts, plan.SocialPosts)
	if after.WhatsAppCommands < plan.WhatsAppCommands {
		after.WhatsAppCommands = plan.WhatsAppCommands
	}
	if plan.WhatsApp == "control" {
		after.WhatsApp = "control"
	}
	return after
}
