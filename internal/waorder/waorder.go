// Package waorder is the WhatsApp ordering conversation: a buyer opens a
// sale (a menu of customizable products) from a post's link and completes
// the order by tapping options. It's pure: Step takes the sale, where the
// buyer was and what they sent, and says what to answer; the handlers keep
// the state, send the messages and create the order in the ERP.
//
//	link ─▶ item ─▶ its options, group by group ─▶ quantity ─▶ [add more | finish]
//	     ─▶ delivery or pickup ─▶ address ─▶ note ─▶ summary ─▶ confirm
package waorder

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Limits of a sale, so any of them fits in a chat.
const (
	MaxItems   = 50
	MaxGroups  = 8
	MaxChoices = 30
	MaxQty     = 50
	MaxLines   = 30
	pageSize   = 9 // a WhatsApp list has 10 rows: one is "Ver más"
	// maxMisses: after this many messages AndRho doesn't understand it goes
	// quiet, so it never talks over the store's staff.
	maxMisses = 2
)

// Choice is one option: "Grande", +Q20.
type Choice struct {
	Name  string  `json:"name"`
	Price float64 `json:"price"` // added to the item's price
}

// Group is one question about an item: size, dough, extras.
type Group struct {
	Name     string   `json:"name"`
	Required bool     `json:"required"`
	Max      int      `json:"max"` // how many may be chosen; 1 = only one
	Choices  []Choice `json:"choices"`
}

// Item is something the sale offers, a product of the store's ERP.
type Item struct {
	ProductID   int     `json:"product_id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Price       float64 `json:"price"`
	Groups      []Group `json:"groups"`
}

// Sale is what a link opens.
type Sale struct {
	Title       string  `json:"title"`
	Intro       string  `json:"intro"`
	Items       []Item  `json:"items"`
	Delivery    bool    `json:"delivery"`
	Pickup      bool    `json:"pickup"`
	DeliveryFee float64 `json:"delivery_fee"`
	PickupInfo  string  `json:"pickup_info"`  // where and when
	PaymentInfo string  `json:"payment_info"` // how to pay: AndRho doesn't charge
}

// Validate reports what's wrong with a sale, for its owner.
func (s *Sale) Validate() error {
	s.Title, s.Intro = strings.TrimSpace(s.Title), strings.TrimSpace(s.Intro)
	s.PickupInfo, s.PaymentInfo = strings.TrimSpace(s.PickupInfo), strings.TrimSpace(s.PaymentInfo)
	switch {
	case s.Title == "":
		return errors.New("Ponle nombre a la venta.")
	case len([]rune(s.Title)) > 60:
		return errors.New("El nombre de la venta es muy largo (máximo 60 letras).")
	case len([]rune(s.Intro)) > 500 || len([]rune(s.PickupInfo)) > 300 || len([]rune(s.PaymentInfo)) > 500:
		return errors.New("Uno de los textos es muy largo.")
	case len(s.Items) == 0:
		return errors.New("Agrega por lo menos un producto.")
	case len(s.Items) > MaxItems:
		return fmt.Errorf("Una venta puede tener hasta %d productos.", MaxItems)
	case !s.Delivery && !s.Pickup:
		return errors.New("Elige si haces envíos, si recogen o las dos.")
	case !okPrice(s.DeliveryFee):
		return errors.New("Revisa el precio del envío.")
	}
	for i := range s.Items {
		it := &s.Items[i]
		it.Name = strings.TrimSpace(it.Name)
		if it.Name == "" || it.ProductID <= 0 {
			return errors.New("Cada producto tiene que venir de tu inventario.")
		}
		if !okPrice(it.Price) {
			return fmt.Errorf("Revisa el precio de %s.", it.Name)
		}
		if len(it.Groups) > MaxGroups {
			return fmt.Errorf("%s tiene demasiadas preguntas (máximo %d).", it.Name, MaxGroups)
		}
		for j := range it.Groups {
			gr := &it.Groups[j]
			gr.Name = strings.TrimSpace(gr.Name)
			if gr.Name == "" {
				return fmt.Errorf("A una pregunta de %s le falta el nombre.", it.Name)
			}
			if len(gr.Choices) == 0 || len(gr.Choices) > MaxChoices {
				return fmt.Errorf("«%s» de %s necesita entre 1 y %d opciones.", gr.Name, it.Name, MaxChoices)
			}
			gr.Max = min(max(gr.Max, 1), len(gr.Choices))
			for k := range gr.Choices {
				ch := &gr.Choices[k]
				ch.Name = strings.TrimSpace(ch.Name)
				if ch.Name == "" || !okPrice(ch.Price) {
					return fmt.Errorf("Revisa las opciones de «%s» en %s.", gr.Name, it.Name)
				}
			}
		}
	}
	return nil
}

func okPrice(p float64) bool { return !math.IsNaN(p) && p >= 0 && p <= 1_000_000 }

// Line is an item in the cart.
type Line struct {
	ProductID int      `json:"product_id"`
	Name      string   `json:"name"`
	Options   []string `json:"options"` // "Tamaño: Grande", "Extras: Queso, Jamón"
	Unit      float64  `json:"unit"`    // with its options
	Qty       int      `json:"qty"`
}

// Total is the line's price.
func (l Line) Total() float64 { return cents(l.Unit * float64(l.Qty)) }

// Steps of the conversation.
const (
	StepItem    = "item"
	StepOption  = "option"
	StepQty     = "qty"
	StepMore    = "more"
	StepFulfil  = "fulfil"
	StepAddress = "address"
	StepNote    = "note"
	StepConfirm = "confirm"
)

// State is where a buyer is. Ver changes with every question: an answer
// tapped on an older question is recognized and asked again.
type State struct {
	Step    string   `json:"step"`
	Ver     int      `json:"ver"`
	Page    int      `json:"page"`
	Cart    []Line   `json:"cart"`
	Item    int      `json:"item"`
	Group   int      `json:"group"`
	Picked  [][]int  `json:"picked"` // by group of the current item
	Fulfil  string   `json:"fulfil"` // delivery | pickup
	Address string   `json:"address"`
	Note    string   `json:"note"`
	Misses  int      `json:"misses"`
	Seen    []string `json:"seen"` // message ids already handled (Meta repeats webhooks)
}

// Option is a tappable answer.
type Option struct {
	ID, Title, Description string
}

// Reply is one message to the buyer. Options go as buttons when List is
// "", or as a list opened by the button named List.
type Reply struct {
	Text    string
	Options []Option
	List    string
}

// Input is what the buyer sent.
type Input struct {
	MessageID, ButtonID, Text string
}

// Event is what the handler has to do besides answering.
type Event string

const (
	None    Event = ""
	Confirm Event = "confirm"
	Cancel  Event = "cancel"
)

// Prefix of the ids of this conversation's options.
const Prefix = "wo:"

// Repeated reports whether the message was already handled.
func (st *State) Repeated(id string) bool { return id != "" && slices.Contains(st.Seen, id) }

func (st *State) see(id string) {
	if id == "" {
		return
	}
	st.Seen = append(st.Seen, id)
	if len(st.Seen) > 30 {
		st.Seen = st.Seen[len(st.Seen)-30:]
	}
}

// Start opens a sale. With a single item it goes straight to its options.
func Start(s Sale, messageID string) (State, []Reply) {
	st := State{Cart: []Line{}, Item: -1}
	st.see(messageID)
	hi := "*" + s.Title + "*"
	if s.Intro != "" {
		hi += "\n" + s.Intro
	}
	hi += "\n\nArma tu pedido tocando las opciones. Escribe *cancelar* para salir."
	out := []Reply{{Text: hi}}
	if len(s.Items) == 1 {
		return st, append(out, st.pickItem(s, 0))
	}
	st.Step = StepItem
	return st, append(out, st.ask(s))
}

// Step handles a message. handled=false: it isn't for the order (the buyer
// is talking with the store).
func Step(s Sale, st *State, in Input) (out []Reply, ev Event, handled bool) {
	if st.Repeated(in.MessageID) {
		return nil, None, true
	}
	st.see(in.MessageID)
	if strings.HasPrefix(in.ButtonID, Prefix) {
		ver, verb, arg := parseID(in.ButtonID)
		if ver != st.Ver {
			// An older question: repeat the current one.
			return []Reply{st.ask(s)}, None, true
		}
		st.Misses = 0
		out, ev = st.answer(s, verb, arg)
		return out, ev, true
	}
	if in.ButtonID != "" {
		return nil, None, false
	}
	text := strings.TrimSpace(in.Text)
	switch fold(text) {
	case "cancelar", "cancelar pedido", "salir":
		return []Reply{{Text: "Listo, cancelamos el pedido. Cuando quieras, vuelve a abrir el enlace de la venta."}}, Cancel, true
	case "menu", "seguir", "continuar", "pedido":
		st.Misses = 0
		return []Reply{st.ask(s)}, None, true
	}
	if out, ev, ok := st.typed(s, text); ok {
		st.Misses = 0
		return out, ev, true
	}
	st.Misses++
	if st.Misses > maxMisses || text == "" {
		return nil, None, false
	}
	if st.Misses == maxMisses {
		return []Reply{{Text: "No te entendí. Si tienes una duda, escríbela aquí y la tienda te responde. Para seguir con tu pedido escribe *seguir*, o *cancelar* para salir."}}, None, true
	}
	return []Reply{st.ask(s)}, None, true
}

func parseID(id string) (ver int, verb string, arg int) {
	p := strings.Split(id, ":")
	if len(p) != 4 {
		return -1, "", 0
	}
	ver, err := strconv.Atoi(p[1])
	if err != nil {
		return -1, "", 0
	}
	arg, _ = strconv.Atoi(p[3])
	return ver, p[2], arg
}

// answer handles a tap on the current question.
func (st *State) answer(s Sale, verb string, arg int) ([]Reply, Event) {
	one := func(r Reply) ([]Reply, Event) { return []Reply{r}, None }
	if verb == "page" && arg >= 0 {
		st.Page = arg
		return one(st.ask(s))
	}
	switch {
	case st.Step == StepItem && verb == "item" && arg >= 0 && arg < len(s.Items):
		return one(st.pickItem(s, arg))
	case st.Step == StepOption && verb == "opt":
		return one(st.pickOption(s, arg))
	case st.Step == StepOption && verb == "next":
		return one(st.nextGroup(s))
	case st.Step == StepQty && verb == "qty":
		return one(st.setQty(s, arg))
	case st.Step == StepMore && verb == "add":
		return one(st.goTo(s, StepItem))
	case st.Step == StepMore && verb == "end":
		return one(st.checkout(s))
	case st.Step == StepMore && verb == "undo" && len(st.Cart) > 0:
		st.Cart = st.Cart[:len(st.Cart)-1]
		if len(st.Cart) == 0 {
			return one(st.goTo(s, StepItem))
		}
		return one(st.goTo(s, StepMore))
	case st.Step == StepFulfil && (verb == "ship" && s.Delivery || verb == "pick" && s.Pickup):
		return one(st.setFulfil(s, map[string]string{"ship": "delivery", "pick": "pickup"}[verb]))
	case st.Step == StepNote && verb == "skip":
		st.Note = ""
		return one(st.goTo(s, StepConfirm))
	case st.Step == StepConfirm && verb == "yes" && len(st.Cart) > 0:
		return nil, Confirm
	case st.Step == StepConfirm && verb == "edit":
		return one(st.goTo(s, StepMore))
	case st.Step == StepConfirm && verb == "no":
		return []Reply{{Text: "Listo, cancelamos el pedido. Cuando quieras, vuelve a abrir el enlace de la venta."}}, Cancel
	}
	return one(st.ask(s))
}

// typed handles text: the address, the note, a quantity or an option's name.
func (st *State) typed(s Sale, text string) ([]Reply, Event, bool) {
	r := []rune(text)
	switch st.Step {
	case StepAddress:
		if len(r) < 8 {
			return []Reply{{Text: "Escribe la dirección completa: zona, calle, número y una referencia."}}, None, text != ""
		}
		st.Address = string(r[:min(len(r), 300)])
		return []Reply{st.goTo(s, StepNote)}, None, true
	case StepNote:
		if text == "" {
			return nil, None, false
		}
		st.Note = string(r[:min(len(r), 300)])
		return []Reply{st.goTo(s, StepConfirm)}, None, true
	case StepQty:
		if n, err := strconv.Atoi(text); err == nil {
			return []Reply{st.setQty(s, n)}, None, true
		}
		return nil, None, false
	}
	names, verbs := st.choices(s)
	if i := match(names, text); i >= 0 {
		out, ev := st.answer(s, verbs[i].verb, verbs[i].arg)
		return out, ev, true
	}
	return nil, None, false
}

type tap struct {
	verb string
	arg  int
}

// choices are all the answers to the current question, by name.
func (st *State) choices(s Sale) ([]string, []tap) {
	names, taps := []string{}, []tap{}
	add := func(n, v string, a int) { names, taps = append(names, n), append(taps, tap{v, a}) }
	switch st.Step {
	case StepItem:
		for i, it := range s.Items {
			add(it.Name, "item", i)
		}
	case StepOption:
		for i, c := range s.Items[st.Item].Groups[st.Group].Choices {
			add(c.Name, "opt", i)
		}
		if t := st.nextTitle(s); t != "" {
			add(t, "next", 0)
		}
	case StepMore:
		add("Agregar otro", "add", 0)
		add("Terminar", "end", 0)
		add("Quitar el último", "undo", 0)
	case StepFulfil:
		add("Envío", "ship", 0)
		add("Recoger", "pick", 0)
	case StepConfirm:
		add("Confirmar", "yes", 0)
		add("Sí", "yes", 0)
		add("Cambiar", "edit", 0)
		add("No", "no", 0)
	}
	return names, taps
}

// match finds the only name that is, or contains, what they typed.
func match(names []string, text string) int {
	t, found := fold(text), -1
	if t == "" {
		return -1
	}
	for i, n := range names {
		if fold(n) == t {
			return i
		}
	}
	if len([]rune(t)) < 3 {
		return -1
	}
	for i, n := range names {
		if strings.Contains(fold(n), t) {
			if found >= 0 {
				return -1
			}
			found = i
		}
	}
	return found
}

func (st *State) goTo(s Sale, step string) Reply {
	st.Step, st.Page = step, 0
	return st.ask(s)
}

func (st *State) pickItem(s Sale, i int) Reply {
	if len(st.Cart) >= MaxLines {
		return st.goTo(s, StepMore)
	}
	st.Item, st.Group = i, 0
	st.Picked = make([][]int, len(s.Items[i].Groups))
	if len(s.Items[i].Groups) == 0 {
		return st.goTo(s, StepQty)
	}
	return st.goTo(s, StepOption)
}

func (st *State) pickOption(s Sale, c int) Reply {
	gr := s.Items[st.Item].Groups[st.Group]
	if c < 0 || c >= len(gr.Choices) {
		return st.ask(s)
	}
	if gr.Max <= 1 {
		st.Picked[st.Group] = []int{c}
		return st.nextGroup(s)
	}
	// Several: tapping one again takes it off.
	if i := slices.Index(st.Picked[st.Group], c); i >= 0 {
		st.Picked[st.Group] = slices.Delete(st.Picked[st.Group], i, i+1)
	} else if len(st.Picked[st.Group]) < gr.Max {
		st.Picked[st.Group] = append(st.Picked[st.Group], c)
	}
	if len(st.Picked[st.Group]) == gr.Max {
		return st.nextGroup(s)
	}
	return st.ask(s)
}

func (st *State) nextGroup(s Sale) Reply {
	it := s.Items[st.Item]
	if it.Groups[st.Group].Required && len(st.Picked[st.Group]) == 0 {
		return st.ask(s)
	}
	if st.Group+1 < len(it.Groups) {
		st.Group++
		return st.goTo(s, StepOption)
	}
	return st.goTo(s, StepQty)
}

func (st *State) setQty(s Sale, n int) Reply {
	if n < 1 || n > MaxQty {
		return st.ask(s)
	}
	l := st.line(s)
	l.Qty = n
	st.Cart = append(st.Cart, l)
	return st.goTo(s, StepMore)
}

// line is the current item with what's been picked, one unit.
func (st *State) line(s Sale) Line {
	it := s.Items[st.Item]
	l := Line{ProductID: it.ProductID, Name: it.Name, Options: []string{}, Unit: it.Price, Qty: 1}
	for g, picked := range st.Picked {
		if len(picked) == 0 {
			continue
		}
		names := []string{}
		for _, c := range picked {
			names = append(names, it.Groups[g].Choices[c].Name)
			l.Unit += it.Groups[g].Choices[c].Price
		}
		l.Options = append(l.Options, it.Groups[g].Name+": "+strings.Join(names, ", "))
	}
	l.Unit = cents(l.Unit)
	return l
}

func (st *State) checkout(s Sale) Reply {
	switch {
	case s.Delivery && s.Pickup:
		return st.goTo(s, StepFulfil)
	case s.Delivery:
		return st.setFulfil(s, "delivery")
	default:
		return st.setFulfil(s, "pickup")
	}
}

func (st *State) setFulfil(s Sale, how string) Reply {
	st.Fulfil = how
	if how == "delivery" {
		return st.goTo(s, StepAddress)
	}
	st.Address = ""
	return st.goTo(s, StepNote)
}

// Subtotal, Fee and Total of the cart.
func (st *State) Subtotal() float64 {
	t := 0.0
	for _, l := range st.Cart {
		t += l.Total()
	}
	return cents(t)
}

func (st *State) Fee(s Sale) float64 {
	if st.Fulfil == "delivery" {
		return cents(s.DeliveryFee)
	}
	return 0
}

func (st *State) Total(s Sale) float64 { return cents(st.Subtotal() + st.Fee(s)) }

// ask writes the current question. Every question has a new Ver.
func (st *State) ask(s Sale) Reply {
	st.Ver++
	id := func(verb string, arg int) string { return fmt.Sprintf("%s%d:%s:%d", Prefix, st.Ver, verb, arg) }
	switch st.Step {
	case StepOption:
		it := s.Items[st.Item]
		gr := it.Groups[st.Group]
		text := "*" + it.Name + "*\n" + gr.Name
		if gr.Max > 1 {
			text += fmt.Sprintf(" (hasta %d)", gr.Max)
		} else if !gr.Required {
			text += " (opcional)"
		}
		if names := st.pickedNames(s); names != "" {
			text += "\nLlevas: " + names
		}
		opts := make([]Option, 0, len(gr.Choices)+1)
		for i, c := range gr.Choices {
			o := Option{ID: id("opt", i), Title: c.Name}
			if c.Price > 0 {
				o.Description = "+" + Money(c.Price)
			}
			if slices.Contains(st.Picked[st.Group], i) {
				o.Description = "Ya elegido, toca para quitarlo"
			}
			opts = append(opts, o)
		}
		var extra *Option
		if t := st.nextTitle(s); t != "" {
			extra = &Option{ID: id("next", 0), Title: t}
		}
		return st.offer(text, "Ver opciones", opts, extra, id)
	case StepQty:
		l := st.line(s)
		text := "*" + l.Name + "*"
		if len(l.Options) > 0 {
			text += "\n" + strings.Join(l.Options, "\n")
		}
		text += "\n" + Money(l.Unit) + " cada uno\n\n¿Cuántos quieres? Toca o escribe el número."
		return Reply{Text: text, Options: []Option{{ID: id("qty", 1), Title: "1"}, {ID: id("qty", 2), Title: "2"}, {ID: id("qty", 3), Title: "3"}}}
	case StepMore:
		return Reply{Text: "Tu pedido:\n" + st.cartText() + "\n\nVan " + Money(st.Subtotal()) + ".",
			Options: []Option{{ID: id("add", 0), Title: "Agregar otro"}, {ID: id("end", 0), Title: "Terminar"}, {ID: id("undo", 0), Title: "Quitar el último"}}}
	case StepFulfil:
		text := "¿Cómo lo quieres recibir?"
		if s.DeliveryFee > 0 {
			text += "\nEl envío cuesta " + Money(s.DeliveryFee) + "."
		}
		return Reply{Text: text, Options: []Option{{ID: id("ship", 0), Title: "Envío"}, {ID: id("pick", 0), Title: "Recoger"}}}
	case StepAddress:
		return Reply{Text: "¿A qué dirección lo enviamos? Escribe zona, calle, número y una referencia."}
	case StepNote:
		return Reply{Text: "¿Alguna indicación para tu pedido? Escríbela, o toca el botón.", Options: []Option{{ID: id("skip", 0), Title: "Sin indicaciones"}}}
	case StepConfirm:
		return Reply{Text: st.Summary(s) + "\n\n¿Lo confirmas?",
			Options: []Option{{ID: id("yes", 0), Title: "Confirmar"}, {ID: id("edit", 0), Title: "Cambiar"}, {ID: id("no", 0), Title: "Cancelar"}}}
	}
	opts := make([]Option, 0, len(s.Items))
	for i, it := range s.Items {
		d := Money(it.Price)
		if it.Description != "" {
			d += " · " + it.Description
		}
		opts = append(opts, Option{ID: id("item", i), Title: it.Name, Description: d})
	}
	st.Step = StepItem
	return st.offer("¿Qué te gustaría pedir?", "Ver el menú", opts, nil, id)
}

// nextTitle is the way out of a group without picking (more): "" when an
// answer is still needed.
func (st *State) nextTitle(s Sale) string {
	gr := s.Items[st.Item].Groups[st.Group]
	switch {
	case len(st.Picked[st.Group]) > 0:
		return "Listo"
	case !gr.Required:
		return "Sin agregar"
	}
	return ""
}

func (st *State) pickedNames(s Sale) string {
	names := []string{}
	for _, c := range st.Picked[st.Group] {
		names = append(names, s.Items[st.Item].Groups[st.Group].Choices[c].Name)
	}
	return strings.Join(names, ", ")
}

// offer shows opts as buttons when they fit (3, short, with their prices in
// the text) or as a list, by pages. extra is always at hand.
func (st *State) offer(text, button string, opts []Option, extra *Option, id func(string, int) string) Reply {
	all := opts
	if extra != nil {
		all = append(slices.Clone(opts), *extra)
	}
	if len(all) <= 3 && !slices.ContainsFunc(all, func(o Option) bool { return len([]rune(o.Title)) > 20 }) {
		for _, o := range all {
			if o.Description != "" {
				text += "\n• " + o.Title + ": " + o.Description
			}
		}
		return Reply{Text: text, Options: all}
	}
	size := pageSize
	if extra != nil {
		size--
	}
	rows := []Option{}
	if len(all) <= 10 {
		rows = all
	} else {
		pages := (len(opts) + size - 1) / size
		if st.Page >= pages {
			st.Page = 0
		}
		from := st.Page * size
		rows = append(rows, opts[from:min(from+size, len(opts))]...)
		if extra != nil {
			rows = append(rows, *extra)
		}
		rows = append(rows, Option{ID: id("page", (st.Page+1)%pages), Title: "Ver más", Description: fmt.Sprintf("Página %d de %d", st.Page+1, pages)})
	}
	out := make([]Option, len(rows))
	for i, o := range rows {
		// WhatsApp cuts titles at 24: the whole name goes below.
		if r := []rune(o.Title); len(r) > 24 {
			o.Description = strings.TrimSuffix(o.Title+" · "+o.Description, " · ")
			o.Title = string(r[:23]) + "…"
		}
		out[i] = o
	}
	return Reply{Text: text, Options: out, List: button}
}

func (st *State) cartText() string {
	rows := []string{}
	for _, l := range st.Cart {
		r := fmt.Sprintf("%d × %s: %s", l.Qty, l.Name, Money(l.Total()))
		for _, o := range l.Options {
			r += "\n   " + o
		}
		rows = append(rows, r)
	}
	return strings.Join(rows, "\n")
}

// Summary is the whole order, as the buyer confirms it.
func (st *State) Summary(s Sale) string {
	out := "*Tu pedido*\n" + st.cartText()
	if fee := st.Fee(s); fee > 0 {
		out += "\nEnvío: " + Money(fee)
	}
	out += "\n*Total: " + Money(st.Total(s)) + "*"
	if st.Fulfil == "delivery" {
		out += "\n\nEnvío a: " + st.Address
	} else {
		out += "\n\nPasas a recogerlo"
		if s.PickupInfo != "" {
			out += ": " + s.PickupInfo
		}
	}
	if st.Note != "" {
		out += "\nIndicaciones: " + st.Note
	}
	return out
}

// Money writes a price ("Q85.00", "Q1,250.00").
func Money(v float64) string {
	s := strconv.FormatFloat(cents(v), 'f', 2, 64)
	whole, dec, _ := strings.Cut(s, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	return "Q" + whole + "." + dec
}

func cents(v float64) float64 { return math.Round(v*100) / 100 }

var folder = strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n", "¡", "", "!", "", "¿", "", "?", "", ".", "", ",", "")

func fold(s string) string {
	return strings.Join(strings.Fields(folder.Replace(strings.ToLower(s))), " ")
}

// --- the link ------------------------------------------------------------------

// Sources of an order: where its link was posted.
var Sources = map[string]string{"F": "facebook", "I": "instagram", "T": "tiktok", "D": "directo"}

var codePattern = regexp.MustCompile(`(?i)\bventa\s+([A-Z0-9]{5})(?:-([FITD]))?\b`)

const digits = "0123456789"

// ValidCode reports whether a random code can be a sale's.
func ValidCode(c string) bool { return len(c) == 5 && strings.ContainsAny(c, digits) }

// LinkText is what the link types for the buyer.
func LinkText(title, code, source string) string {
	return "Hola, quiero pedir de " + title + " (venta " + code + "-" + source + ")"
}

// Code finds a sale's code and the source in a message.
func Code(text string) (code, source string) {
	// Codes always have a digit (ValidCode): "la venta sigue" isn't one. The
	// last one wins: the title is the owner's and could look like a code.
	all := codePattern.FindAllStringSubmatch(text, -1)
	all = slices.DeleteFunc(all, func(m []string) bool { return !strings.ContainsAny(m[1], digits) })
	if len(all) == 0 {
		return "", ""
	}
	m := all[len(all)-1]
	source = Sources[strings.ToUpper(m[2])]
	if source == "" {
		source = "directo"
	}
	return strings.ToUpper(m[1]), source
}
