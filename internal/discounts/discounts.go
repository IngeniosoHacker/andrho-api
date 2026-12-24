// Package discounts is AndRho's own discount codes: for test companies (a
// 100% code) and, later, promotions. The code lives on our side only: we
// validate it, compute the final price and, once payments exist, send the
// payment provider just the amount to charge (recurrente-suscripciones.md).
//
// A code takes a percent or a fixed amount (quetzales) off the monthly
// total, and optionally off the one-time setup (the website's
// construction). Its duration says for how many monthly charges:
//
//	once       the first charge only
//	repeating  the first Periods charges
//	forever    every charge
//
// This package is pure: db/discounts.go stores codes and redemptions,
// handlers wire them into /plans/quote, the signup and /admin/discounts.
package discounts

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Kinds and durations.
const (
	KindPercent = "percent"
	KindAmount  = "amount"

	Once      = "once"
	Repeating = "repeating"
	Forever   = "forever"
)

// Code is one discount code (table discount_codes).
type Code struct {
	Code           string     `json:"code"`
	Kind           string     `json:"kind"`  // percent | amount
	Value          int        `json:"value"` // 1-100 (percent) or quetzales
	Duration       string     `json:"duration"`
	Periods        int        `json:"periods"` // repeating only
	Plans          []string   `json:"plans"`   // empty: every plan
	AppliesToSetup bool       `json:"applies_to_setup"`
	MaxRedemptions int        `json:"max_redemptions"` // 0: no limit
	Redeemed       int        `json:"redeemed"`
	StartsAt       *time.Time `json:"starts_at"`
	ExpiresAt      *time.Time `json:"expires_at"`
	Active         bool       `json:"active"`
	Note           string     `json:"note"`
	CreatedBy      string     `json:"created_by,omitempty"` // staff email
	CreatedAt      time.Time  `json:"created_at"`
}

// Why a code can't be used.
var (
	ErrNotFound  = errors.New("discounts: not found")
	ErrInactive  = errors.New("discounts: inactive")
	ErrNotYet    = errors.New("discounts: not started")
	ErrExpired   = errors.New("discounts: expired")
	ErrExhausted = errors.New("discounts: no redemptions left")
	ErrPlan      = errors.New("discounts: not for this plan")
)

// Message says in Spanish why a code was refused, for the signup.
func Message(err error) string {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInactive), errors.Is(err, ErrNotYet):
		return "Ese código no existe o no está activo."
	case errors.Is(err, ErrExpired):
		return "Ese código ya venció."
	case errors.Is(err, ErrExhausted):
		return "Ese código ya se usó todas las veces que permitía."
	case errors.Is(err, ErrPlan):
		return "Ese código no aplica al plan que elegiste."
	}
	return "No pudimos aplicar ese código."
}

var codeRe = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]{2,31}$`)

// Normalize is how codes are stored and compared: trimmed, upper case.
func Normalize(code string) string { return strings.ToUpper(strings.TrimSpace(code)) }

// Validate checks a new code (POST /admin/discounts) and returns it
// normalized. plansKnown says whether a plan id exists.
func Validate(c Code, plansKnown func(string) bool) (Code, error) {
	c.Code = Normalize(c.Code)
	c.Note = strings.TrimSpace(c.Note)
	switch {
	case !codeRe.MatchString(c.Code):
		return c, errors.New("el código va de 3 a 32 caracteres: letras, números, - o _")
	case c.Kind != KindPercent && c.Kind != KindAmount:
		return c, errors.New("el tipo es percent o amount")
	case c.Kind == KindPercent && (c.Value < 1 || c.Value > 100):
		return c, errors.New("el porcentaje va de 1 a 100")
	case c.Kind == KindAmount && (c.Value < 1 || c.Value > 1_000_000):
		return c, errors.New("el monto debe ser mayor a 0")
	case c.Duration != Once && c.Duration != Repeating && c.Duration != Forever:
		return c, errors.New("la duración es once, repeating o forever")
	case c.Duration == Repeating && (c.Periods < 1 || c.Periods > 120):
		return c, errors.New("indica de 1 a 120 cobros con descuento")
	case c.MaxRedemptions < 0:
		return c, errors.New("el máximo de usos no puede ser negativo")
	case c.StartsAt != nil && c.ExpiresAt != nil && !c.ExpiresAt.After(*c.StartsAt):
		return c, errors.New("el vencimiento debe ser después del inicio")
	}
	switch c.Duration {
	case Once:
		c.Periods = 1
	case Forever:
		c.Periods = 0
	}
	clean := []string{}
	for _, p := range c.Plans {
		p = strings.TrimSpace(p)
		if p == "" || slices.Contains(clean, p) {
			continue
		}
		if !plansKnown(p) {
			return c, fmt.Errorf("plan desconocido: %s", p)
		}
		clean = append(clean, p)
	}
	c.Plans = clean
	return c, nil
}

// ForPlan reports whether the code covers a plan.
func (c Code) ForPlan(plan string) bool {
	return len(c.Plans) == 0 || slices.Contains(c.Plans, plan)
}

// CanRedeem checks a code for a new redemption on plan at now.
func (c Code) CanRedeem(plan string, now time.Time) error {
	switch {
	case !c.Active:
		return ErrInactive
	case c.StartsAt != nil && now.Before(*c.StartsAt):
		return ErrNotYet
	case c.ExpiresAt != nil && !now.Before(*c.ExpiresAt):
		return ErrExpired
	case c.MaxRedemptions > 0 && c.Redeemed >= c.MaxRedemptions:
		return ErrExhausted
	case !c.ForPlan(plan):
		return ErrPlan
	}
	return nil
}

// Applied is a code applied to a price, in quetzales.
type Applied struct {
	Code         string `json:"code"`
	Label        string `json:"label"` // "50% por 3 meses"
	Duration     string `json:"duration"`
	Periods      int    `json:"periods"`
	Monthly      int    `json:"monthly"` // before the discount
	MonthlyOff   int    `json:"monthly_off"`
	MonthlyFinal int    `json:"monthly_final"`
	Setup        int    `json:"setup"`
	SetupOff     int    `json:"setup_off"`
	SetupFinal   int    `json:"setup_final"`
	// Free: nothing to charge, ever (a 100% forever code, setup included
	// or none). The account is "comped": active without a payment.
	Free bool `json:"free"`
}

// Apply takes the code off a monthly total and a one-time setup.
func Apply(c Code, monthly, setup int) Applied {
	a := Applied{Code: c.Code, Label: c.Label(), Duration: c.Duration, Periods: c.Periods, Monthly: monthly, Setup: setup}
	a.MonthlyOff = off(c, monthly)
	if c.AppliesToSetup {
		a.SetupOff = off(c, setup)
	}
	a.MonthlyFinal = monthly - a.MonthlyOff
	a.SetupFinal = setup - a.SetupOff
	a.Free = c.Duration == Forever && a.MonthlyFinal == 0 && a.SetupFinal == 0
	return a
}

// off is the discount on one amount: never more than the amount, rounded
// to the nearest quetzal.
func off(c Code, amount int) int {
	if amount <= 0 {
		return 0
	}
	var d int
	if c.Kind == KindPercent {
		d = (amount*c.Value + 50) / 100
	} else {
		d = c.Value
	}
	return min(d, amount)
}

// Label says what the code gives, in Spanish: "50% por 3 meses",
// "Q200 menos el primer mes", "100% siempre".
func (c Code) Label() string {
	what := fmt.Sprintf("%d%%", c.Value)
	if c.Kind == KindAmount {
		what = fmt.Sprintf("Q%s menos", thousands(c.Value))
	}
	switch c.Duration {
	case Once:
		what += " el primer mes"
	case Repeating:
		if c.Periods == 1 {
			what += " el primer mes"
		} else {
			what += fmt.Sprintf(" por %d meses", c.Periods)
		}
	default:
		what += " siempre"
	}
	if c.AppliesToSetup {
		what += ", también en la construcción del sitio"
	}
	return what
}

func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
