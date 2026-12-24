// Package plans is AndRho's plan catalog: the single source of the plans,
// their prices and limits, what each one can do (capabilities) and the
// complementos (add-ons) that sell the next plan's features one by one.
//
// Nothing else in AndRho writes a price or a limit by hand: the signup's
// suggestion (internal/analyzer), the website gate at signup (Parte B of
// todo.md), the suggestion quota and the UI (GET /plans, POST /plans/quote)
// all read it from here.
//
// Code asks capabilities, never plan names: `Effective(plan, addons).Website`,
// not `plan == "despegue"`.
package plans

import (
	"fmt"
	"strings"
)

// Unlimited marks a limit without a cap (sucursales, usuarios, sugerencias).
const Unlimited = -1

// Capabilities is what an account may do. Every gate in AndRho reads these.
type Capabilities struct {
	Branches int  `json:"branches"` // sucursales (-1 = ilimitadas)
	Users    int  `json:"users"`    // usuarios (-1 = ilimitados)
	Social   bool `json:"social"`   // Facebook e Instagram
	// SocialPosts: publications AndRho makes per month on the Page and
	// Instagram (one accepted "publícalo" suggestion = one, whatever the
	// channels). -1 = unlimited. Approved 2026-12-12: Plataforma 20,
	// Despegue and up unlimited.
	SocialPosts int `json:"social_posts"`
	// FEL: factura electrónica de la SAT. Not in Base on purpose: many of
	// AndRho's businesses aren't formal yet and shouldn't pay for invoicing
	// they can't use; it comes from Plataforma, the step up when they formalize.
	FEL bool `json:"fel"`
	// LiveSale: venta en vivo (founder/live-sale-spec.md): aparta con el
	// primer comentario, confirma por Messenger, tarjetas de envío y
	// publicación de lo no vendido. Needs Social, so from Plataforma.
	LiveSale bool `json:"live_sale"`
	// WhatsApp: "" (no), "avisos" (avisos y reportes) or "control" (control
	// total por comandos, WhatsAppCommands al mes).
	WhatsApp         string `json:"whatsapp"`
	WhatsAppCommands int    `json:"whatsapp_commands"`
	// OwnNumber: the store's own WhatsApp with its buyers (Embedded
	// Signup, 2026-11-27): live sales, confirmations and the CRM leave from
	// its number and name, never AndRho's. Every plan that sells live or by
	// WhatsApp (Plataforma and up); Meta bills its messages to the store.
	OwnNumber bool `json:"own_number"`
	// ControlOwnNumber: AndRho's control channel on the store's own number
	// too (Galaxy: monitoring with Coexistence), not only on AndRho's.
	ControlOwnNumber bool `json:"control_own_number"`
	// Workforce: personal en obra (andrho_workforce). Supervisors register
	// workers and crews by WhatsApp, so it comes with the WhatsApp control
	// channel: En órbita and Galaxy.
	Workforce bool `json:"workforce"`
	// Sitio web y SEO, as flags (todo.md A4.6). Only En órbita (tienda) and
	// Galaxy (pro) include one; any other plan buys it (site.go):
	//   Website  = sitio + SEO básico (robots, sitemap, canonical,
	//              LocalBusiness, verificación de Search Console)
	//   Store    = + tienda en línea (Product schema, sitemap de productos)
	//   FullSite = + páginas por sucursal y servicio, blog y landings
	Website  bool `json:"website"`
	Store    bool `json:"store"`
	FullSite bool `json:"full_site"`
	// Tareas de Creators al mes (sin contar la construcción del sitio).
	// Since the 2026-12-24 catalog no plan includes them: they're the
	// creator_task add-on (trabajo de personas, se paga aparte).
	CreatorTasks int `json:"creator_tasks"`
	// Soporte: "autoservicio" or "chat"; PrioritySupport answers first;
	// LiveSupportMinutes of calls a month (LiveSupportHours, the old unit,
	// stays for the add-ons sold by the hour).
	Support            string `json:"support"`
	PrioritySupport    bool   `json:"priority_support"`
	LiveSupportHours   int    `json:"live_support_hours"`
	LiveSupportMinutes int    `json:"live_support_minutes"`
	// What the dashboard already gated by plan before this catalog existed.
	Suggestions int `json:"suggestions"`  // sugerencias de AndRho al mes (-1 = ilimitadas)
	ModuleLimit int `json:"module_limit"` // módulos del análisis que caben en el plan (-1 = todos)
	// Capacity that sets the plans apart (2026-12-24, Propuesta_final.md):
	// DigitalOrders: pedidos por WhatsApp y del live al mes; DTE: facturas
	// FEL al mes; MigrationRows: filas de la migración inicial. Going over
	// never blocks a sale (see Overage).
	DigitalOrders int `json:"digital_orders"`
	DTE           int `json:"dte"`
	MigrationRows int `json:"migration_rows"`
}

// SEOLevel names the website capability for people ("" without a site).
func (c Capabilities) SEOLevel() string {
	switch {
	case c.FullSite:
		return "completo"
	case c.Store:
		return "tienda"
	case c.Website:
		return "basico"
	}
	return ""
}

// Plan is one plan of the catalog.
type Plan struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`  // "En órbita"
	Label   string       `json:"label"` // "Pro"
	Price   int          `json:"price"` // quetzales al mes
	Tagline string       `json:"tagline"`
	Caps    Capabilities `json:"capabilities"`
}

// Catalog, in ascending order. Since 2026-12-24 (Propuesta_final.md) all
// the software is in every plan (users, modules, FEL, redes, venta en vivo,
// pedidos, control por WhatsApp, personal en obra); plans differ in
// capacity (sucursales, pedidos digitales, facturas) and what uses people
// (Creators, sitio web, llamadas) is an add-on. Prices include IVA.
// Plataforma merged into Base.
var catalog = []Plan{
	{ID: "base", Name: "Base", Label: "Un local", Price: 249, Tagline: "Tu negocio completo, en un local.",
		Caps: caps(1, 8, 30, 50, 100, 1000, 5, false, 0)},
	{ID: "despegue", Name: "Despegue", Label: "En crecimiento", Price: 499, Tagline: "De 2 a 4 locales, o venta en línea todos los días.",
		Caps: caps(3, 30, 100, 300, 250, 5000, 15, false, 0)},
	{ID: "en_orbita", Name: "En órbita", Label: "Pro", Price: 899, Tagline: "Varios locales, cada uno con su encargado.",
		Caps: caps(6, 90, 200, 1000, 500, 5000, 40, true, 0)},
	{ID: "galaxy", Name: "Galaxy", Label: "Cadenas", Price: 1799, Tagline: "Tu cadena completa. Nada se queda en tierra.",
		Caps: withOwnControl(caps(15, 200, 300, 3000, 1000, 5000, 100, true, 30))},
}

// caps is a plan's capabilities: what every plan has plus its capacity.
func caps(branches, posts, commands, orders, dte, migration, suggestions int, priority bool, callMinutes int) Capabilities {
	return Capabilities{
		Branches: branches, Users: Unlimited, Social: true, SocialPosts: posts, FEL: true, LiveSale: true,
		WhatsApp: "control", WhatsAppCommands: commands, OwnNumber: true, Workforce: true,
		Support: "chat", PrioritySupport: priority, LiveSupportMinutes: callMinutes,
		Suggestions: suggestions, ModuleLimit: Unlimited,
		DigitalOrders: orders, DTE: dte, MigrationRows: migration,
	}
}

// withOwnControl adds AndRho's control channel on the store's own number.
func withOwnControl(c Capabilities) Capabilities {
	c.ControlOwnNumber = true
	return c
}

// AnnualMonths is what the yearly payment charges: 11 months for 12.
const AnnualMonths = 11

// Overage is what going over a capacity costs, the same on every plan
// (quetzales, IVA included). Sales are never blocked: past GraceRatio (or
// GraceHours) the extra is charged, and the capacity add-ons never add up
// to more than the difference with the next plan (CalculateAddonPrice).
type Overage struct {
	DTECents      int `json:"dte_cents"`      // por factura FEL extra
	OrdersPack    int `json:"orders_pack"`    // pedidos por paquete
	OrdersPrice   int `json:"orders_price"`   // precio del paquete
	CommandsPack  int `json:"commands_pack"`  // avisos o comandos por paquete
	CommandsPrice int `json:"commands_price"` // precio del paquete
	GracePercent  int `json:"grace_percent"`
	GraceHours    int `json:"grace_hours"`
}

// Overages is the current overage price list.
var Overages = Overage{DTECents: 25, OrdersPack: 100, OrdersPrice: 99, CommandsPack: 100, CommandsPrice: 25, GracePercent: 10, GraceHours: 72}

// legacy maps plan ids used before this catalog to their catalog id.
var legacy = map[string]string{"galactico": "galaxy", "plataforma": "base"}

// Normalize returns the catalog id for id (trimmed, lower-case, legacy ids
// mapped), or "" when it isn't a plan.
func Normalize(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if to, ok := legacy[id]; ok {
		id = to
	}
	if _, ok := index[id]; ok {
		return id
	}
	return ""
}

var index = map[string]int{}

func init() {
	for i, p := range catalog {
		index[p.ID] = i
	}
}

// All returns the plans in ascending order (a copy).
func All() []Plan { return append([]Plan(nil), catalog...) }

// IDs returns the plan ids in ascending order.
func IDs() []string {
	out := make([]string, len(catalog))
	for i, p := range catalog {
		out[i] = p.ID
	}
	return out
}

// Get returns the plan for id (legacy ids accepted).
func Get(id string) (Plan, bool) {
	i, ok := index[Normalize(id)]
	if !ok {
		return Plan{}, false
	}
	return catalog[i], true
}

// MustGet is Get for ids known to be valid; an unknown id falls back to base.
func MustGet(id string) Plan {
	if p, ok := Get(id); ok {
		return p
	}
	return catalog[0]
}

// Next returns the plan after id (false for Galaxy or an unknown id).
func Next(id string) (Plan, bool) {
	i, ok := index[Normalize(id)]
	if !ok || i+1 >= len(catalog) {
		return Plan{}, false
	}
	return catalog[i+1], true
}

// Rank is the plan's position (0 = base), -1 when unknown.
func Rank(id string) int {
	if i, ok := index[Normalize(id)]; ok {
		return i
	}
	return -1
}

// Includes is what a plan includes, in words, for the plan cards ("lista de
// lo incluido"). Built from the capabilities, never written per plan:
// capacity first (what changes between plans), then the software.
func Includes(p Plan) []string {
	c := p.Caps
	count := func(n int, one, many string) string {
		if n == Unlimited {
			return strings.ToUpper(many[:1]) + many[1:] + " ilimitados"
		}
		if n == 1 {
			return "1 " + one
		}
		return thousands(n) + " " + many
	}
	out := []string{
		strings.Replace(count(c.Branches, "sucursal", "sucursales"), "Sucursales ilimitados", "Sucursales ilimitadas", 1),
	}
	if c.DigitalOrders != 0 {
		out = append(out, count(c.DigitalOrders, "pedido digital al mes", "pedidos digitales al mes (WhatsApp y en vivo)"))
	}
	if c.FEL {
		if c.DTE > 0 {
			out = append(out, thousands(c.DTE)+" facturas FEL al mes")
		} else {
			out = append(out, "Factura electrónica FEL")
		}
	}
	if c.Users == Unlimited {
		out = append(out, "Usuarios ilimitados")
	} else {
		out = append(out, count(c.Users, "usuario", "usuarios"))
	}
	if c.ModuleLimit == Unlimited {
		out = append(out, "Todo el ERP: inventario, punto de venta, compras, finanzas, planilla, agenda y CRM")
	}
	if c.Social {
		if c.SocialPosts == Unlimited {
			out = append(out, "Facebook e Instagram: publicaciones ilimitadas")
		} else if c.SocialPosts > 0 {
			out = append(out, fmt.Sprintf("Facebook e Instagram: %s publicaciones al mes", thousands(c.SocialPosts)))
		} else {
			out = append(out, "Facebook e Instagram")
		}
	}
	if c.LiveSale {
		out = append(out, "Venta en vivo y pedidos por WhatsApp")
	}
	if c.OwnNumber {
		out = append(out, "Tu propio WhatsApp: tus compradores ven tu nombre y tu número")
	}
	switch c.WhatsApp {
	case "avisos":
		out = append(out, "WhatsApp: avisos y reportes")
	case "control":
		line := fmt.Sprintf("AndRho por WhatsApp: %s avisos y comandos al mes", thousands(c.WhatsAppCommands))
		if c.ControlOwnNumber {
			line += ", también en tu propio número"
		}
		out = append(out, line)
	}
	switch c.SEOLevel() {
	case "basico":
		out = append(out, "Sitio web y SEO básico (construcción y mantenimiento)")
	case "tienda":
		out = append(out, "Sitio web con tienda en línea (construcción y mantenimiento)")
	case "completo":
		out = append(out, "Sitio pro: tienda, páginas por sucursal y blog (construcción y mantenimiento)")
	}
	if c.CreatorTasks > 0 {
		out = append(out, count(c.CreatorTasks, "tarea de Creators al mes", "tareas de Creators al mes"))
	}
	if c.Suggestions == Unlimited {
		out = append(out, "Sugerencias ilimitadas")
	} else {
		out = append(out, fmt.Sprintf("%d sugerencias de AndRho al mes", c.Suggestions))
	}
	if c.MigrationRows > 0 {
		out = append(out, fmt.Sprintf("Migración de tus datos: hasta %s filas", thousands(c.MigrationRows)))
	}
	support := map[string]string{"autoservicio": "Soporte: autoservicio", "chat": "Soporte por chat"}[c.Support]
	if c.PrioritySupport {
		support += " con prioridad"
	}
	switch {
	case c.LiveSupportMinutes > 0:
		support += fmt.Sprintf(" y %d min de llamada al mes", c.LiveSupportMinutes)
	case c.LiveSupportHours > 0:
		support += fmt.Sprintf(" + %d h en vivo", c.LiveSupportHours)
	}
	return append(out, support)
}

// thousands formats 1500 as "1,500" (the catalog's style).
func thousands(n int) string {
	s := fmt.Sprint(n)
	if len(s) <= 3 || n < 0 {
		return s
	}
	return thousands(n/1000) + "," + s[len(s)-3:]
}

// FormatQ formats quetzales as the catalog does ("Q1,200").
func FormatQ(n int) string { return "Q" + thousands(n) }
