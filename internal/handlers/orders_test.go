package handlers

// Orders by WhatsApp against a real Postgres and a real Odoo 19 (a new
// database with andrho_core; the test installs the sales app on its own):
//
//	WA_IT_PG=postgres://… WO_IT_ODOO=http://127.0.0.1:18070 WO_IT_ODOO_DB=wotest \
//	  go test -run WAOrder ./internal/handlers/

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/middleware"
	"github.com/IngeniosoHacker/andrho-api/internal/odoo"
	"github.com/IngeniosoHacker/andrho-api/internal/waorder"
)

type orderBench struct {
	t       *testing.T
	h       *Handler
	g       *esGraph
	r       *gin.Engine
	account string
	pn      string
	n       int
}

func newOrderBench(t *testing.T) *orderBench {
	pool := waTestPool(t)
	g := &esGraph{sent: map[string][]map[string]any{}}
	h := waTestHandler(t, pool, g)
	b := &orderBench{t: t, h: h, g: g, account: waTestAccount(t, pool, "plataforma"), pn: "PN-" + uuid.NewString()[:8]}
	sealed, _ := h.Secrets.Seal("TOKEN")
	if _, err := pool.Exec(context.Background(), `INSERT INTO whatsapp_accounts (id, account_id, waba_id, phone_number_id, display_phone_number, status, token)
		VALUES ($1, $2, 'W', $3, '+502 5555 0000', 'activo', $4)`, uuid.NewString(), b.account, b.pn, sealed); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	b.r = gin.New()
	og := b.r.Group("/orders", middleware.RequireAuth(h.Cfg.JWTSecret))
	og.GET("", h.ListWAOrders)
	og.GET("/products", h.WAOrderProducts)
	og.GET("/sales", h.ListWASales)
	og.POST("/sales", middleware.RequireRole("editor"), h.CreateWASale)
	og.PUT("/sales/:id", middleware.RequireRole("editor"), h.UpdateWASale)
	og.PUT("/sales/:id/active", middleware.RequireRole("editor"), h.SetWASaleActive)
	og.POST("/sales/:id/publish", middleware.RequireRole("editor"), h.PublishWASale)
	og.PUT("/:id/status", middleware.RequireRole("editor"), h.SetWAOrderStatus)
	og.POST("/:id/message", middleware.RequireRole("editor"), h.SendWAOrderMessage)
	return b
}

func (b *orderBench) insertSale(menu waorder.Sale) db.WASale {
	raw, _ := json.Marshal(menu)
	s := db.WASale{ID: uuid.NewString(), AccountID: b.account, Menu: raw}
	for !waorder.ValidCode(s.Code) {
		s.Code = newCode(5)
	}
	if ok, err := db.InsertWASale(context.Background(), b.h.Accounts, s); !ok || err != nil {
		b.t.Fatal(ok, err)
	}
	return s
}

func (b *orderBench) hook(from, id, kind, value string) {
	b.t.Helper()
	body := map[string]any{"text": map[string]any{"body": value}}
	if kind == "interactive" {
		body = map[string]any{"interactive": map[string]any{"type": "button_reply", "button_reply": map[string]any{"id": value, "title": "x"}}}
	}
	body["from"], body["id"], body["type"] = from, id, kind
	raw, _ := json.Marshal(map[string]any{"object": "whatsapp_business_account", "entry": []any{map[string]any{"id": "W", "changes": []any{map[string]any{"field": "messages",
		"value": map[string]any{"metadata": map[string]any{"phone_number_id": b.pn}, "contacts": []any{map[string]any{"wa_id": from, "profile": map[string]any{"name": "Ana López"}}},
			"messages": []any{body}}}}}}})
	waHook(b.t, b.h, string(raw))
}

func (b *orderBench) say(from, text string) {
	b.t.Helper()
	b.n++
	b.hook(from, fmt.Sprintf("w-%s-%d", b.pn, b.n), "text", text)
}

// last is the last message sent: its text and options (title -> id).
func (b *orderBench) last() (string, map[string]string) {
	b.g.mu.Lock()
	defer b.g.mu.Unlock()
	ms := b.g.sent[b.pn]
	if len(ms) == 0 {
		return "", nil
	}
	m := ms[len(ms)-1]
	if x, ok := m["text"].(map[string]any); ok {
		return x["body"].(string), nil
	}
	in, ok := m["interactive"].(map[string]any)
	if !ok {
		return fmt.Sprint(m["template"]), nil
	}
	opts := map[string]string{}
	act := in["action"].(map[string]any)
	if bs, ok := act["buttons"].([]any); ok {
		for _, x := range bs {
			r := x.(map[string]any)["reply"].(map[string]any)
			opts[r["title"].(string)] = r["id"].(string)
		}
	} else {
		for _, x := range act["sections"].([]any)[0].(map[string]any)["rows"].([]any) {
			r := x.(map[string]any)
			opts[r["title"].(string)] = r["id"].(string)
		}
	}
	return in["body"].(map[string]any)["text"].(string), opts
}

func (b *orderBench) tap(from, title string) string {
	b.t.Helper()
	text, opts := b.last()
	id, ok := opts[title]
	if !ok {
		b.t.Fatalf("no option %q in %q %v", title, text, opts)
	}
	b.n++
	b.hook(from, fmt.Sprintf("w-%s-%d", b.pn, b.n), "interactive", id)
	return id
}

func (b *orderBench) count() int {
	b.g.mu.Lock()
	defer b.g.mu.Unlock()
	return len(b.g.sent[b.pn])
}

func (b *orderBench) api(role, method, path string, body any) (int, map[string]any) {
	b.t.Helper()
	return waDo(b.t, b.r, b.account, role, method, path, body)
}

func testBuyer(prefix string) string { return prefix + fmt.Sprint(time.Now().UnixNano())[9:16] }

func testMenu(product int) waorder.Sale {
	return waorder.Sale{Title: "Menú del viernes", Delivery: true, Pickup: true, DeliveryFee: 15, PaymentInfo: "Efectivo al recibir.",
		Items: []waorder.Item{{ProductID: product, Name: "Hamburguesa", Price: 45, Groups: []waorder.Group{
			{Name: "Término", Required: true, Max: 1, Choices: []waorder.Choice{{Name: "Medio"}, {Name: "Bien cocida"}}},
			{Name: "Extras", Max: 3, Choices: []waorder.Choice{{Name: "Queso", Price: 5}, {Name: "Tocino", Price: 8.5}, {Name: "Huevo", Price: 4}, {Name: "Aguacate", Price: 6}}},
		}}}}
}

// The conversation's rules that don't need the ERP.
func TestWAOrderChat(t *testing.T) {
	b := newOrderBench(t)
	ctx := context.Background()
	s := b.insertSale(testMenu(1))
	buyer := testBuyer("5025")

	// The store's own chats stay quiet, also with words like a code's.
	b.say(buyer, "hola, ¿la venta sigue?")
	b.say(buyer, "venta 9ZZZ9")
	if b.count() != 0 {
		t.Fatal("answered a chat that isn't an order")
	}

	open := waorder.LinkText("Menú del viernes", s.Code, "F")
	b.hook(buyer, "first-"+b.pn, "text", open)
	n := b.count()
	if n != 2 {
		t.Fatalf("greeting and first question: %d", n)
	}
	b.hook(buyer, "first-"+b.pn, "text", open) // Meta repeats webhooks
	if b.count() != n {
		t.Fatal("a repeated webhook opened it again")
	}
	old := b.tap(buyer, "Medio")
	b.hook(buyer, "again-"+b.pn, "interactive", old) // a double tap
	if text, _ := b.last(); !strings.Contains(text, "Extras") {
		t.Fatal(text)
	}
	b.tap(buyer, "Tocino")
	b.tap(buyer, "Listo")
	b.say(buyer, "2")
	if text, _ := b.last(); !strings.Contains(text, "Q107.00") {
		t.Fatal(text)
	}

	// Another store can't open this sale from its number.
	other := newOrderBench(t)
	other.say(buyer, open)
	if other.count() != 0 {
		t.Fatal("another store's number served the sale")
	}

	// Opening the link again starts over; only one stays open.
	b.say(buyer, open)
	var openOrders int
	_ = b.h.Accounts.QueryRow(ctx, `SELECT count(*) FROM wa_orders WHERE phone = $1 AND status = 'abierto'`, buyer).Scan(&openOrders)
	if openOrders != 1 {
		t.Fatal(openOrders)
	}
	b.say(buyer, "cancelar")
	n = b.count()
	b.say(buyer, "gracias")
	if b.count() != n {
		t.Fatal("after cancelling the chat is the store's")
	}

	// A closed sale says so; a base plan can't sell.
	if code, _ := b.api("editor", "PUT", "/orders/sales/"+s.ID+"/active", map[string]any{"active": false}); code != 200 {
		t.Fatal(code)
	}
	b.say(buyer, open)
	if text, _ := b.last(); !strings.Contains(text, "ya cerró") {
		t.Fatal(text)
	}
	base := waTestAccount(t, b.h.Accounts, "base")
	if code, _ := waDo(t, b.r, base, "owner", "GET", "/orders/sales", nil); code != 403 {
		t.Fatal(code)
	}
	if code, _ := b.api("viewer", "PUT", "/orders/sales/"+s.ID+"/active", map[string]any{"active": true}); code != 403 {
		t.Fatal("viewers only read")
	}
	if code, _ := waDo(t, b.r, other.account, "owner", "PUT", "/orders/sales/"+s.ID+"/active", map[string]any{"active": true}); code != 404 {
		t.Fatal("another account's sale")
	}
}

func TestWAOrderToERP(t *testing.T) {
	url, dbName := os.Getenv("WO_IT_ODOO"), os.Getenv("WO_IT_ODOO_DB")
	if url == "" {
		t.Skip("WO_IT_ODOO not set")
	}
	b := newOrderBench(t)
	ctx, h := context.Background(), b.h
	cl := odoo.New(url, dbName, "admin", "admin")
	sealed, _ := h.Secrets.Seal("admin")
	if err := db.SaveOdooConnection(ctx, h.Accounts, db.OdooConnection{AccountID: b.account, URL: url, DBName: dbName, Login: "admin", Secret: sealed}); err != nil {
		t.Fatal(err)
	}
	var product int
	if err := cl.Exec(ctx, "product.product", "create", []any{map[string]any{"name": "Hamburguesa", "list_price": 45}}, nil, &product); err != nil {
		t.Fatal(err)
	}

	// The panel: products, the sale, its links.
	code, out := b.api("viewer", "GET", "/orders/products?q=hambur", nil)
	if code != 200 || len(out["products"].([]any)) == 0 {
		t.Fatal(code, out)
	}
	if code, out = b.api("editor", "POST", "/orders/sales", testMenu(99999999)); code != 400 {
		t.Fatal(code, out)
	}
	code, sale := b.api("editor", "POST", "/orders/sales", testMenu(product))
	if code != 201 {
		t.Fatal(code, sale)
	}
	fb := sale["links"].(map[string]any)["facebook"].(string)
	if !strings.HasPrefix(fb, "https://wa.me/50255550000?text=") || !strings.Contains(fb, sale["code"].(string)+"-F") {
		t.Fatal(fb)
	}

	// Publishing: without a Page it explains; with one, the post has the link.
	path := "/orders/sales/" + sale["id"].(string) + "/publish"
	if code, out = b.api("editor", "POST", path, map[string]any{"caption": "¡Hoy hay hamburguesas!"}); code != 409 {
		t.Fatal(code, out)
	}
	pageID := "PAGE" + uuid.NewString()[:8]
	ptoken, _ := h.Secrets.Seal("PAGETOKEN")
	if err := db.SaveMetaPage(ctx, h.Accounts, db.MetaPage{PageID: pageID, AccountID: b.account, Name: "Burger GT", Token: ptoken}, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SelectMetaPage(ctx, h.Accounts, b.account, pageID, true); err != nil {
		t.Fatal(err)
	}
	if code, out = b.api("editor", "POST", path, map[string]any{"caption": "¡Hoy hay hamburguesas!"}); code != 200 {
		t.Fatal(code, out)
	}
	if len(b.g.feeds) != 1 || !strings.Contains(b.g.feeds[0]["message"].(string), fb) {
		t.Fatalf("%v", b.g.feeds)
	}
	if left, limit, _ := h.socialPostsLeft(ctx, b.account, ""); left != limit-1 {
		t.Fatalf("the post counts against the plan: %d of %d", left, limit)
	}

	// The buyer orders.
	buyer := testBuyer("5024")
	b.say(buyer, waorder.LinkText("Menú del viernes", sale["code"].(string), "F"))
	for _, title := range []string{"Bien cocida", "Queso", "Tocino", "Listo", "2", "Terminar", "Envío"} {
		b.tap(buyer, title)
	}
	b.say(buyer, "12 calle 4-55 zona 10, edificio azul")
	b.say(buyer, "Sin pepinillos")
	if text, _ := b.last(); !strings.Contains(text, "Total: Q132.00") {
		t.Fatal(text)
	}
	b.tap(buyer, "Confirmar")
	if text, _ := b.last(); !strings.Contains(text, "Q132.00") || !strings.Contains(text, "Efectivo al recibir") {
		t.Fatal(text)
	}

	// In the ERP: one confirmed order, even with several tries at once.
	list := func() map[string]any {
		_, out := b.api("viewer", "GET", "/orders", nil)
		os := out["orders"].([]any)
		if len(os) != 1 {
			t.Fatalf("%d orders", len(os))
		}
		return os[0].(map[string]any)
	}
	o := list()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); h.orderToERP(ctx, o["id"].(string)) }()
	}
	wg.Wait()
	for i := 0; o["erp_order"] == "" && i < 300; i++ {
		time.Sleep(time.Second)
		o = list()
		if o["erp_error"] != "" {
			t.Fatal(o["erp_error"])
		}
	}
	if o["erp_order"] == "" || o["erp_total"].(float64) != 132 || o["source"] != "facebook" {
		t.Fatalf("%v", o)
	}
	var sos []map[string]any
	if err := cl.SearchRead(ctx, "sale.order", []any{[]any{"client_order_ref", "=", o["code"]}}, []string{"state", "amount_total", "note", "partner_id", "order_line"}, "", 0, &sos); err != nil {
		t.Fatal(err)
	}
	if len(sos) != 1 || sos[0]["state"] != "sale" || !strings.Contains(odoo.Str(sos[0]["note"]), "Sin pepinillos") || odoo.M2O(sos[0]["partner_id"]) != "Ana López" {
		t.Fatalf("%v", sos)
	}
	var lines []map[string]any
	_ = cl.SearchRead(ctx, "sale.order.line", []any{[]any{"order_id.client_order_ref", "=", o["code"]}}, []string{"name", "product_uom_qty", "price_total"}, "id", 0, &lines)
	if len(lines) != 2 || !strings.Contains(odoo.Str(lines[0]["name"]), "Extras: Queso, Tocino") || lines[0]["price_total"].(float64) != 117 || lines[1]["price_total"].(float64) != 15 {
		t.Fatalf("%v", lines)
	}

	// A create that got cut before AndRho saved it: found, not repeated.
	_, _ = h.Accounts.Exec(ctx, `UPDATE wa_orders SET erp_order_id = 0, erp_order_name = '', erp_try_at = NULL WHERE id = $1`, o["id"])
	h.orderToERP(ctx, o["id"].(string))
	if again := list(); again["erp_order"] != o["erp_order"] {
		t.Fatalf("%v", again)
	}

	// The same buyer again: the same contact.
	raw, _ := db.GetWAOrder(ctx, h.Accounts, b.account, o["id"].(string))
	p1, err1 := erpOrderPartner(ctx, cl, raw, waorder.State{})
	p2, err2 := erpOrderPartner(ctx, cl, raw, waorder.State{})
	if err1 != nil || err2 != nil || p1 != p2 {
		t.Fatal(p1, p2, err1, err2)
	}

	// The panel writes to the buyer and moves the order.
	opath := "/orders/" + o["id"].(string)
	if code, out = b.api("editor", "POST", opath+"/message", map[string]any{"text": "¿Con papas?"}); code != 200 {
		t.Fatal(code, out)
	}
	if code, out = b.api("editor", "PUT", opath+"/status", map[string]any{"status": "en_camino"}); code != 200 || out["told"] != true {
		t.Fatal(code, out)
	}
	if text, _ := b.last(); !strings.Contains(text, "va en camino") {
		t.Fatal(text)
	}
	if code, _ = b.api("editor", "PUT", opath+"/status", map[string]any{"status": "preparando"}); code != 409 {
		t.Fatal("no going back", code)
	}
	// After 24 h: no free text; the change goes by template once approved.
	_, _ = h.Accounts.Exec(ctx, `UPDATE wa_inbound SET last_at = now() - interval '25 hours' WHERE phone = $1`, buyer)
	if code, _ = b.api("editor", "POST", opath+"/message", map[string]any{"text": "hola"}); code != 409 {
		t.Fatal("outside the window", code)
	}
	line, _ := h.buyerLine(ctx, b.account)
	if err := db.SaveWhatsAppTemplate(ctx, h.Accounts, line.acc.ID, db.WhatsAppTemplate{Name: tplOrderNotice, Language: tplLang, Status: "APPROVED"}); err != nil {
		t.Fatal(err)
	}
	if code, out = b.api("editor", "PUT", opath+"/status", map[string]any{"status": "cancelado"}); code != 200 || out["told"] != true || out["erp_ok"] != true {
		t.Fatal(code, out)
	}
	if text, _ := b.last(); !strings.Contains(text, tplOrderNotice) {
		t.Fatal(text)
	}
	_ = cl.SearchRead(ctx, "sale.order", []any{[]any{"client_order_ref", "=", o["code"]}}, []string{"state"}, "", 0, &sos)
	if sos[0]["state"] != "cancel" {
		t.Fatalf("%v", sos)
	}
}
