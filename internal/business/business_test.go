package business

import (
	"slices"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		sectors []string
		desc    string
		want    string
	}{
		{[]string{"restaurantes"}, "", "restaurantes"},
		{[]string{"comercio", "restaurantes"}, "", "restaurantes"}, // food wins
		{[]string{"salud"}, "", "servicios"},
		{[]string{"comercio"}, "", "ventas"},
		{[]string{"manufactura"}, "", ""}, // makes what it sells: no type yet
		{nil, "Somos una empresa de plomería y electricidad en zona 10", "servicios"},
		{nil, "Tenemos una pizzería con entregas", "restaurantes"},
		{nil, "Una ferretería en Mixco", "ventas"},
		{nil, "", ""},
		{[]string{"manufactura"}, "fábrica de muebles", ""}, // sectors given: description not used
		{[]string{"servicios"}, "Somos una constructora con tres obras en Mixco", "construccion"},
		{nil, "Hacemos remodelaciones y obra gris", "construccion"},
	}
	for _, c := range cases {
		if got := Classify(c.sectors, c.desc); got != c.want {
			t.Errorf("Classify(%v, %q) = %q, want %q", c.sectors, c.desc, got, c.want)
		}
	}
}

func TestOdooApps(t *testing.T) {
	got := OdooApps("restaurantes", []string{"stock", "point_of_sale"})
	if !slices.Equal(got, []string{"stock", "point_of_sale", "pos_restaurant", "product_expiry", "purchase"}) {
		t.Errorf("restaurantes: %v", got)
	}
	if got := OdooApps("", []string{"stock"}); !slices.Equal(got, []string{"stock"}) {
		t.Errorf("no type: %v", got)
	}
}

func TestProfilesAreComplete(t *testing.T) {
	for _, k := range Keys {
		p, ok := Get(k)
		if !ok || p.Name == "" || len(p.Modules) == 0 || len(p.Sections) == 0 || len(p.Site.Sections) == 0 || p.Site.CTA == "" {
			t.Errorf("profile %q incomplete", k)
		}
	}
}

func TestClassifyAnswers(t *testing.T) {
	cases := []struct {
		sectors, sales, social []string
		desc                   string
		want                   string
	}{
		{[]string{"comercio"}, []string{"tienda", "redes"}, []string{"facebook"}, "", "en_vivo"},
		{[]string{"comercio"}, []string{"redes"}, []string{"instagram", "tiktok"}, "", "en_vivo"},
		{[]string{"comercio"}, []string{"redes"}, []string{"tiktok"}, "", "ventas"},       // no Facebook or Instagram page
		{[]string{"comercio"}, []string{"tienda"}, []string{"facebook"}, "", "ventas"},    // has a page but doesn't sell there
		{[]string{"manufactura"}, []string{"redes"}, []string{"facebook"}, "", "en_vivo"}, // no type of its own
		{[]string{"restaurantes"}, []string{"redes"}, []string{"facebook"}, "", "restaurantes"},
		{[]string{"servicios"}, []string{"redes"}, []string{"instagram"}, "", "servicios"},
		{[]string{"comercio"}, nil, nil, "Vendo pacas en lives de Facebook", "en_vivo"}, // description read with sectors
		{nil, nil, nil, "Una ferretería en Mixco", "ventas"},
	}
	for _, c := range cases {
		if got := ClassifyAnswers(c.sectors, c.sales, c.social, c.desc); got != c.want {
			t.Errorf("ClassifyAnswers(%v, %v, %v, %q) = %q, want %q", c.sectors, c.sales, c.social, c.desc, got, c.want)
		}
	}
}
