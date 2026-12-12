package handlers

import (
	"testing"
	"time"

	"github.com/IngeniosoHacker/andrho-api/internal/config"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/meta"
)

func TestStateCarriesLink(t *testing.T) {
	h := &Handler{Cfg: &config.Config{JWTSecret: "k"}}
	acc, user, link, ok := h.readStateLink(h.signStateLink("A", "U", "L"))
	if !ok || acc != "A" || user != "U" || link != "L" {
		t.Fatal(acc, user, link, ok)
	}
	// Panel logins (no link) read as before.
	acc, user, ok = h.readState(h.signState("A", "U"))
	if _, _, l, _ := h.readStateLink(h.signState("A", "U")); !ok || acc != "A" || user != "U" || l != "" {
		t.Fatal("plain state")
	}
	other := &Handler{Cfg: &config.Config{JWTSecret: "other"}}
	if _, _, _, ok := other.readStateLink(h.signStateLink("A", "U", "L")); ok {
		t.Fatal("other key")
	}
}

func TestSelectToken(t *testing.T) {
	h := &Handler{Cfg: &config.Config{JWTSecret: "k", DashboardURL: "https://dev.andrho.com/dashboard/"}}
	acc, link, ok := h.readSelect(h.signSelect("A", "L"))
	if !ok || acc != "A" || link != "L" {
		t.Fatal(acc, link, ok)
	}
	if _, _, ok := h.readSelect(h.signState("A", "U")); ok {
		t.Fatal("a login state is not a select token")
	}
	if got := h.linkBack("ok", "S"); got != "https://dev.andrho.com/conectar/meta/?r=ok&s=S" {
		t.Fatal(got)
	}
	if (&Handler{Cfg: &config.Config{}}).siteOrigin() != "https://andrho.com" {
		t.Fatal("default origin")
	}
}

func TestLinkStatus(t *testing.T) {
	now := time.Now()
	used := now.Add(-time.Hour)
	cases := map[string]db.MetaLink{
		"valid":   {ExpiresAt: now.Add(time.Hour)},
		"expired": {ExpiresAt: now.Add(-time.Minute)},
		"used":    {ExpiresAt: now.Add(time.Hour), UsedAt: &used},
		"revoked": {ExpiresAt: now.Add(time.Hour), RevokedAt: &used},
	}
	for want, l := range cases {
		if got := l.Status(now); got != want {
			t.Fatalf("%s: got %s", want, got)
		}
	}
}

func TestEveryScopeExplained(t *testing.T) {
	for _, p := range permissionViews(meta.Scopes) {
		if p.Title == p.Scope || p.Why == "" {
			t.Fatalf("%s has no plain-language explanation", p.Scope)
		}
	}
	if m := meta.Missing([]string{"pages_show_list"}); len(m) != len(meta.Scopes)-1 {
		t.Fatal(m)
	}
}
