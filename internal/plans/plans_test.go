package plans

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// The catalog of Propuesta_final.md (2026-12-24).
func TestCatalog(t *testing.T) {
	want := map[string]struct {
		price, branches, orders, dte, sugg, posts, cmds int
	}{
		"base":      {249, 1, 50, 100, 5, 8, 30},
		"despegue":  {499, 3, 300, 250, 15, 30, 100},
		"en_orbita": {899, 6, 1000, 500, 40, 90, 200},
		"galaxy":    {1799, 15, 3000, 1000, 100, 200, 300},
	}
	if got := IDs(); !slices.Equal(got, []string{"base", "despegue", "en_orbita", "galaxy"}) {
		t.Fatalf("ids %v", got)
	}
	for id, w := range want {
		p, ok := Get(id)
		c := p.Caps
		if !ok || p.Price != w.price || c.Branches != w.branches || c.DigitalOrders != w.orders || c.DTE != w.dte ||
			c.Suggestions != w.sugg || c.SocialPosts != w.posts || c.WhatsAppCommands != w.cmds {
			t.Errorf("%s: %+v", id, p)
		}
		// The software is in every plan.
		if c.Users != Unlimited || c.ModuleLimit != Unlimited || !c.FEL || !c.Social || !c.LiveSale || !c.OwnNumber ||
			c.WhatsApp != "control" || !c.Workforce || c.CreatorTasks != 0 || c.Website {
			t.Errorf("%s software: %+v", id, c)
		}
	}
	if Normalize("plataforma") != "base" || Normalize("galactico") != "galaxy" || Normalize(" Despegue ") != "despegue" || Normalize("nada") != "" {
		t.Fatal("normalize")
	}
	if !MustGet("galaxy").Caps.ControlOwnNumber || MustGet("en_orbita").Caps.ControlOwnNumber {
		t.Fatal("control on own number is Galaxy's")
	}
	if MustGet("galaxy").Caps.LiveSupportMinutes != 30 || !MustGet("en_orbita").Caps.PrioritySupport || MustGet("despegue").Caps.PrioritySupport {
		t.Fatal("support")
	}
}

func TestAddonsSameOnEveryPlan(t *testing.T) {
	prices := map[string]int{"sucursal_extra": 149, "pedidos_extra": 99, "comandos_extra": 25, "creator_task": 399, "soporte_llamada": 175}
	for _, id := range IDs() {
		list := Addons(id)
		if len(list) != len(prices) {
			t.Fatalf("%s: %d add-ons", id, len(list))
		}
		for _, a := range list {
			if a.Price != prices[a.FeatureID] {
				t.Errorf("%s %s: Q%d", id, a.FeatureID, a.Price)
			}
		}
	}
	// Up to what the next plan has.
	max := func(plan, id string) int {
		for _, a := range Addons(plan) {
			if a.FeatureID == id {
				return a.MaxQty
			}
		}
		return -1
	}
	if max("base", "sucursal_extra") != 2 || max("despegue", "sucursal_extra") != 3 || max("en_orbita", "sucursal_extra") != 9 ||
		max("base", "pedidos_extra") != 3 || max("galaxy", "sucursal_extra") != 50 {
		t.Fatal("max qty")
	}
}

// The cap: sucursales and pedidos never cost more than the next plan.
func TestCapAndUpgrade(t *testing.T) {
	q, err := CalculateAddonPrice("base", []Selection{{FeatureID: "pedidos_extra"}})
	if err != nil || q.Total != 348 || q.UpgradeIsCheaper || q.Capped || q.AnnualTotal != 348*AnnualMonths {
		t.Fatalf("one pack %+v %v", q, err)
	}
	// Two branches (Q298) pass the Q250 gap: charged Q250, move up suggested.
	q, err = CalculateAddonPrice("base", []Selection{{FeatureID: "sucursal_extra", Qty: 2}})
	if err != nil || q.Total != 499 || !q.Capped || q.CapCredit != 48 || !q.UpgradeIsCheaper {
		t.Fatalf("two branches %+v %v", q, err)
	}
	// Messages and Creators are outside the cap.
	q, err = CalculateAddonPrice("base", []Selection{{FeatureID: "sucursal_extra", Qty: 2}, {FeatureID: "comandos_extra", Qty: 2}, {FeatureID: "creator_task"}})
	if err != nil || q.Total != 499+50+399 {
		t.Fatalf("uncapped %+v %v", q, err)
	}
	if _, err := CalculateAddonPrice("base", []Selection{{FeatureID: "sucursal_extra", Qty: 3}}); !errors.Is(err, ErrQty) {
		t.Fatalf("over max: %v", err)
	}
	if _, err := CalculateAddonPrice("base", []Selection{{FeatureID: "usuario_extra"}}); !errors.Is(err, ErrNotOffered) {
		t.Fatalf("old add-on: %v", err)
	}
	// Galaxy: no next plan, no cap.
	q, err = CalculateAddonPrice("galaxy", []Selection{{FeatureID: "sucursal_extra", Qty: 10}})
	if err != nil || q.Total != 1799+1490 || q.NextPlan != "" || q.Capped {
		t.Fatalf("galaxy %+v %v", q, err)
	}
}

func TestEffective(t *testing.T) {
	c := Effective("base", []Selection{{FeatureID: "sucursal_extra"}, {FeatureID: "pedidos_extra", Qty: 2}, {FeatureID: "creator_task"}, {FeatureID: "soporte_vivo"}})
	if c.Branches != 2 || c.DigitalOrders != 250 || c.CreatorTasks != 1 || c.LiveSupportMinutes != 60 {
		t.Fatalf("%+v", c)
	}
	// Old add-ons change nothing (every plan has them now).
	if c := Effective("despegue", []Selection{{FeatureID: "usuario_extra", Qty: 3}, {FeatureID: "facebook_instagram"}}); c != MustGet("despegue").Caps {
		t.Fatalf("legacy %+v", c)
	}
}

func TestNextPlanFeaturesNeededFirst(t *testing.T) {
	next, f, err := NextPlanFeatures("base", []string{"logistica", "whatsapp"})
	if err != nil || next == nil || next.ID != "despegue" || len(f) != 5 {
		t.Fatalf("%v %v %v", next, f, err)
	}
	if f[0].FeatureID != "sucursal_extra" || !f[0].Needed || f[1].FeatureID != "pedidos_extra" || !f[0].Addon.Capacity {
		t.Fatalf("order %+v", f[:2])
	}
	if next, f, _ := NextPlanFeatures("galaxy", nil); next != nil || len(f) != 5 {
		t.Fatalf("galaxy %v %d", next, len(f))
	}
}

func TestIncludes(t *testing.T) {
	inc := Includes(MustGet("despegue"))
	for _, want := range []string{"3 sucursales", "300 pedidos digitales al mes (WhatsApp y en vivo)", "250 facturas FEL al mes", "Usuarios ilimitados", "15 sugerencias de AndRho al mes", "Soporte por chat"} {
		if !slices.Contains(inc, want) {
			t.Errorf("despegue misses %q: %v", want, inc)
		}
	}
	g := strings.Join(Includes(MustGet("galaxy")), " | ")
	if !strings.Contains(g, "3,000 pedidos") || !strings.Contains(g, "1,000 facturas") || !strings.Contains(g, "con prioridad y 30 min de llamada") {
		t.Errorf("galaxy %s", g)
	}
}

func TestSite(t *testing.T) {
	// No plan includes a site: every level at full price, the same upkeep.
	for _, id := range IDs() {
		o := SiteOptions(id)
		if len(o) != 3 || o[0].Included || o[0].Setup != 1500 || o[1].Setup != 2500 || o[2].Setup != 4000 || o[0].Monthly != 199 || o[2].Monthly != 199 {
			t.Fatalf("%s %+v", id, o)
		}
	}
	q, err := CalculateAddonPrice("base", []Selection{{FeatureID: "sitio_tienda"}})
	if err != nil || q.Total != 249+199 || q.SetupTotal != 2500 {
		t.Fatalf("%+v %v", q, err)
	}
	if c := Effective("base", []Selection{{FeatureID: "sitio_tienda"}}); !c.Website || !c.Store || c.FullSite {
		t.Fatalf("%+v", c)
	}
	if c := Effective("base", []Selection{{FeatureID: "sitio_web_basico"}}); !c.Website {
		t.Fatal("legacy site")
	}
}

func TestBudgets(t *testing.T) {
	b := Budgets()
	if len(b) != 5 || b[0].ID != "hasta_249" || b[1].ID != "249_499" || b[1].Label != "De Q249 a Q498" || b[4].ID != "desde_1799" || b[4].Label != "Q1,799 o más" {
		t.Fatalf("%+v", b)
	}
}

func TestThousands(t *testing.T) {
	if thousands(1234567) != "1,234,567" || FormatQ(1799) != "Q1,799" || thousands(999) != "999" {
		t.Fatal(thousands(1234567))
	}
}
