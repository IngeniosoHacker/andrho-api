package waorder

import (
	"fmt"
	"strings"
	"testing"
)

func pizza() Sale {
	return Sale{Title: "Pizzas del viernes", Intro: "Horno de leña.", Delivery: true, Pickup: true, DeliveryFee: 15, PickupInfo: "zona 10",
		Items: []Item{
			{ProductID: 1, Name: "Pizza", Price: 60, Groups: []Group{
				{Name: "Tamaño", Required: true, Max: 1, Choices: []Choice{{"Mediana", 0}, {"Grande", 25}}},
				{Name: "Extras", Max: 2, Choices: []Choice{{"Queso", 10}, {"Jamón", 12.5}, {"Hongos", 8}, {"Aceitunas", 5}}},
			}},
			{ProductID: 2, Name: "Limonada", Price: 12},
		}}
}

type chat struct {
	t    *testing.T
	s    Sale
	st   State
	last Reply
	n    int
}

func open(t *testing.T, s Sale) *chat {
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	st, out := Start(s, "m0")
	return &chat{t: t, s: s, st: st, last: out[len(out)-1]}
}

func (c *chat) send(in Input) Event {
	c.t.Helper()
	c.n++
	in.MessageID = fmt.Sprint("m", c.n)
	out, ev, handled := Step(c.s, &c.st, in)
	if !handled {
		c.t.Fatalf("not handled: %+v at %s", in, c.st.Step)
	}
	if len(out) > 0 {
		c.last = out[len(out)-1]
	}
	c.check()
	return ev
}

// check: every message respects WhatsApp's limits.
func (c *chat) check() {
	c.t.Helper()
	r := c.last
	if r.List == "" && len(r.Options) > 3 || len(r.Options) > 10 {
		c.t.Fatalf("%d options (list %q)", len(r.Options), r.List)
	}
	ids := map[string]bool{}
	for _, o := range r.Options {
		limit := 20
		if r.List != "" {
			limit = 24
		}
		if n := len([]rune(o.Title)); n == 0 || n > limit {
			c.t.Fatalf("title %q", o.Title)
		}
		if ids[o.ID] {
			c.t.Fatalf("repeated id %s", o.ID)
		}
		ids[o.ID] = true
	}
}

func (c *chat) tap(title string) Event {
	c.t.Helper()
	for _, o := range c.last.Options {
		if o.Title == title {
			return c.send(Input{ButtonID: o.ID, Text: title})
		}
	}
	c.t.Fatalf("no option %q in %+v", title, c.last)
	return None
}

func (c *chat) at(step string) {
	c.t.Helper()
	if c.st.Step != step {
		c.t.Fatalf("at %s, want %s", c.st.Step, step)
	}
}

func TestWholeOrder(t *testing.T) {
	c := open(t, pizza())
	c.tap("Pizza")
	c.tap("Grande")
	c.at(StepOption)
	c.tap("Queso")
	c.at(StepOption)
	c.tap("Jamón") // the second of 2: goes on by itself
	c.at(StepQty)
	c.tap("2")
	if len(c.st.Cart) != 1 || c.st.Cart[0].Unit != 107.5 || c.st.Subtotal() != 215 {
		t.Fatalf("%+v", c.st.Cart)
	}
	c.tap("Agregar otro")
	c.send(Input{Text: "limonada"}) // typed instead of tapped
	c.at(StepQty)
	c.send(Input{Text: "10"})
	c.tap("Terminar")
	c.tap("Envío")
	c.at(StepAddress)
	c.send(Input{Text: "zona 1"})
	c.at(StepAddress) // too short
	c.send(Input{Text: "5a calle 3-20 zona 1, portón verde"})
	c.send(Input{Text: "Sin cebolla"})
	c.at(StepConfirm)
	for _, want := range []string{"2 × Pizza: Q215.00", "Tamaño: Grande", "Extras: Queso, Jamón", "Envío: Q15.00", "Total: Q350.00", "portón verde", "Sin cebolla"} {
		if !strings.Contains(c.last.Text, want) {
			t.Fatalf("missing %q in\n%s", want, c.last.Text)
		}
	}
	if ev := c.tap("Confirmar"); ev != Confirm {
		t.Fatal(ev)
	}
	if c.st.Total(c.s) != 350 {
		t.Fatal(c.st.Total(c.s))
	}
}

func TestOldButtonsAndRepeats(t *testing.T) {
	c := open(t, pizza())
	old := c.last.Options[1].ID // Limonada, in the first menu
	c.tap("Pizza")
	c.send(Input{ButtonID: old})
	c.at(StepOption)
	if c.st.Item != 0 {
		t.Fatal("an old button must not change the item")
	}
	c.tap("Mediana")
	c.tap("Sin agregar")
	qty := c.last.Options[0].ID
	in := Input{MessageID: "same", ButtonID: qty}
	Step(c.s, &c.st, in)
	out, _, handled := Step(c.s, &c.st, in)
	if len(c.st.Cart) != 1 || len(out) != 0 || !handled {
		t.Fatalf("a repeated webhook added again: %+v", c.st.Cart)
	}
}

func TestToggleRequiredAndUndo(t *testing.T) {
	c := open(t, pizza())
	c.tap("Pizza")
	for _, o := range c.last.Options {
		if o.Title == "Listo" || o.Title == "Sin agregar" {
			t.Fatal("a required group can't be skipped")
		}
	}
	c.tap("Mediana")
	c.tap("Queso")
	c.tap("Queso") // off again
	c.tap("Hongos")
	c.tap("Listo")
	c.tap("1")
	if c.st.Subtotal() != 68 {
		t.Fatalf("%+v", c.st.Cart)
	}
	c.tap("Quitar el último")
	c.at(StepItem)
	if len(c.st.Cart) != 0 {
		t.Fatal("empty again")
	}
}

func TestGoesQuietForTheStaff(t *testing.T) {
	c := open(t, pizza())
	c.send(Input{Text: "¿tienen estacionamiento?"})
	c.send(Input{Text: "es que voy en carro"})
	for _, m := range []string{"hola??", "bueno"} {
		if out, _, handled := Step(c.s, &c.st, Input{MessageID: m, Text: m}); handled || len(out) > 0 {
			t.Fatal("must leave the chat to the store")
		}
	}
	c.send(Input{Text: "Seguir"})
	c.at(StepItem)
	if _, _, handled := Step(c.s, &c.st, Input{ButtonID: "live:yes:4"}); handled {
		t.Fatal("another feature's button")
	}
	if ev := c.send(Input{Text: "Cancelar"}); ev != Cancel {
		t.Fatal(ev)
	}
}

func TestLongMenuPages(t *testing.T) {
	s := Sale{Title: "Menú", Pickup: true}
	for i := range 23 {
		s.Items = append(s.Items, Item{ProductID: i + 1, Name: fmt.Sprintf("Plato número %d con un nombre larguísimo", i+1), Price: 10})
	}
	c := open(t, s)
	c.check()
	seen := map[string]bool{}
	for range 3 {
		for _, o := range c.last.Options {
			if o.Title != "Ver más" {
				seen[o.ID[strings.LastIndex(o.ID, ":"):]] = true
			}
		}
		c.tap("Ver más")
	}
	if len(seen) != 23 {
		t.Fatalf("%d of 23 dishes reachable", len(seen))
	}
	c.send(Input{Text: "plato número 23 con"})
	c.at(StepQty)
	if c.st.Item != 22 {
		t.Fatal(c.st.Item)
	}
	c.send(Input{Text: "1"})
	c.tap("Terminar") // only pickup: no question
	c.at(StepNote)
	c.tap("Sin indicaciones")
	c.at(StepConfirm)
}

func TestExactlyTenAndManyExtras(t *testing.T) {
	g := Group{Name: "Ingredientes", Max: 20}
	for i := range 20 {
		g.Choices = append(g.Choices, Choice{Name: fmt.Sprint("Ingrediente ", i+1), Price: 1})
	}
	c := open(t, Sale{Title: "Arma tu ensalada", Pickup: true, Items: []Item{{ProductID: 1, Name: "Ensalada", Price: 30, Groups: []Group{g}}}})
	c.at(StepOption) // one item: straight to its options
	c.check()
	c.tap("Ingrediente 1")
	c.tap("Ver más")
	c.tap("Ingrediente 9")
	c.tap("Listo")
	if l := c.st.line(c.s); l.Unit != 32 {
		t.Fatalf("%+v", l)
	}
}

func TestValidate(t *testing.T) {
	bad := []func(*Sale){
		func(s *Sale) { s.Title = " " }, func(s *Sale) { s.Items = nil }, func(s *Sale) { s.Delivery, s.Pickup = false, false },
		func(s *Sale) { s.Items[0].Price = -1 }, func(s *Sale) { s.Items[0].ProductID = 0 },
		func(s *Sale) { s.Items[0].Groups[0].Choices = nil }, func(s *Sale) { s.Items[0].Groups[1].Choices[0].Price = -3 },
	}
	for i, f := range bad {
		s := pizza()
		f(&s)
		if s.Validate() == nil {
			t.Fatalf("case %d passed", i)
		}
	}
}

func TestCodeAndMoney(t *testing.T) {
	code, src := Code(LinkText("Gran venta ABCDE", "7F3K2", "F"))
	if code != "7F3K2" || src != "facebook" {
		t.Fatal(code, src)
	}
	if c, s := Code("VENTA 7f3k2"); c != "7F3K2" || s != "directo" {
		t.Fatal(c, s)
	}
	if c, _ := Code("¿la venta sigue?"); c != "" {
		t.Fatal(c)
	}
	if Money(1234567.5) != "Q1,234,567.50" || Money(85) != "Q85.00" {
		t.Fatal(Money(1234567.5))
	}
}
