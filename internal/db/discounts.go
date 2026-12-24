package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/IngeniosoHacker/andrho-api/internal/discounts"
)

// Discount codes (internal/discounts) and the code each account has.

// ErrDuplicate: a discount code with that name already exists.
var ErrDuplicate = errors.New("db: duplicate")

const discountCols = `d.code, d.kind, d.value, d.duration, d.periods, d.plans, d.applies_to_setup, d.max_redemptions,
  d.redeemed, d.starts_at, d.expires_at, d.active, d.note, COALESCE(u.email, ''), d.created_at`

const discountFrom = ` FROM discount_codes d LEFT JOIN users u ON u.id = d.created_by`

func scanDiscount(row pgx.Row) (discounts.Code, error) {
	var c discounts.Code
	err := row.Scan(&c.Code, &c.Kind, &c.Value, &c.Duration, &c.Periods, &c.Plans, &c.AppliesToSetup, &c.MaxRedemptions,
		&c.Redeemed, &c.StartsAt, &c.ExpiresAt, &c.Active, &c.Note, &c.CreatedBy, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	if c.Plans == nil {
		c.Plans = []string{}
	}
	return c, err
}

// ListDiscountCodes returns every code, newest first.
func ListDiscountCodes(ctx context.Context, pool *pgxpool.Pool) ([]discounts.Code, error) {
	rows, err := pool.Query(ctx, `SELECT `+discountCols+discountFrom+` ORDER BY d.created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("db: list discount codes: %w", err)
	}
	defer rows.Close()
	out := []discounts.Code{}
	for rows.Next() {
		c, err := scanDiscount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetDiscountCode reads one code (normalized), ErrNotFound if there's none.
func GetDiscountCode(ctx context.Context, pool *pgxpool.Pool, code string) (discounts.Code, error) {
	return scanDiscount(pool.QueryRow(ctx, `SELECT `+discountCols+discountFrom+` WHERE d.code = $1`, discounts.Normalize(code)))
}

// CreateDiscountCode stores a validated code (discounts.Validate).
func CreateDiscountCode(ctx context.Context, pool *pgxpool.Pool, c discounts.Code, createdBy string) error {
	c.Code = discounts.Normalize(c.Code)
	if c.Plans == nil {
		c.Plans = []string{}
	}
	var by any
	if createdBy != "" {
		by = createdBy
	}
	_, err := pool.Exec(ctx,
		`INSERT INTO discount_codes (code, kind, value, duration, periods, plans, applies_to_setup, max_redemptions,
		   starts_at, expires_at, active, note, created_by)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, true, $11, $12)`,
		c.Code, c.Kind, c.Value, c.Duration, c.Periods, c.Plans, c.AppliesToSetup, c.MaxRedemptions,
		c.StartsAt, c.ExpiresAt, c.Note, by)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrDuplicate
	}
	if err != nil {
		return fmt.Errorf("db: create discount code: %w", err)
	}
	return nil
}

// DiscountPatch is what can change on an existing code: whether it can
// still be used, its note, its expiry and its maximum uses. The price it
// gives never changes (accounts that have it keep what they were told):
// for a different price, a new code.
type DiscountPatch struct {
	Active         *bool      `json:"active"`
	Note           *string    `json:"note"`
	ExpiresAt      *time.Time `json:"expires_at"`
	ClearExpiry    bool       `json:"clear_expiry"`
	MaxRedemptions *int       `json:"max_redemptions"`
}

// UpdateDiscountCode applies a patch; ErrNotFound if the code doesn't exist.
func UpdateDiscountCode(ctx context.Context, pool *pgxpool.Pool, code string, p DiscountPatch) error {
	tag, err := pool.Exec(ctx,
		`UPDATE discount_codes SET
		   active = COALESCE($2, active),
		   note = COALESCE($3, note),
		   expires_at = CASE WHEN $5 THEN NULL ELSE COALESCE($4, expires_at) END,
		   max_redemptions = COALESCE($6, max_redemptions),
		   updated_at = now()
		 WHERE code = $1`,
		discounts.Normalize(code), p.Active, p.Note, p.ExpiresAt, p.ClearExpiry, p.MaxRedemptions)
	if err != nil {
		return fmt.Errorf("db: update discount code: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RedeemDiscount gives the account a code for plan: it checks the code
// (discounts.Code.CanRedeem) under a row lock, so two signups can't both
// take the last use, counts the use and replaces any code the account had.
// Giving an account the code it already has changes nothing. appliedBy is
// the staff member applying it from the dashboard ("" at signup).
func RedeemDiscount(ctx context.Context, pool *pgxpool.Pool, accountID, code, plan, appliedBy string, now time.Time) (discounts.Code, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return discounts.Code{}, fmt.Errorf("db: redeem discount: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit

	c, err := scanDiscount(tx.QueryRow(ctx, `SELECT `+discountCols+discountFrom+` WHERE d.code = $1 FOR UPDATE OF d`, discounts.Normalize(code)))
	if errors.Is(err, ErrNotFound) {
		return c, discounts.ErrNotFound
	}
	if err != nil {
		return c, fmt.Errorf("db: redeem discount: %w", err)
	}
	var current string
	err = tx.QueryRow(ctx, `SELECT code FROM discount_redemptions WHERE account_id = $1`, accountID).Scan(&current)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return c, fmt.Errorf("db: redeem discount: %w", err)
	}
	if current == c.Code {
		return c, nil
	}
	if err := c.CanRedeem(plan, now); err != nil {
		return c, err
	}
	var by any
	if appliedBy != "" {
		by = appliedBy
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO discount_redemptions (account_id, code, periods_left, applied_by) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (account_id) DO UPDATE SET code = $2, periods_left = $3, applied_by = $4, redeemed_at = now()`,
		accountID, c.Code, c.Periods, by); err != nil {
		return c, fmt.Errorf("db: redeem discount: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE discount_codes SET redeemed = redeemed + 1, updated_at = now() WHERE code = $1`, c.Code); err != nil {
		return c, fmt.Errorf("db: redeem discount: %w", err)
	}
	c.Redeemed++
	return c, tx.Commit(ctx)
}

// ReleaseDiscount gives back the use a signup took, when that signup fails
// after redeeming and its account is deleted.
func ReleaseDiscount(ctx context.Context, pool *pgxpool.Pool, accountID string) error {
	_, err := pool.Exec(ctx,
		`WITH gone AS (DELETE FROM discount_redemptions WHERE account_id = $1 RETURNING code)
		 UPDATE discount_codes SET redeemed = greatest(redeemed - 1, 0), updated_at = now() WHERE code IN (SELECT code FROM gone)`, accountID)
	if err != nil {
		return fmt.Errorf("db: release discount: %w", err)
	}
	return nil
}

// RemoveDiscount takes the account's code away (its use stays counted).
func RemoveDiscount(ctx context.Context, pool *pgxpool.Pool, accountID string) error {
	if _, err := pool.Exec(ctx, `DELETE FROM discount_redemptions WHERE account_id = $1`, accountID); err != nil {
		return fmt.Errorf("db: remove discount: %w", err)
	}
	return nil
}

// AccountDiscount is the code an account has.
type AccountDiscount struct {
	Code        discounts.Code `json:"code"`
	PeriodsLeft int            `json:"periods_left"`
	AppliedBy   string         `json:"applied_by"` // staff email, "" = at signup
	RedeemedAt  time.Time      `json:"redeemed_at"`
}

// GetAccountDiscount returns the account's code, ErrNotFound without one.
func GetAccountDiscount(ctx context.Context, pool *pgxpool.Pool, accountID string) (AccountDiscount, error) {
	var a AccountDiscount
	var code string
	err := pool.QueryRow(ctx,
		`SELECT r.code, r.periods_left, COALESCE(u.email, ''), r.redeemed_at
		 FROM discount_redemptions r LEFT JOIN users u ON u.id = r.applied_by WHERE r.account_id = $1`, accountID,
	).Scan(&code, &a.PeriodsLeft, &a.AppliedBy, &a.RedeemedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, fmt.Errorf("db: account discount: %w", err)
	}
	a.Code, err = GetDiscountCode(ctx, pool, code)
	return a, err
}

// Redemption is one account that has a code.
type Redemption struct {
	SiteID      string    `json:"site_id"`
	CompanyName string    `json:"company_name"`
	Email       string    `json:"email"`
	Plan        string    `json:"plan"`
	PeriodsLeft int       `json:"periods_left"`
	AppliedBy   string    `json:"applied_by"`
	RedeemedAt  time.Time `json:"redeemed_at"`
}

// ListRedemptions returns the accounts that have a code, newest first.
func ListRedemptions(ctx context.Context, pool *pgxpool.Pool, code string) ([]Redemption, error) {
	rows, err := pool.Query(ctx,
		`SELECT a.site_id, a.company_name, a.email, a.plan, r.periods_left, COALESCE(u.email, ''), r.redeemed_at
		 FROM discount_redemptions r JOIN accounts a ON a.id = r.account_id LEFT JOIN users u ON u.id = r.applied_by
		 WHERE r.code = $1 ORDER BY r.redeemed_at DESC`, discounts.Normalize(code))
	if err != nil {
		return nil, fmt.Errorf("db: list redemptions: %w", err)
	}
	defer rows.Close()
	out := []Redemption{}
	for rows.Next() {
		var r Redemption
		if err := rows.Scan(&r.SiteID, &r.CompanyName, &r.Email, &r.Plan, &r.PeriodsLeft, &r.AppliedBy, &r.RedeemedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetComped moves an account between comped (free: a 100% code, nothing
// to charge) and pending_payment (created without paying, to charge once
// payments exist: payment_skipped, GET /admin/billing/skipped). Accounts
// in any other status (active, failed) are left alone.
func SetComped(ctx context.Context, pool *pgxpool.Pool, accountID string, comped bool) error {
	from, to := "pending_payment", "comped"
	if !comped {
		from, to = to, from
	}
	if _, err := pool.Exec(ctx,
		`UPDATE account_plan SET billing_status = $3, payment_skipped = ($3 = 'pending_payment'), updated_at = now()
		 WHERE account_id = $1 AND billing_status = $2`, accountID, from, to); err != nil {
		return fmt.Errorf("db: set billing status: %w", err)
	}
	return nil
}
