package insights

import (
	"strings"
	"testing"
	"time"
)

func gt(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, guatemala) }

func TestBestPostingSlot(t *testing.T) {
	posts := []SocialPost{}
	// Thursdays 7 pm with several photos do 3x better than the rest.
	for _, d := range []int{3, 10, 17} {
		posts = append(posts, SocialPost{Created: gt(2026, 12, d, 19), Format: "carrusel", Engagement: 30})
	}
	for i := 0; i < 7; i++ {
		posts = append(posts, SocialPost{Created: gt(2026, 11, 2+i, 10), Format: "foto", Engagement: 8})
	}
	s, ok := bestPostingSlot(posts)
	if !ok || s.weekday != time.Thursday || s.hour != 19 || s.format != "carrusel" || s.n != 3 {
		t.Fatalf("%+v %v", s, ok)
	}
	var a analysis
	proposeSlot(&a, s, posts)
	if len(a.proposals) != 1 || a.proposals[0].Title != "Repite el formato con varias fotos el jueves a las 7 pm" {
		t.Fatalf("%+v", a.proposals)
	}
	if _, ok := bestPostingSlot(posts[:5]); ok {
		t.Fatal("too few posts should not give a slot")
	}
	flat := []SocialPost{}
	for i := 0; i < 10; i++ {
		flat = append(flat, SocialPost{Created: gt(2026, 11, 2+i%3, 10), Format: "foto", Engagement: 5})
	}
	if _, ok := bestPostingSlot(flat); ok {
		t.Fatal("no slot stands out")
	}
}

func TestNextSlot(t *testing.T) {
	now := gt(2026, 12, 10, 18).Add(30 * time.Minute) // Thursday 6:30 pm
	if got := nextSlot(now, time.Thursday, 19); !got.Equal(gt(2026, 12, 17, 19)) {
		t.Fatalf("less than an hour ahead moves a week: %v", got)
	}
	if got := nextSlot(gt(2026, 12, 8, 9), time.Thursday, 19); !got.Equal(gt(2026, 12, 10, 19)) {
		t.Fatalf("%v", got)
	}
	if hourLabel(19) != "7 pm" || hourLabel(0) != "12 am" || hourLabel(12) != "12 pm" || hourLabel(9) != "9 am" {
		t.Fatal("hourLabel")
	}
}

func TestSocialRules(t *testing.T) {
	now := time.Now()
	products := []socialProduct{
		{id: 1, name: "Bolsa", qty: 40, price: 120, cost: 60, sold30: 1, created: now.AddDate(0, -3, 0), synced: true},
		{id: 2, name: "Gorra", qty: 30, price: 80, cost: 30, sold30: 20, created: now.AddDate(0, -3, 0), synced: true}, // sells: no
		{id: 3, name: "Chaqueta", qty: 2, price: 450, cost: 200, created: now.AddDate(0, -2, 0), synced: true},
		{id: 4, name: "Blusa nueva", qty: 3, price: 95, cost: 40, sold30: 1, created: now.AddDate(0, 0, -3)},
		{id: 5, name: "Cinturón", qty: 50, price: 60, cost: 20, created: now.AddDate(0, -3, 0), synced: true}, // posted already
	}
	posted := map[int]bool{5: true}
	var a analysis
	at := now.Add(48 * time.Hour)
	slowStockPosts(&a, products, posted, true, true, &at)
	newForCatalog(&a, products)
	marketplaceDrafts(&a, products, posted)
	if len(a.proposals) != 3 {
		t.Fatalf("%d proposals: %+v", len(a.proposals), a.proposals)
	}
	post, cat, mkt := a.proposals[0].Action, a.proposals[1].Action, a.proposals[2].Action
	if post.Type != "meta_post" || len(post.ProductIDs) != 1 || post.ProductIDs[0] != 1 || strings.Join(post.Channels, ",") != "facebook,instagram" ||
		post.ScheduleAt == nil || !strings.Contains(post.Caption, "Bolsa") || !strings.Contains(post.Caption, "Q120.00") {
		t.Fatalf("post %+v", post)
	}
	if cat.Type != "meta_catalog_sync" || len(cat.ProductIDs) != 1 || cat.ProductIDs[0] != 4 {
		t.Fatalf("catalog %+v", cat)
	}
	if mkt.Type != "marketplace_draft" || len(mkt.ProductIDs) != 1 || mkt.ProductIDs[0] != 3 {
		t.Fatalf("marketplace %+v", mkt)
	}
	ps := []Proposal{a.proposals[0]}
	withCaption(ps)
	withCaption(ps)
	if strings.Count(ps[0].Body, "Texto que se publicará") != 1 {
		t.Fatalf("caption once: %q", ps[0].Body)
	}
}

func TestCaptionFor(t *testing.T) {
	one := CaptionFor([]string{"Blusa"}, []float64{85}, []string{"Talla M"})
	many := CaptionFor([]string{"Blusa", "Falda"}, []float64{85, 120}, []string{"", ""})
	if !strings.Contains(one, "Q85.00") || !strings.Contains(one, "Talla M") || !strings.Contains(many, "• Falda: Q120.00") {
		t.Fatal(one, many)
	}
}
