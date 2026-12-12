package insights

// "Facebook e Instagram": the ERP is the source of truth (products, stock,
// prices) and Meta is the channel. The rules here find what to do; Claude
// only words it (translate keeps each proposal's Action), and nothing is
// published until the owner accepts the suggestion, which shows the exact
// text that will go out (withCaption).
//
//	slowStockPosts    lots of stock, little rotation   → post it on the Page and Instagram
//	newForCatalog     new products in the ERP          → add them to the Meta catalog
//	bestPostingSlot   the Page's best day, hour, format → repeat that format then
//	marketplaceDrafts few units, good price, no sales   → assisted Marketplace listing

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/IngeniosoHacker/andrho-api/internal/odoo"
)

// SocialPost is one of the Page's recent posts (meta.PostStat, copied so
// this package doesn't depend on the Meta client).
type SocialPost struct {
	Created    time.Time
	Format     string // foto | carrusel | video | texto | enlace
	Engagement int    // reactions + comments + shares
}

// The thresholds of the rules.
const (
	slowMinStock       = 5    // "mucho stock": at least this many units
	slowMaxTurnover    = 0.10 // sold in 30 days / stock below this
	newProductDays     = 14
	recentlyPostedDays = 14
	slotMinPosts       = 8   // posts needed to read the Page's best slot
	slotMinBucket      = 2   // posts in the winning slot
	slotLift           = 1.3 // the slot does this much better than average
	marketMinPrice     = 100 // Q: worth listing one by one
	marketMaxStock     = 4   // few units (or unique items)
	maxProductsPerPost = 10  // an Instagram carousel's limit
	guatemalaOffset    = -6 * time.Hour
)

var guatemala = time.FixedZone("America/Guatemala", int(guatemalaOffset/time.Second))

// socialProduct is a product the rules may suggest.
type socialProduct struct {
	id          int
	name        string
	qty, price  float64
	cost        float64
	description string
	created     time.Time
	synced      bool // already in the Meta catalog (andrho_social)
	sold30      float64
}

func socialProducts(ctx context.Context, cl *odoo.Client) []socialProduct {
	fields := []string{"id", "name", "qty_available", "list_price", "standard_price", "description_sale", "create_date"}
	hasSynced := cl.HasField(ctx, "product.product", "andrho_catalog_synced_at")
	if hasSynced {
		fields = append(fields, "andrho_catalog_synced_at")
	}
	var rows []map[string]any
	if err := cl.SearchRead(ctx, "product.product", []any{[]any{"sale_ok", "=", true}, []any{"type", "=", "consu"}},
		fields, "", 2000, &rows); err != nil {
		return nil
	}
	sold := soldByProduct(ctx, cl, time.Now().AddDate(0, 0, -30))
	out := make([]socialProduct, 0, len(rows))
	for _, r := range rows {
		p := socialProduct{id: int(odoo.Num(r["id"])), name: odoo.Str(r["name"]), qty: odoo.Num(r["qty_available"]),
			price: odoo.Num(r["list_price"]), cost: odoo.Num(r["standard_price"]), description: odoo.Str(r["description_sale"])}
		if t, err := time.Parse("2006-01-02 15:04:05", odoo.Str(r["create_date"])); err == nil {
			p.created = t
		}
		p.synced = hasSynced && odoo.Str(r["andrho_catalog_synced_at"]) != ""
		p.sold30 = sold[p.id]
		out = append(out, p)
	}
	return out
}

// soldByProduct is what each product (by id) sold since `since`, from the
// stock leaving for customers: POS, sale orders and live sales alike (the
// names on order lines carry references and variants, and POS lines alone
// miss sales made any other way). Cancelled and draft moves don't count;
// a confirmed sale not yet shipped does.
func soldByProduct(ctx context.Context, cl *odoo.Client, since time.Time) map[int]float64 {
	out := map[int]float64{}
	var rows []map[string]any
	if err := cl.SearchRead(ctx, "stock.move", []any{
		[]any{"date", ">=", since.UTC().Format("2006-01-02 15:04:05")},
		[]any{"state", "not in", []string{"draft", "cancel"}},
		[]any{"location_dest_id.usage", "=", "customer"},
	}, []string{"product_id", "product_uom_qty"}, "", 20000, &rows); err != nil {
		return out
	}
	for _, r := range rows {
		if pid, ok := r["product_id"].([]any); ok && len(pid) > 0 {
			out[int(odoo.Num(pid[0]))] += odoo.Num(r["product_uom_qty"])
		}
	}
	return out
}

// recentlyPublished are the products AndRho already posted or listed in
// the last two weeks (andrho.social.post), so it doesn't suggest them again.
func recentlyPublished(ctx context.Context, cl *odoo.Client) map[int]bool {
	out := map[int]bool{}
	if !cl.HasModel(ctx, "andrho.social.post") {
		return out
	}
	since := time.Now().AddDate(0, 0, -recentlyPostedDays).UTC().Format("2006-01-02 15:04:05")
	var rows []map[string]any
	_ = cl.SearchRead(ctx, "andrho.social.post", []any{[]any{"create_date", ">=", since}, []any{"state", "!=", "failed"},
		[]any{"channel", "in", []string{"facebook", "instagram", "marketplace"}}}, []string{"product_ids"}, "", 500, &rows)
	for _, r := range rows {
		if ids, ok := r["product_ids"].([]any); ok {
			for _, id := range ids {
				out[int(odoo.Num(id))] = true
			}
		}
	}
	return out
}

func facebook(ctx context.Context, src Sources, a *analysis) {
	slot, hasSlot := bestPostingSlot(src.Posts)
	if hasSlot {
		a.hasData = true
		proposeSlot(a, slot, src.Posts)
	}
	if src.Odoo == nil {
		return
	}
	products := socialProducts(ctx, src.Odoo)
	if len(products) == 0 {
		return
	}
	a.hasData = true
	posted := recentlyPublished(ctx, src.Odoo)
	var at *time.Time
	if hasSlot {
		t := nextSlot(time.Now(), slot.weekday, slot.hour)
		at = &t
	}
	slowStockPosts(a, products, posted, src.HasPage, src.HasIG, at)
	newForCatalog(a, products)
	marketplaceDrafts(a, products, posted)
}

func ids(ps []socialProduct) []int {
	out := make([]int, len(ps))
	for i, p := range ps {
		out[i] = p.id
	}
	return out
}

func productNames(ps []socialProduct, n int) string {
	s := []string{}
	for i, p := range ps {
		if i == n {
			s = append(s, fmt.Sprintf("y %d más", len(ps)-n))
			break
		}
		s = append(s, p.name)
	}
	return strings.Join(s, ", ")
}

// CaptionFor is the post's text, built from the ERP (name, price, sale
// description): what the owner sees and approves before it goes out.
func CaptionFor(names []string, prices []float64, descriptions []string) string {
	var b strings.Builder
	if len(names) == 1 {
		fmt.Fprintf(&b, "✨ %s\n💰 Q%.2f", names[0], prices[0])
		if d := strings.TrimSpace(descriptions[0]); d != "" {
			b.WriteString("\n\n" + d)
		}
	} else {
		b.WriteString("✨ Disponibles ahora:\n")
		for i, n := range names {
			fmt.Fprintf(&b, "\n• %s: Q%.2f", n, prices[i])
		}
	}
	b.WriteString("\n\nEscríbenos por mensaje para apartarlo.")
	return b.String()
}

func captionOf(ps []socialProduct) string {
	names, prices, descs := []string{}, []float64{}, []string{}
	for _, p := range ps {
		names, prices, descs = append(names, p.name), append(prices, p.price), append(descs, p.description)
	}
	return CaptionFor(names, prices, descs)
}

// slowStockPosts: products with a lot of stock that barely sell.
func slowStockPosts(a *analysis, products []socialProduct, posted map[int]bool, hasPage, hasIG bool, at *time.Time) {
	var slow []socialProduct
	for _, p := range products {
		if posted[p.id] || p.qty < slowMinStock || p.price <= 0 {
			continue
		}
		if p.sold30/p.qty < slowMaxTurnover {
			slow = append(slow, p)
		}
	}
	if len(slow) == 0 {
		return
	}
	sort.Slice(slow, func(i, j int) bool { return slow[i].qty*slow[i].cost > slow[j].qty*slow[j].cost })
	if len(slow) > maxProductsPerPost {
		slow = slow[:maxProductsPerPost]
	}
	tied, bars := 0.0, []ExplainBar{}
	for i, p := range slow {
		tied += p.qty * p.cost
		if i < 5 {
			bars = append(bars, ExplainBar{Label: p.name, Value: p.qty, Highlight: true})
		}
	}
	a.add("notificacion", "alerta", "Tienes %s con mucho inventario que casi no se vende: %s.", count(len(slow), "producto", "productos"), productNames(slow, 3))
	channels := []string{}
	if hasPage {
		channels = append(channels, "facebook")
	}
	if hasIG {
		channels = append(channels, "instagram")
	}
	where := "tu página e Instagram"
	switch {
	case hasPage && !hasIG:
		where = "tu página de Facebook"
	case !hasPage:
		where = "tu página de Facebook (conéctala primero)"
	}
	label := "Aceptar y publicar"
	when := ""
	if at != nil {
		label = "Aceptar y programar"
		when = fmt.Sprintf(" AndRho lo programa para el %s a las %s, cuando más te responden.", spanishWeekday(at.In(guatemala).Weekday()), hourLabel(at.In(guatemala).Hour()))
	}
	lvl, txt := pattern("tu inventario y tus ventas de los últimos 30 días")
	a.proposeX("Publícalo en "+where,
		"Estos productos tienen mucho inventario y casi no se venden: "+productNames(slow, 3)+". Una publicación con foto y precio los pone frente a tus clientes."+when,
		fmt.Sprintf("%s con %d unidades o más y menos del %.0f%% vendido en 30 días; Q%.0f a costo.", count(len(slow), "producto", "productos"), slowMinStock, slowMaxTurnover*100, tied),
		withConfidence(&Explain{Kind: "comparacion", Unit: "unidades en bodega",
			Headline: "Estos productos tienen mucho inventario y casi nadie los compró este mes.",
			Bars:     bars,
			Takeaway: "Si tus clientes no los ven, no los compran. Publicarlos es la forma más barata de moverlos."}, lvl, txt),
		&Action{Type: "meta_post", ProductIDs: ids(slow), Channels: channels, Caption: captionOf(slow), ScheduleAt: at, Label: label})
}

// newForCatalog: products created lately that aren't in the catalog yet.
func newForCatalog(a *analysis, products []socialProduct) {
	cutoff := time.Now().AddDate(0, 0, -newProductDays)
	var fresh []socialProduct
	for _, p := range products {
		if !p.synced && p.created.After(cutoff) && p.price > 0 {
			fresh = append(fresh, p)
		}
	}
	if len(fresh) == 0 {
		return
	}
	a.add("comentario", "info", "Agregaste %s a tu ERP en las últimas dos semanas.", count(len(fresh), "producto nuevo", "productos nuevos"))
	lvl, txt := reading("en tu ERP")
	a.proposeX("Agrega tus productos nuevos al catálogo",
		"Agregaste "+productNames(fresh, 3)+". En tu catálogo de Facebook e Instagram sirven para tus anuncios y para tu catálogo de WhatsApp.",
		fmt.Sprintf("%s creados en %d días que no están en el catálogo de Meta.", count(len(fresh), "producto", "productos"), newProductDays),
		withConfidence(&Explain{Kind: "proporcion", Unit: "productos",
			Headline: "Tienes productos nuevos que todavía no están en tu catálogo de Meta.",
			Bars:     []ExplainBar{{Label: "Nuevos, fuera del catálogo", Value: float64(len(fresh)), Highlight: true}, {Label: "El resto de tus productos", Value: float64(len(products) - len(fresh))}},
			Takeaway: "AndRho los copia de tu ERP con nombre, precio, foto y existencia; tú no escribes nada."}, lvl, txt),
		&Action{Type: "meta_catalog_sync", ProductIDs: ids(fresh), Label: "Aceptar y agregar al catálogo"})
}

// marketplaceDrafts: few units, a good price, no sales in a month. Meta
// has no Marketplace API for regular sellers, so AndRho prepares the
// listing in the ERP and a person publishes it (never scraping or a
// scripted browser).
func marketplaceDrafts(a *analysis, products []socialProduct, posted map[int]bool) {
	var picks []socialProduct
	for _, p := range products {
		if posted[p.id] || p.qty < 1 || p.qty > marketMaxStock || p.price < marketMinPrice || p.sold30 > 0 {
			continue
		}
		picks = append(picks, p)
	}
	if len(picks) == 0 {
		return
	}
	sort.Slice(picks, func(i, j int) bool { return picks[i].price > picks[j].price })
	if len(picks) > 5 {
		picks = picks[:5]
	}
	lvl, txt := reading("en tu inventario de este mes")
	a.proposeX("Anúncialos en Marketplace",
		"Tienes pocas unidades de "+productNames(picks, 3)+" y no se vendieron este mes. AndRho prepara cada anuncio con título, precio, descripción y fotos; tú o un Creator lo publican con un clic de copiar.",
		fmt.Sprintf("%s de Q%d o más, con %d unidades o menos y sin ventas en 30 días.", count(len(picks), "producto", "productos"), marketMinPrice, marketMaxStock),
		withConfidence(&Explain{Kind: "comparacion", Unit: "quetzales",
			Headline: "Estos productos valen la pena anunciarlos uno por uno.",
			Bars:     priceBars(picks),
			Takeaway: "En Marketplace te encuentran personas que no siguen tu página. Los anuncios quedan listos en tu ERP para copiarlos."}, lvl, txt),
		&Action{Type: "marketplace_draft", ProductIDs: ids(picks), Label: "Aceptar y preparar los anuncios"})
}

func priceBars(ps []socialProduct) []ExplainBar {
	out := []ExplainBar{}
	for _, p := range ps {
		out = append(out, ExplainBar{Label: p.name, Value: p.price, Highlight: true})
	}
	return out
}

// --- The Page's best slot ----------------------------------------------------

type postingSlot struct {
	weekday time.Weekday
	hour    int
	format  string
	avg     float64
	overall float64
	n       int
}

// bestPostingSlot finds the weekday, hour and format whose posts get the
// most reactions, comments and shares (Guatemala time).
func bestPostingSlot(posts []SocialPost) (postingSlot, bool) {
	if len(posts) < slotMinPosts {
		return postingSlot{}, false
	}
	type key struct {
		d      time.Weekday
		h      int
		format string
	}
	sum, n := map[key]float64{}, map[key]int{}
	total := 0.0
	for _, p := range posts {
		t := p.Created.In(guatemala)
		k := key{t.Weekday(), t.Hour(), p.Format}
		sum[k] += float64(p.Engagement)
		n[k]++
		total += float64(p.Engagement)
	}
	overall := total / float64(len(posts))
	best, found := postingSlot{}, false
	for k, s := range sum {
		if n[k] < slotMinBucket {
			continue
		}
		avg := s / float64(n[k])
		if avg > best.avg || (avg == best.avg && n[k] > best.n) {
			best, found = postingSlot{k.d, k.h, k.format, avg, overall, n[k]}, true
		}
	}
	if !found || overall <= 0 || best.avg < overall*slotLift {
		return postingSlot{}, false
	}
	return best, true
}

func proposeSlot(a *analysis, s postingSlot, posts []SocialPost) {
	when := fmt.Sprintf("el %s a las %s", spanishWeekday(s.weekday), hourLabel(s.hour))
	a.add("notificacion", "buena", "Tus publicaciones de %s %s tienen %.0f%% más reacciones que el promedio.", formatLabel(s.format), when, (s.avg/s.overall-1)*100)
	lvl, txt := pattern(fmt.Sprintf("tus últimas %d publicaciones", len(posts)))
	a.proposeX(fmt.Sprintf("Repite el formato %s %s", formatLabel(s.format), when),
		fmt.Sprintf("Cuando publicas %s %s, tu página recibe más reacciones, comentarios y veces compartido. Repite ese formato esta semana.", formatLabel(s.format), when),
		fmt.Sprintf("%d publicaciones en ese horario y formato: %.1f interacciones en promedio contra %.1f de todas (%d publicaciones).", s.n, s.avg, s.overall, len(posts)),
		withConfidence(&Explain{Kind: "comparacion", Unit: "interacciones por publicación",
			Headline: "Hay un día, una hora y un formato en los que tu página responde mejor.",
			Bars: []ExplainBar{{Label: fmt.Sprintf("%s, %s", formatLabel(s.format), when), Value: math.Round(s.avg*10) / 10, Highlight: true},
				{Label: "Tus publicaciones en promedio", Value: math.Round(s.overall*10) / 10}},
			Takeaway: "Publicar cuando tu público está atento multiplica lo que logra la misma publicación."}, lvl, txt),
		&Action{Type: "creator", Skill: "social", Label: "Aceptar y asignar a un Creator"})
}

func formatLabel(f string) string {
	switch f {
	case "foto":
		return "con foto"
	case "carrusel":
		return "con varias fotos"
	case "video":
		return "con video"
	case "enlace":
		return "con enlace"
	}
	return "de solo texto"
}

// hourLabel is "7 pm", "10 am", "12 pm".
func hourLabel(h int) string {
	switch {
	case h == 0:
		return "12 am"
	case h < 12:
		return fmt.Sprintf("%d am", h)
	case h == 12:
		return "12 pm"
	}
	return fmt.Sprintf("%d pm", h-12)
}

// nextSlot is the next weekday at hour (Guatemala time) at least an hour
// from now, inside Meta's scheduling window.
func nextSlot(now time.Time, d time.Weekday, hour int) time.Time {
	local := now.In(guatemala)
	t := time.Date(local.Year(), local.Month(), local.Day(), hour, 0, 0, 0, guatemala)
	for t.Weekday() != d || t.Before(now.Add(time.Hour)) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// withCaption makes the exact text that will be published part of what the
// owner reads before accepting (Claude rewrites Body; the caption stays).
func withCaption(ps []Proposal) {
	for i := range ps {
		if ps[i].Action != nil && ps[i].Action.Caption != "" && !strings.Contains(ps[i].Body, ps[i].Action.Caption) {
			ps[i].Body += "\n\nTexto que se publicará:\n" + ps[i].Action.Caption
		}
	}
}
