package handlers

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/IngeniosoHacker/andrho-api/internal/config"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/meta"
)

func TestMediaToken(t *testing.T) {
	h := &Handler{Cfg: &config.Config{JWTSecret: "s3cret", PublicURL: "https://api.andrho.com"}}
	acc := "6f1c2a8e-3b7d-4c55-9e0a-1d2e3f4a5b6c"
	u := h.mediaURL(acc, 42, time.Hour)
	if !strings.HasPrefix(u, "https://api.andrho.com/public/media/") || !strings.HasSuffix(u, ".png") {
		t.Fatal(u)
	}
	tok := strings.TrimPrefix(u, "https://api.andrho.com/public/media/")
	gotAcc, gotID, ok := h.parseMediaToken(tok)
	if !ok || gotAcc != acc || gotID != 42 {
		t.Fatal(gotAcc, gotID, ok)
	}
	// Tampered, expired or signed with another key: refused.
	if _, _, ok := h.parseMediaToken("A" + tok[1:]); ok {
		t.Fatal("tampered")
	}
	if _, _, ok := h.parseMediaToken(h.mediaToken(acc, 42, -time.Minute)); ok {
		t.Fatal("expired")
	}
	other := &Handler{Cfg: &config.Config{JWTSecret: "other"}}
	if _, _, ok := other.parseMediaToken(tok); ok {
		t.Fatal("other key")
	}
}

func TestSocialActionsAreAndRhos(t *testing.T) {
	for _, typ := range []string{"meta_post", "meta_catalog_sync", "marketplace_draft"} {
		s := db.Suggestion{Section: "facebook", Action: []byte(`{"type":"` + typ + `","product_ids":[1]}`)}
		if a := suggestionAction(s); a.Type != typ || !socialActions[a.Type] || len(a.ProductIDs) != 1 {
			t.Fatalf("%s: %+v", typ, a)
		}
	}
	if sectionSkillOf("facebook") != "social" {
		t.Fatal("facebook Creator tasks are social work")
	}
}

func TestSocialMetrics(t *testing.T) {
	gtz := time.FixedZone("GT", -6*3600)
	posts := []meta.PostStat{
		{ID: "P_1", Created: time.Date(2026, 12, 10, 19, 0, 0, 0, gtz), Format: "carrusel", Reactions: 20, Comments: 5},
		{ID: "P_2", Created: time.Date(2026, 12, 10, 19, 0, 0, 0, gtz), Format: "carrusel", Reactions: 10},
		{ID: "P_3", Created: time.Date(2026, 12, 7, 9, 0, 0, 0, gtz), Format: "foto", Reactions: 3},
	}
	m := socialMetrics(posts)
	if m["posts"] != 3 || m["engagement"] != 38 {
		t.Fatalf("%v", m)
	}
	f := m["formats"]
	if s := fmt.Sprintf("%+v", f); !strings.HasPrefix(s, "[{Label:carrusel Posts:2 Avg:17.5}") {
		t.Fatalf("formats %s", s)
	}
	if s := fmt.Sprintf("%+v", m["weekdays"]); !strings.Contains(s, "Jueves Posts:2") || !strings.Contains(s, "Lunes Posts:1") {
		t.Fatalf("weekdays %s", s)
	}
}
