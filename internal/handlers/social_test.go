package handlers

import (
	"strings"
	"testing"
	"time"

	"github.com/IngeniosoHacker/andrho-api/internal/config"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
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
