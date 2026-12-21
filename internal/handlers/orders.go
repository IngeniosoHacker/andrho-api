package handlers

// Orders by WhatsApp: the store makes a sale (products of its ERP with
// their options), its link goes in a Facebook, Instagram or TikTok post,
// and the buyer completes the order in the store's own WhatsApp chat by
// tapping options (internal/waorder). Confirmed, it becomes a sales order
// in the ERP, and the store tells the buyer how it goes from the panel.
//
// Nothing here writes to someone who hasn't written first: the link only
// types the first message, and outside the 24 h window only the approved
// template goes out. AndRho doesn't charge: the sale says how to pay.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/meta"
	"github.com/IngeniosoHacker/andrho-api/internal/odoo"
	"github.com/IngeniosoHacker/andrho-api/internal/waorder"
	"github.com/IngeniosoHacker/andrho-api/internal/whatsapp"
)

const (
	salesModule  = "sale_management"
	shippingCode = "ANDRHO-ENVIO" // the ERP's product for the delivery fee
)

// --- the chat --------------------------------------------------------------------

// waOrder takes what is surely for an order: a sale's code or a tap on
// one of its options. It goes before the live sales.
func (h *Handler) waOrder(ctx context.Context, l waLine, m whatsapp.Message) bool {
	if strings.HasPrefix(m.ButtonID, waorder.Prefix) {
		if !h.stepOrder(ctx, l, m) {
			l.say(ctx, h, m.From, "Ese pedido ya se cerró. Para hacer otro, vuelve a abrir el enlace de la venta.")
		}
		return true
	}
	if m.ButtonID != "" {
		return false
	}
	code, source := waorder.Code(m.Text)
	if code == "" {
		return false
	}
	sale, err := db.WASaleByCode(ctx, h.Accounts, code)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		log.Printf("orders: sale %s: %v", code, err)
		return true
	}
	if err != nil || !l.serves(sale.AccountID) {
		// Maybe just words, and never another store's sale.
		return false
	}
	if !sale.Active || !h.ordersOn(ctx, sale.AccountID) {
		l.say(ctx, h, m.From, "Esta venta ya cerró. Escríbenos por aquí y te contamos qué tenemos.")
		return true
	}
	var menu waorder.Sale
	if err := json.Unmarshal(sale.Menu, &menu); err != nil {
		log.Printf("orders: menu %s: %v", sale.ID, err)
		return true
	}
	st, out := waorder.Start(menu, m.ID)
	state, _ := json.Marshal(st)
	repeated, err := db.OpenWAOrder(ctx, h.Accounts, db.WAOrder{ID: uuid.NewString(), AccountID: sale.AccountID, SaleID: sale.ID, Code: "P-" + newCode(6),
		Biz: l.biz, Phone: m.From, BuyerName: truncate(m.Name, 80), Source: source, Menu: sale.Menu, State: state}, m.ID)
	if err != nil {
		log.Printf("orders: open for %s: %v", maskPhone(m.From), err)
		l.say(ctx, h, m.From, "No pudimos abrir tu pedido. Vuelve a tocar el enlace en un momento.")
		return true
	}
	if !repeated {
		h.sendOrder(ctx, l, m.From, out)
	}
	return true
}

// waOrderText takes text while an order is open; the live sales go first.
func (h *Handler) waOrderText(ctx context.Context, l waLine, m whatsapp.Message) bool {
	return m.ButtonID == "" && m.Text != "" && m.ImageID == "" && h.stepOrder(ctx, l, m)
}

// stepOrder moves the buyer's open order; false when there's none or the
// message isn't for it.
func (h *Handler) stepOrder(ctx context.Context, l waLine, m whatsapp.Message) bool {
	var out []waorder.Reply
	var ev waorder.Event
	handled := false
	o, err := db.StepWAOrder(ctx, h.Accounts, l.biz, m.From, func(o *db.WAOrder) error {
		var menu waorder.Sale
		var st waorder.State
		if err := errors.Join(json.Unmarshal(o.Menu, &menu), json.Unmarshal(o.State, &st)); err != nil {
			return err
		}
		out, ev, handled = waorder.Step(menu, &st, waorder.Input{MessageID: m.ID, ButtonID: m.ButtonID, Text: m.Text})
		o.State, _ = json.Marshal(st)
		o.Total = st.Total(menu)
		switch ev {
		case waorder.Confirm:
			o.Status = "confirmado"
		case waorder.Cancel:
			o.Status = "cancelado"
		}
		return nil
	})
	if errors.Is(err, db.ErrNotFound) {
		return false
	}
	if err != nil {
		log.Printf("orders: step for %s: %v", maskPhone(m.From), err)
		l.say(ctx, h, m.From, "Algo falló de nuestro lado. Repite tu última respuesta, por favor.")
		return true
	}
	h.sendOrder(ctx, l, m.From, out)
	if ev == waorder.Confirm {
		h.orderConfirmed(ctx, l, o)
	}
	return handled
}

// sendOrder sends the replies. Text too long for a message with options
// (1024) goes first, on its own.
func (h *Handler) sendOrder(ctx context.Context, l waLine, to string, out []waorder.Reply) {
	for _, r := range out {
		if len(r.Options) == 0 {
			l.say(ctx, h, to, r.Text)
			continue
		}
		if len([]rune(r.Text)) > 1000 {
			for _, part := range splitText(r.Text, 4000) {
				l.say(ctx, h, to, part)
			}
			r.Text = "Elige una opción:"
		}
		if r.List != "" {
			rows := make([]whatsapp.Row, len(r.Options))
			for i, o := range r.Options {
				rows[i] = whatsapp.Row{ID: o.ID, Title: o.Title, Description: o.Description}
			}
			if _, err := l.wa.SendList(ctx, to, r.Text, r.List, rows); err != nil {
				h.sendFailed(l, to, err)
			}
			continue
		}
		bs := make([]whatsapp.Button, len(r.Options))
		for i, o := range r.Options {
			bs[i] = whatsapp.Button{ID: o.ID, Title: o.Title}
		}
		l.ask(ctx, h, to, r.Text, bs)
	}
}

func splitText(s string, n int) []string {
	out, r := []string{}, []rune(s)
	for len(r) > n {
		out, r = append(out, string(r[:n])), r[n:]
	}
	return append(out, string(r))
}

// orderConfirmed answers the buyer, tells the store and creates the order
// in the ERP. If the ERP doesn't answer the order is already safe here and
// WAOrderLoop tries again.
func (h *Handler) orderConfirmed(ctx context.Context, l waLine, o db.WAOrder) {
	var menu waorder.Sale
	_ = json.Unmarshal(o.Menu, &menu)
	text := fmt.Sprintf("¡Listo! Recibimos tu pedido *%s* por *%s*.", o.Code, waorder.Money(o.Total))
	if menu.PaymentInfo != "" {
		text += "\n\nPago: " + menu.PaymentInfo
	}
	l.say(ctx, h, o.Phone, text+"\n\nPor aquí te avisamos cómo va.")
	_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), o.AccountID, nil, "wa_order_confirmed", "Pedido "+o.Code+" por WhatsApp: "+waorder.Money(o.Total))
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		h.Notify.NewOrder(bg, o.AccountID, o.Code, menu.Title+", "+waorder.Money(o.Total))
		h.orderToERP(bg, o.ID)
	}()
}

// --- the ERP ------------------------------------------------------------------------

// WAOrderLoop creates in the ERP the orders it missed and closes the idle ones.
func (h *Handler) WAOrderLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if ids, err := db.WAOrdersForERP(ctx, h.Accounts); err == nil {
			for _, id := range ids {
				one, cancel := context.WithTimeout(ctx, 10*time.Minute)
				h.orderToERP(one, id)
				cancel()
			}
		} else {
			log.Printf("orders: pending: %v", err)
		}
		if err := db.CleanWAOrders(ctx, h.Accounts); err != nil {
			log.Printf("orders: clean: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// orderToERP creates the sales order, once.
func (h *Handler) orderToERP(ctx context.Context, id string) {
	o, mine, err := db.ClaimWAOrderForERP(ctx, h.Accounts, id)
	if err != nil || !mine {
		if err != nil {
			log.Printf("orders: claim %s: %v", id, err)
		}
		return
	}
	erpID, name, total, err := h.createERPOrder(ctx, o)
	problem := ""
	if err != nil {
		log.Printf("orders: %s in the ERP: %v", o.Code, err)
		problem = "Todavía no está en tu ERP; AndRho lo sigue intentando."
		if errors.Is(err, db.ErrNotFound) {
			problem = "Tu ERP todavía no está listo; el pedido entra en cuanto lo esté."
		}
	}
	if err := db.SetWAOrderERP(context.WithoutCancel(ctx), h.Accounts, o.ID, erpID, name, total, problem); err != nil {
		log.Printf("orders: save %s: %v", o.Code, err)
	}
}

func (h *Handler) createERPOrder(ctx context.Context, o db.WAOrder) (int, string, float64, error) {
	var menu waorder.Sale
	var st waorder.State
	if err := errors.Join(json.Unmarshal(o.Menu, &menu), json.Unmarshal(o.State, &st)); err != nil {
		return 0, "", 0, err
	}
	cl, err := h.odooFor(ctx, o.AccountID)
	if err != nil {
		return 0, "", 0, err
	}
	if !cl.HasModel(ctx, "sale.order") {
		if _, err := cl.InstallModules(ctx, []string{salesModule}); err != nil {
			return 0, "", 0, fmt.Errorf("install %s: %w", salesModule, err)
		}
		odooClients.Delete(o.AccountID)
		if cl, err = h.odooFor(ctx, o.AccountID); err != nil {
			return 0, "", 0, err
		}
	}
	type erpOrder struct {
		ID    int     `json:"id"`
		Name  string  `json:"name"`
		State string  `json:"state"`
		Total float64 `json:"amount_total"`
	}
	read := func() (erpOrder, error) {
		var rows []erpOrder
		err := cl.SearchRead(ctx, "sale.order", []any{[]any{"client_order_ref", "=", o.Code}}, []string{"name", "state", "amount_total"}, "id", 1, &rows)
		if err != nil || len(rows) == 0 {
			return erpOrder{}, err
		}
		return rows[0], nil
	}
	// A try that got cut may have created it: its code tells.
	so, err := read()
	if err != nil {
		return 0, "", 0, err
	}
	if so.ID == 0 {
		partner, err := erpOrderPartner(ctx, cl, o, st)
		if err != nil {
			return 0, "", 0, fmt.Errorf("partner: %w", err)
		}
		lines := []any{}
		add := func(product int, name string, qty int, price float64) {
			lines = append(lines, []any{0, 0, map[string]any{"product_id": product, "name": name, "product_uom_qty": qty, "price_unit": price}})
		}
		for _, l := range st.Cart {
			add(l.ProductID, strings.Join(append([]string{l.Name}, l.Options...), "\n"), l.Qty, l.Unit)
		}
		if fee := st.Fee(menu); fee > 0 {
			product, err := erpShippingProduct(ctx, cl)
			if err != nil {
				return 0, "", 0, fmt.Errorf("shipping product: %w", err)
			}
			add(product, "Envío", 1, fee)
		}
		note := "Pedido por WhatsApp desde " + o.Source + ". "
		if st.Fulfil == "delivery" {
			note += "Envío a: " + st.Address + "."
		} else {
			note += "Pasa a recogerlo."
		}
		if st.Note != "" {
			note += " Indicaciones: " + st.Note
		}
		if err := cl.Exec(ctx, "sale.order", "create", []any{map[string]any{"partner_id": partner, "client_order_ref": o.Code,
			"origin": "WhatsApp: " + menu.Title, "note": note, "order_line": lines}}, nil, nil); err != nil {
			return 0, "", 0, fmt.Errorf("create: %w", err)
		}
		if so, err = read(); err != nil || so.ID == 0 {
			return 0, "", 0, fmt.Errorf("read back: %w", errors.Join(err, errors.New("not there")))
		}
	}
	if so.State == "draft" || so.State == "sent" {
		if math.Abs(so.Total-o.Total) >= 0.01 {
			if err := erpTaxIncluded(ctx, cl, so.ID); err != nil {
				return 0, "", 0, fmt.Errorf("taxes: %w", err)
			}
			if so, err = read(); err != nil {
				return 0, "", 0, err
			}
		}
		if err := cl.Exec(ctx, "sale.order", "action_confirm", []any{[]int{so.ID}}, nil, nil); err != nil {
			return 0, "", 0, fmt.Errorf("confirm: %w", err)
		}
	}
	return so.ID, so.Name, so.Total, nil
}

// erpTaxIncluded makes the order cost what the buyer agreed to: their
// prices are final, and an ERP whose taxes go on top would add them. Each
// line's price is lowered so that with its taxes it gives the agreed one.
func erpTaxIncluded(ctx context.Context, cl *odoo.Client, orderID int) error {
	var lines []struct {
		ID    int     `json:"id"`
		Qty   float64 `json:"product_uom_qty"`
		Unit  float64 `json:"price_unit"`
		Total float64 `json:"price_total"`
	}
	if err := cl.SearchRead(ctx, "sale.order.line", []any{[]any{"order_id", "=", orderID}}, []string{"product_uom_qty", "price_unit", "price_total"}, "id", 0, &lines); err != nil {
		return err
	}
	for _, l := range lines {
		agreed := l.Qty * l.Unit
		if l.Total <= 0 || math.Abs(l.Total-agreed) < 0.01 {
			continue
		}
		if err := cl.Exec(ctx, "sale.order.line", "write", []any{[]int{l.ID}, map[string]any{"price_unit": l.Unit * agreed / l.Total}}, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// erpOrderPartner finds the buyer in the ERP by the WhatsApp they wrote
// from, or creates them.
func erpOrderPartner(ctx context.Context, cl *odoo.Client, o db.WAOrder, st waorder.State) (int, error) {
	field := "phone"
	if cl.HasField(ctx, "res.partner", "andrho_whatsapp") {
		field = "andrho_whatsapp"
	}
	plus := "+" + o.Phone
	var rows []struct {
		ID     int `json:"id"`
		Street any `json:"street"`
	}
	if err := cl.SearchRead(ctx, "res.partner", []any{[]any{field, "in", []string{o.Phone, plus}}}, []string{"street"}, "id", 1, &rows); err != nil {
		return 0, err
	}
	if len(rows) > 0 {
		if st.Address != "" && odoo.Str(rows[0].Street) == "" {
			_ = cl.Exec(ctx, "res.partner", "write", []any{[]int{rows[0].ID}, map[string]any{"street": st.Address}}, nil, nil)
		}
		return rows[0].ID, nil
	}
	name := strings.TrimSpace(o.BuyerName)
	if name == "" {
		name = "WhatsApp " + plus
	}
	vals := map[string]any{"name": name, "phone": plus}
	if field != "phone" {
		vals[field] = o.Phone
	}
	if st.Address != "" {
		vals["street"] = st.Address
	}
	var id int
	err := cl.Exec(ctx, "res.partner", "create", []any{vals}, nil, &id)
	return id, err
}

func erpShippingProduct(ctx context.Context, cl *odoo.Client) (int, error) {
	var rows []struct {
		ID int `json:"id"`
	}
	if err := cl.SearchRead(ctx, "product.product", []any{[]any{"default_code", "=", shippingCode}}, []string{"id"}, "id", 1, &rows); err != nil {
		return 0, err
	}
	if len(rows) > 0 {
		return rows[0].ID, nil
	}
	var id int
	// No taxes: the buyer already agreed to this price.
	err := cl.Exec(ctx, "product.product", "create", []any{map[string]any{"name": "Envío", "default_code": shippingCode, "type": "service",
		"sale_ok": true, "purchase_ok": false, "taxes_id": []any{[]any{6, 0, []int{}}}}}, nil, &id)
	return id, err
}

// --- the panel ------------------------------------------------------------------------

// ordersOn: orders come with the store's own number (Plataforma and up).
func (h *Handler) ordersOn(ctx context.Context, accountID string) bool {
	caps, err := h.accountCaps(ctx, accountID)
	return err == nil && caps.OwnNumber
}

func (h *Handler) ordersGate(c *gin.Context) (accountID, userID string, ok bool) {
	claims, okc := currentClaims(c)
	if !okc {
		respondError(c, http.StatusUnauthorized, "missing authorization")
		return "", "", false
	}
	if !h.ordersOn(c.Request.Context(), claims.AccountID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "plan", "message": "Los pedidos por WhatsApp vienen desde el plan Plataforma."})
		return "", "", false
	}
	return claims.AccountID, claims.Sub, true
}

func (h *Handler) ordersFail(c *gin.Context, where string, err error) {
	if errors.Is(err, db.ErrNotFound) {
		respondError(c, http.StatusNotFound, "not found")
		return
	}
	log.Printf("orders: %s: %v", where, err)
	respondError(c, http.StatusInternalServerError, "no pudimos completar eso ahora; inténtalo en un momento")
}

// orderID is the :id of the route when it's a uuid.
func orderID(c *gin.Context) (string, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondError(c, http.StatusNotFound, "not found")
		return "", false
	}
	return id.String(), true
}

// saleLinks are the sale's links, one per place, so each order says where
// it came from. Empty without a connected number.
func (h *Handler) saleLinks(ctx context.Context, number string, s db.WASale, title string) gin.H {
	out := gin.H{}
	if number == "" {
		return out
	}
	for letter, name := range waorder.Sources {
		out[name] = whatsapp.ChatLink(number, waorder.LinkText(title, s.Code, letter))
	}
	return out
}

func (h *Handler) saleView(ctx context.Context, number string, s db.WASale) gin.H {
	var menu waorder.Sale
	_ = json.Unmarshal(s.Menu, &menu)
	return gin.H{"id": s.ID, "code": s.Code, "active": s.Active, "menu": menu, "links": h.saleLinks(ctx, number, s, menu.Title),
		"opened": s.Opened, "confirmed": s.Confirmed, "sold": s.Sold, "created_at": s.CreatedAt}
}

func (h *Handler) storeNumber(ctx context.Context, accountID string) string {
	if l, ok := h.buyerLine(ctx, accountID); ok {
		return l.number(ctx)
	}
	return ""
}

// ListWASales handles GET /orders/sales.
func (h *Handler) ListWASales(c *gin.Context) {
	accountID, _, ok := h.ordersGate(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	list, err := db.ListWASales(ctx, h.Accounts, accountID)
	if err != nil {
		h.ordersFail(c, "sales", err)
		return
	}
	number := h.storeNumber(ctx, accountID)
	out := make([]gin.H, len(list))
	for i, s := range list {
		out[i] = h.saleView(ctx, number, s)
	}
	c.JSON(http.StatusOK, gin.H{"sales": out, "number": number})
}

// WAOrderProducts handles GET /orders/products?q=: what can go in a sale.
// Unlike the lives, dishes without stock count too.
func (h *Handler) WAOrderProducts(c *gin.Context) {
	accountID, _, ok := h.ordersGate(c)
	if !ok {
		return
	}
	cl, ok := h.liveERP(c, accountID)
	if !ok {
		return
	}
	domain := []any{[]any{"sale_ok", "=", true}, []any{"default_code", "!=", shippingCode}}
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		domain = append(domain, []any{"name", "ilike", q})
	}
	var rows []map[string]any
	if err := cl.SearchRead(c.Request.Context(), "product.product", domain, []string{"display_name", "lst_price", "description_sale"}, "name", 100, &rows); err != nil {
		h.liveFail(c, "order products", err)
		return
	}
	out := make([]gin.H, 0, len(rows))
	for _, r := range rows {
		out = append(out, gin.H{"id": int(odoo.Num(r["id"])), "name": odoo.Str(r["display_name"]), "price": odoo.Num(r["lst_price"]), "description": odoo.Str(r["description_sale"])})
	}
	c.JSON(http.StatusOK, gin.H{"products": out})
}

// readSale reads and checks a sale's menu, its products against the ERP.
func (h *Handler) readSale(c *gin.Context, accountID string) (json.RawMessage, bool) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10)
	var menu waorder.Sale
	if err := c.ShouldBindJSON(&menu); err != nil {
		respondError(c, http.StatusBadRequest, "no entendimos esa venta")
		return nil, false
	}
	if err := menu.Validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid", "message": err.Error()})
		return nil, false
	}
	cl, ok := h.liveERP(c, accountID)
	if !ok {
		return nil, false
	}
	ids, seen := []int{}, map[int]bool{}
	for _, it := range menu.Items {
		if !seen[it.ProductID] {
			seen[it.ProductID] = true
			ids = append(ids, it.ProductID)
		}
	}
	found, err := erpProducts(c.Request.Context(), cl, ids)
	if err != nil {
		h.liveFail(c, "sale products", err)
		return nil, false
	}
	if len(found) != len(ids) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid", "message": "Uno de los productos ya no está en tu inventario. Quítalo y guarda otra vez."})
		return nil, false
	}
	raw, _ := json.Marshal(menu)
	return raw, true
}

// CreateWASale handles POST /orders/sales (editor+).
func (h *Handler) CreateWASale(c *gin.Context) {
	accountID, userID, ok := h.ordersGate(c)
	if !ok {
		return
	}
	menu, ok := h.readSale(c, accountID)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	s := db.WASale{ID: uuid.NewString(), AccountID: accountID, Menu: menu, Active: true, CreatedAt: time.Now()}
	for range 20 {
		if s.Code = newCode(5); !waorder.ValidCode(s.Code) {
			continue
		}
		created, err := db.InsertWASale(ctx, h.Accounts, s)
		if err != nil {
			h.ordersFail(c, "create sale", err)
			return
		}
		if created {
			_ = db.LogEvent(ctx, h.Accounts, uuid.NewString(), accountID, &userID, "wa_sale_created", "Venta por WhatsApp "+s.Code+" creada")
			c.JSON(http.StatusCreated, h.saleView(ctx, h.storeNumber(ctx, accountID), s))
			return
		}
	}
	h.ordersFail(c, "create sale", errors.New("no free code"))
}

// UpdateWASale handles PUT /orders/sales/:id (editor+). The link stays.
func (h *Handler) UpdateWASale(c *gin.Context) {
	accountID, _, ok := h.ordersGate(c)
	if !ok {
		return
	}
	id, ok := orderID(c)
	if !ok {
		return
	}
	menu, ok := h.readSale(c, accountID)
	if !ok {
		return
	}
	if err := db.UpdateWASale(c.Request.Context(), h.Accounts, accountID, id, menu); err != nil {
		h.ordersFail(c, "update sale", err)
		return
	}
	h.answerSale(c, accountID, id)
}

// SetWASaleActive handles PUT /orders/sales/:id/active (editor+): {active}.
func (h *Handler) SetWASaleActive(c *gin.Context) {
	accountID, _, ok := h.ordersGate(c)
	if !ok {
		return
	}
	id, ok := orderID(c)
	if !ok {
		return
	}
	var req struct {
		Active *bool `json:"active"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Active == nil {
		respondError(c, http.StatusBadRequest, "active es obligatorio")
		return
	}
	if err := db.SetWASaleActive(c.Request.Context(), h.Accounts, accountID, id, *req.Active); err != nil {
		h.ordersFail(c, "activate sale", err)
		return
	}
	h.answerSale(c, accountID, id)
}

func (h *Handler) answerSale(c *gin.Context, accountID, id string) {
	ctx := c.Request.Context()
	s, err := db.GetWASale(ctx, h.Accounts, accountID, id)
	if err != nil {
		h.ordersFail(c, "sale", err)
		return
	}
	c.JSON(http.StatusOK, h.saleView(ctx, h.storeNumber(ctx, accountID), s))
}

// PublishWASale handles POST /orders/sales/:id/publish (editor+):
// {caption}. It posts exactly that text on the Page, with the products'
// photos and the link that opens the order in WhatsApp.
func (h *Handler) PublishWASale(c *gin.Context) {
	accountID, userID, ok := h.ordersGate(c)
	if !ok {
		return
	}
	id, ok := orderID(c)
	if !ok {
		return
	}
	var req struct {
		Caption string `json:"caption"`
	}
	_ = c.ShouldBindJSON(&req)
	caption := strings.TrimSpace(req.Caption)
	if caption == "" || len([]rune(caption)) > 5000 {
		respondError(c, http.StatusBadRequest, "escribe el texto de la publicación")
		return
	}
	ctx := c.Request.Context()
	s, err := db.GetWASale(ctx, h.Accounts, accountID, id)
	if err != nil {
		h.ordersFail(c, "sale", err)
		return
	}
	conflict := func(msg string) { c.JSON(http.StatusConflict, gin.H{"error": "unavailable", "message": msg}) }
	number := h.storeNumber(ctx, accountID)
	if number == "" {
		conflict("Primero conecta tu WhatsApp: el enlace de la publicación abre el chat con tu número.")
		return
	}
	if !s.Active {
		conflict("Esta venta está cerrada. Ábrela antes de publicarla.")
		return
	}
	page, err := h.selectedPage(ctx, accountID)
	if errors.Is(err, errNoPage) {
		conflict("Primero conecta tu página de Facebook.")
		return
	}
	if err != nil {
		h.ordersFail(c, "page", err)
		return
	}
	left, _, err := h.socialPostsLeft(ctx, accountID, "")
	if err != nil {
		h.ordersFail(c, "quota", err)
		return
	}
	if left <= 0 {
		conflict("Ya usaste las publicaciones de este mes de tu plan. Puedes copiar el enlace y publicarlo tú.")
		return
	}
	var menu waorder.Sale
	_ = json.Unmarshal(s.Menu, &menu)
	link := whatsapp.ChatLink(number, waorder.LinkText(menu.Title, s.Code, "F"))
	if !strings.Contains(caption, link) {
		caption += "\n\nPide aquí por WhatsApp: " + link
	}
	cl, ok := h.liveERP(c, accountID)
	if !ok {
		return
	}
	ids := []int{}
	for _, it := range menu.Items {
		ids = append(ids, it.ProductID)
	}
	imgs, err := productImages(ctx, cl, ids)
	if err != nil {
		h.liveFail(c, "sale photos", err)
		return
	}
	photos := []meta.Photo{}
	for _, pid := range ids {
		if img := imgs[pid]; len(img) > 0 && len(photos) < meta.IGMaxCarousel {
			photos = append(photos, meta.Photo{Data: img, Filename: fmt.Sprintf("producto-%d.png", pid)})
			delete(imgs, pid)
		}
	}
	postID, err := h.Meta.PagePost(ctx, page.PageID, page.token, caption, photos, time.Time{})
	if err != nil {
		h.liveFail(c, "publish sale", err)
		return
	}
	bg := context.WithoutCancel(ctx)
	if err := db.LogWASalePost(bg, h.Accounts, uuid.NewString(), accountID, s.ID, postID); err != nil {
		log.Printf("orders: log post of %s: %v", s.Code, err)
	}
	if cl.HasModel(bg, socialPostModel) {
		socialLog(bg, cl, map[string]any{"channel": "facebook", "kind": "post", "state": "published", "caption": caption, "product_ids": ids,
			"page_ref": page.Name, "external_id": postID, "url": "https://www.facebook.com/" + postID, "published_at": odooTime(time.Now())})
	}
	_ = db.LogEvent(bg, h.Accounts, uuid.NewString(), accountID, &userID, "wa_sale_published", "Venta "+s.Code+" publicada en "+page.Name)
	c.JSON(http.StatusOK, gin.H{"post_id": postID, "url": "https://www.facebook.com/" + postID})
}

// --- the orders in the panel -------------------------------------------------------------

// orderFlow: where an order may go from each status, and what the buyer reads.
var orderFlow = map[string][]string{
	"confirmado": {"preparando", "en_camino", "listo", "entregado", "cancelado"},
	"preparando": {"en_camino", "listo", "entregado", "cancelado"},
	"en_camino":  {"entregado", "cancelado"},
	"listo":      {"entregado", "cancelado"},
}

var orderNews = map[string]string{
	"preparando": "lo estamos preparando",
	"en_camino":  "va en camino",
	"listo":      "está listo para recoger",
	"entregado":  "fue entregado. ¡Gracias por tu compra!",
	"cancelado":  "fue cancelado",
}

func orderView(o db.WAOrder, inWindow bool) gin.H {
	var menu waorder.Sale
	var st waorder.State
	_ = json.Unmarshal(o.Menu, &menu)
	_ = json.Unmarshal(o.State, &st)
	next := orderFlow[o.Status]
	if next == nil {
		next = []string{}
	}
	return gin.H{"id": o.ID, "code": o.Code, "sale": menu.Title, "buyer": o.BuyerName, "phone": "+" + o.Phone, "source": o.Source,
		"status": o.Status, "next": next, "lines": st.Cart, "fulfil": st.Fulfil, "address": st.Address, "note": st.Note, "fee": st.Fee(menu),
		"total": o.Total, "erp_order": o.ERPOrderName, "erp_total": o.ERPTotal, "erp_error": o.ERPError, "confirmed_at": o.ConfirmedAt, "can_write": inWindow}
}

// ListWAOrders handles GET /orders.
func (h *Handler) ListWAOrders(c *gin.Context) {
	accountID, _, ok := h.ordersGate(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	list, err := db.ListWAOrders(ctx, h.Accounts, accountID)
	if err != nil {
		h.ordersFail(c, "list", err)
		return
	}
	out := make([]gin.H, len(list))
	window := map[string]bool{}
	for i, o := range list {
		key := o.Biz + "|" + o.Phone
		if _, known := window[key]; !known {
			last, _ := db.WALastInbound(ctx, h.Accounts, o.Biz, o.Phone)
			window[key] = whatsapp.InWindow(last, time.Now())
		}
		out[i] = orderView(o, window[key])
	}
	c.JSON(http.StatusOK, gin.H{"orders": out})
}

// orderLine is the store's number if it's still the one the buyer wrote to.
func (h *Handler) orderLine(ctx context.Context, o db.WAOrder) (waLine, bool) {
	l, ok := h.buyerLine(ctx, o.AccountID)
	return l, ok && l.biz == o.Biz
}

// tellBuyer says how the order goes: free text inside the 24 h window, the
// approved template after it. false when it couldn't.
func (h *Handler) tellBuyer(ctx context.Context, o db.WAOrder, news string) bool {
	l, ok := h.orderLine(ctx, o)
	if !ok {
		return false
	}
	last, _ := db.WALastInbound(ctx, h.Accounts, o.Biz, o.Phone)
	var err error
	if whatsapp.InWindow(last, time.Now()) {
		_, err = l.wa.SendText(ctx, o.Phone, "Tu pedido *"+o.Code+"* "+news+".")
	} else if l.own() && db.WhatsAppTemplateApproved(ctx, h.Accounts, l.acc.ID, tplOrderNotice, tplLang) {
		name := "Hola"
		if f := strings.Fields(o.BuyerName); len(f) > 0 {
			name = f[0]
		}
		_, err = l.wa.SendTemplate(ctx, o.Phone, tplOrderNotice, tplLang, []string{name, o.Code, news})
	} else {
		return false
	}
	if err != nil {
		h.sendFailed(l, o.Phone, err)
	}
	return err == nil
}

// SetWAOrderStatus handles PUT /orders/:id/status (editor+): {status}. The
// buyer is told; cancelling also cancels it in the ERP.
func (h *Handler) SetWAOrderStatus(c *gin.Context) {
	accountID, userID, ok := h.ordersGate(c)
	if !ok {
		return
	}
	id, ok := orderID(c)
	if !ok {
		return
	}
	var req struct {
		Status string `json:"status"`
	}
	_ = c.ShouldBindJSON(&req)
	ctx := c.Request.Context()
	o, err := db.GetWAOrder(ctx, h.Accounts, accountID, id)
	if err != nil {
		h.ordersFail(c, "order", err)
		return
	}
	allowed := false
	for _, s := range orderFlow[o.Status] {
		allowed = allowed || s == req.Status
	}
	if !allowed {
		c.JSON(http.StatusConflict, gin.H{"error": "status", "message": "Este pedido ya no puede pasar a ese estado. Actualiza la página."})
		return
	}
	moved, err := db.SetWAOrderStatus(ctx, h.Accounts, o.ID, o.Status, req.Status)
	if err != nil {
		h.ordersFail(c, "status", err)
		return
	}
	if !moved {
		c.JSON(http.StatusConflict, gin.H{"error": "status", "message": "Alguien más acaba de cambiar este pedido. Actualiza la página."})
		return
	}
	bg := context.WithoutCancel(ctx)
	erpOK := true
	if req.Status == "cancelado" && o.ERPOrderID > 0 {
		cl, err := h.odooFor(bg, accountID)
		if err == nil {
			err = cl.Exec(bg, "sale.order", "action_cancel", []any{[]int{o.ERPOrderID}}, nil, nil)
		}
		if erpOK = err == nil; err != nil {
			log.Printf("orders: cancel %s in the ERP: %v", o.Code, err)
		}
	}
	told := h.tellBuyer(bg, o, orderNews[req.Status])
	_ = db.LogEvent(bg, h.Accounts, uuid.NewString(), accountID, &userID, "wa_order_status", "Pedido "+o.Code+": "+req.Status)
	c.JSON(http.StatusOK, gin.H{"status": req.Status, "told": told, "erp_ok": erpOK})
}

// SendWAOrderMessage handles POST /orders/:id/message (editor+): {text},
// from the store's number to the order's buyer, inside the 24 h window.
func (h *Handler) SendWAOrderMessage(c *gin.Context) {
	accountID, _, ok := h.ordersGate(c)
	if !ok {
		return
	}
	id, ok := orderID(c)
	if !ok {
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	_ = c.ShouldBindJSON(&req)
	text := strings.TrimSpace(req.Text)
	if text == "" || len([]rune(text)) > 2000 {
		respondError(c, http.StatusBadRequest, "escribe un mensaje de hasta 2000 letras")
		return
	}
	ctx := c.Request.Context()
	o, err := db.GetWAOrder(ctx, h.Accounts, accountID, id)
	if err != nil {
		h.ordersFail(c, "order", err)
		return
	}
	l, ok := h.orderLine(ctx, o)
	if !ok {
		c.JSON(http.StatusConflict, gin.H{"error": "whatsapp", "message": "Tu WhatsApp no está conectado."})
		return
	}
	last, _ := db.WALastInbound(ctx, h.Accounts, o.Biz, o.Phone)
	if !whatsapp.InWindow(last, time.Now()) {
		c.JSON(http.StatusConflict, gin.H{"error": "window", "message": "Pasaron más de 24 horas desde su último mensaje: WhatsApp solo deja avisar cambios de estado del pedido."})
		return
	}
	if _, err := l.wa.SendText(ctx, o.Phone, text); err != nil {
		h.sendFailed(l, o.Phone, err)
		respondError(c, http.StatusBadGateway, "WhatsApp no aceptó el mensaje; inténtalo en un momento")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
