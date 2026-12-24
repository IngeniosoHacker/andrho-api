package discounts

import (
	"errors"
	"testing"
	"time"
)

func known(p string) bool { return p == "base" || p == "despegue" || p == "galaxy" }

func TestValidate(t *testing.T) {
	ok := Code{Code: " prueba100 ", Kind: KindPercent, Value: 100, Duration: Forever, Plans: []string{"despegue", "despegue", ""}}
	c, err := Validate(ok, known)
	if err != nil || c.Code != "PRUEBA100" || len(c.Plans) != 1 || c.Periods != 0 {
		t.Fatalf("valid code: %+v %v", c, err)
	}
	if c, _ := Validate(Code{Code: "UNO", Kind: KindAmount, Value: 50, Duration: Once, Periods: 9}, known); c.Periods != 1 {
		t.Errorf("once keeps periods %d", c.Periods)
	}
	now := time.Now()
	past := now.Add(-time.Hour)
	for name, bad := range map[string]Code{
		"short code":    {Code: "AB", Kind: KindPercent, Value: 10, Duration: Forever},
		"spaces":        {Code: "A B C", Kind: KindPercent, Value: 10, Duration: Forever},
		"kind":          {Code: "ABC", Kind: "free", Value: 10, Duration: Forever},
		"percent > 100": {Code: "ABC", Kind: KindPercent, Value: 101, Duration: Forever},
		"amount 0":      {Code: "ABC", Kind: KindAmount, Value: 0, Duration: Forever},
		"duration":      {Code: "ABC", Kind: KindPercent, Value: 10, Duration: "monthly"},
		"repeating 0":   {Code: "ABC", Kind: KindPercent, Value: 10, Duration: Repeating},
		"unknown plan":  {Code: "ABC", Kind: KindPercent, Value: 10, Duration: Forever, Plans: []string{"pro"}},
		"expires first": {Code: "ABC", Kind: KindPercent, Value: 10, Duration: Forever, StartsAt: &now, ExpiresAt: &past},
		"negative max":  {Code: "ABC", Kind: KindPercent, Value: 10, Duration: Forever, MaxRedemptions: -1},
	} {
		if _, err := Validate(bad, known); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCanRedeem(t *testing.T) {
	now := time.Now()
	later, before := now.Add(time.Hour), now.Add(-time.Hour)
	base := Code{Code: "X", Active: true, Plans: []string{"despegue"}}
	cases := []struct {
		name string
		mod  func(*Code)
		plan string
		want error
	}{
		{"ok", func(*Code) {}, "despegue", nil},
		{"inactive", func(c *Code) { c.Active = false }, "despegue", ErrInactive},
		{"not yet", func(c *Code) { c.StartsAt = &later }, "despegue", ErrNotYet},
		{"expired", func(c *Code) { c.ExpiresAt = &before }, "despegue", ErrExpired},
		{"exhausted", func(c *Code) { c.MaxRedemptions, c.Redeemed = 2, 2 }, "despegue", ErrExhausted},
		{"room left", func(c *Code) { c.MaxRedemptions, c.Redeemed = 2, 1 }, "despegue", nil},
		{"other plan", func(*Code) {}, "base", ErrPlan},
		{"all plans", func(c *Code) { c.Plans = nil }, "base", nil},
	}
	for _, tc := range cases {
		c := base
		tc.mod(&c)
		if err := c.CanRedeem(tc.plan, now); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestApply(t *testing.T) {
	full := Apply(Code{Code: "P", Kind: KindPercent, Value: 100, Duration: Forever, AppliesToSetup: true}, 750, 1500)
	if full.MonthlyFinal != 0 || full.SetupFinal != 0 || !full.Free {
		t.Errorf("100%% forever with setup: %+v", full)
	}
	noSetup := Apply(Code{Code: "P", Kind: KindPercent, Value: 100, Duration: Forever}, 750, 1500)
	if noSetup.MonthlyFinal != 0 || noSetup.SetupFinal != 1500 || noSetup.Free {
		t.Errorf("100%% forever without setup: %+v", noSetup)
	}
	if a := Apply(Code{Code: "P", Kind: KindPercent, Value: 100, Duration: Forever}, 750, 0); !a.Free {
		t.Errorf("100%% forever, no setup to pay, is free: %+v", a)
	}
	if a := Apply(Code{Code: "P", Kind: KindPercent, Value: 100, Duration: Repeating, Periods: 3}, 750, 0); a.Free {
		t.Errorf("100%% for 3 months is not free forever: %+v", a)
	}
	half := Apply(Code{Code: "H", Kind: KindPercent, Value: 15, Duration: Repeating, Periods: 3}, 349, 0)
	if half.MonthlyOff != 52 || half.MonthlyFinal != 297 { // 52.35 → 52
		t.Errorf("15%% of 349: %+v", half)
	}
	amt := Apply(Code{Code: "A", Kind: KindAmount, Value: 200, Duration: Once}, 120, 0)
	if amt.MonthlyOff != 120 || amt.MonthlyFinal != 0 {
		t.Errorf("amount larger than the price: %+v", amt)
	}
}

func TestLabel(t *testing.T) {
	for want, c := range map[string]Code{
		"50% por 3 meses":            {Kind: KindPercent, Value: 50, Duration: Repeating, Periods: 3},
		"100% siempre":               {Kind: KindPercent, Value: 100, Duration: Forever},
		"Q1,200 menos el primer mes": {Kind: KindAmount, Value: 1200, Duration: Once},
		"10% siempre, también en la construcción del sitio": {Kind: KindPercent, Value: 10, Duration: Forever, AppliesToSetup: true},
	} {
		if got := c.Label(); got != want {
			t.Errorf("Label() = %q, want %q", got, want)
		}
	}
}
