package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BillingCheckout mirrors `billing_checkouts`: a Recurrente checkout we
// created for an account.
type BillingCheckout struct {
	ID        string     `json:"id"`
	AccountID string     `json:"-"`
	Kind      string     `json:"kind"` // plan | setup
	Plan      string     `json:"plan"`
	Monthly   int        `json:"monthly"`
	Setup     int        `json:"setup"`
	Code      string     `json:"code"`
	Test      bool       `json:"test"`
	LiveMode  bool       `json:"live_mode"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	PaidAt    *time.Time `json:"paid_at,omitempty"`
	// Interval: month | year (kind plan).
	Interval string `json:"billing_interval"`
}

const billingCheckoutCols = `id, account_id, kind, plan, monthly, setup, code, test, live_mode, status, created_at, paid_at, billing_interval`

func scanBillingCheckout(row pgx.Row) (BillingCheckout, error) {
	var b BillingCheckout
	err := row.Scan(&b.ID, &b.AccountID, &b.Kind, &b.Plan, &b.Monthly, &b.Setup, &b.Code, &b.Test, &b.LiveMode, &b.Status, &b.CreatedAt, &b.PaidAt, &b.Interval)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	return b, err
}

// CreateBillingCheckout records a checkout.
func CreateBillingCheckout(ctx context.Context, pool *pgxpool.Pool, b BillingCheckout, createdBy string) error {
	var by *string
	if createdBy != "" {
		by = &createdBy
	}
	if b.Interval != "year" {
		b.Interval = "month"
	}
	_, err := pool.Exec(ctx,
		`INSERT INTO billing_checkouts (id, account_id, plan, monthly, setup, code, test, live_mode, created_by, kind, billing_interval)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		b.ID, b.AccountID, b.Plan, b.Monthly, b.Setup, b.Code, b.Test, b.LiveMode, by, b.Kind, b.Interval)
	if err != nil {
		return fmt.Errorf("db: create billing checkout: %w", err)
	}
	return nil
}

// GetBillingCheckout returns one checkout.
func GetBillingCheckout(ctx context.Context, pool *pgxpool.Pool, id string) (BillingCheckout, error) {
	return scanBillingCheckout(pool.QueryRow(ctx, `SELECT `+billingCheckoutCols+` FROM billing_checkouts WHERE id = $1`, id))
}

// ListBillingCheckouts returns an account's checkouts, newest first.
func ListBillingCheckouts(ctx context.Context, pool *pgxpool.Pool, accountID string, limit int) ([]BillingCheckout, error) {
	rows, err := pool.Query(ctx, `SELECT `+billingCheckoutCols+` FROM billing_checkouts WHERE account_id = $1 ORDER BY created_at DESC LIMIT $2`, accountID, limit)
	if err != nil {
		return nil, fmt.Errorf("db: list billing checkouts: %w", err)
	}
	defer rows.Close()
	out := []BillingCheckout{}
	for rows.Next() {
		b, err := scanBillingCheckout(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// MarkCheckoutPaid records a paid checkout and, for kind 'plan',
// activates the account's plan, in one transaction. It returns false when the checkout was already
// paid (nothing changed: confirm and webhook both land here).
func MarkCheckoutPaid(ctx context.Context, pool *pgxpool.Pool, id string, liveMode bool) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var accountID, kind, interval string
	err = tx.QueryRow(ctx,
		`UPDATE billing_checkouts SET status = 'paid', paid_at = now(), live_mode = $2
		  WHERE id = $1 AND status <> 'paid' RETURNING account_id, kind, billing_interval`, id, liveMode).Scan(&accountID, &kind, &interval)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("db: mark checkout paid: %w", err)
	}
	if kind != "plan" {
		return true, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE account_plan SET billing_status = 'active', payment_skipped = false, payment_provider = 'recurrente',
		   payment_ref = $2, billing_interval = $3, failed_at = NULL, updated_at = now() WHERE account_id = $1`, accountID, id, interval); err != nil {
		return false, fmt.Errorf("db: activate account plan: %w", err)
	}
	return true, tx.Commit(ctx)
}

// SetBillingStatusByRef moves the plan whose payment_ref is ref (a paid
// checkout) to status: 'failed' when a monthly charge fails, 'active' when
// it is paid again. failed_at keeps the first failure (the grace runs from
// it) and is cleared once paid.
func SetBillingStatusByRef(ctx context.Context, pool *pgxpool.Pool, ref, status string) (string, error) {
	var accountID string
	err := pool.QueryRow(ctx,
		`UPDATE account_plan SET billing_status = $2, updated_at = now(),
		        failed_at = CASE WHEN $2 = 'failed' THEN COALESCE(failed_at, now()) ELSE NULL END
		  WHERE payment_ref = $1 AND payment_provider = 'recurrente' AND billing_status IN ('active', 'failed')
		  RETURNING account_id`, ref, status).Scan(&accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return accountID, err
}

// WebhookDeliverySeen reports a webhook already handled (by svix-id).
func WebhookDeliverySeen(ctx context.Context, pool *pgxpool.Pool, svixID string) (bool, error) {
	var seen bool
	err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM billing_webhook_events WHERE svix_id = $1)`, svixID).Scan(&seen)
	return seen, err
}

// RecordWebhookDelivery marks a webhook as handled.
func RecordWebhookDelivery(ctx context.Context, pool *pgxpool.Pool, svixID, eventType string) error {
	_, err := pool.Exec(ctx,
		`INSERT INTO billing_webhook_events (svix_id, event_type) VALUES ($1, $2) ON CONFLICT DO NOTHING`, svixID, eventType)
	return err
}

// SetupPaid reports whether the website's construction was paid.
func SetupPaid(ctx context.Context, pool *pgxpool.Pool, accountID string) (bool, error) {
	var paid bool
	err := pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM billing_checkouts WHERE account_id = $1 AND kind = 'setup' AND status = 'paid')`, accountID).Scan(&paid)
	return paid, err
}

// HoldJobsForPayment moves the account's runnable jobs (pendiente) to
// esperando_pago and returns the account's jobs as they are now.
func HoldJobsForPayment(ctx context.Context, pool *pgxpool.Pool, accountID string) ([]ProvisioningJob, error) {
	if _, err := pool.Exec(ctx,
		`UPDATE provisioning_jobs SET status = 'esperando_pago', detail = 'Empieza en cuanto se confirme tu pago.', updated_at = now()
		  WHERE account_id = $1 AND status = 'pendiente'`, accountID); err != nil {
		return nil, fmt.Errorf("db: hold jobs: %w", err)
	}
	return ListProvisioningJobs(ctx, pool, accountID)
}

// ReleaseJobsAfterPayment moves the account's held jobs back to pendiente,
// except those of the kinds in keep, and returns them (to run). The
// detail is set again by the job itself.
func ReleaseJobsAfterPayment(ctx context.Context, pool *pgxpool.Pool, accountID string, keep []string) ([]ProvisioningJob, error) {
	if keep == nil {
		keep = []string{}
	}
	rows, err := pool.Query(ctx,
		`UPDATE provisioning_jobs SET status = 'pendiente', detail = 'En cola', updated_at = now()
		  WHERE account_id = $1 AND status = 'esperando_pago' AND NOT (kind = ANY($2)) RETURNING `+jobCols, accountID, keep)
	if err != nil {
		return nil, fmt.Errorf("db: release jobs: %w", err)
	}
	defer rows.Close()
	out := []ProvisioningJob{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// SetBrandTaskHeld records (or clears) a brand task waiting for payment;
// it returns whether one was held before.
func SetBrandTaskHeld(ctx context.Context, pool *pgxpool.Pool, accountID string, held bool) (bool, error) {
	var was bool
	err := pool.QueryRow(ctx,
		`UPDATE account_setup SET brand_task_held = $2 WHERE account_id = $1
		 RETURNING (SELECT brand_task_held FROM account_setup WHERE account_id = $1)`, accountID, held).Scan(&was)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return was, err
}

// HasHeldJobs reports jobs waiting for the account's payment.
func HasHeldJobs(ctx context.Context, pool *pgxpool.Pool, accountID string) (bool, error) {
	var held bool
	err := pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM provisioning_jobs WHERE account_id = $1 AND status = 'esperando_pago')`, accountID).Scan(&held)
	return held, err
}

// HoldJob puts one job to wait for a payment.
func HoldJob(ctx context.Context, pool *pgxpool.Pool, id string) error {
	_, err := pool.Exec(ctx,
		`UPDATE provisioning_jobs SET status = 'esperando_pago', detail = 'Empieza en cuanto se confirme su pago.', updated_at = now()
		  WHERE id = $1 AND status = 'pendiente'`, id)
	return err
}
