package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Orders by WhatsApp: the sales and their orders (schema.sql, handlers/orders.go).

// WASale is a sale buyers open from a link.
type WASale struct {
	ID, AccountID, Code  string
	Menu                 json.RawMessage
	Active               bool
	CreatedAt, UpdatedAt time.Time
	Opened, Confirmed    int     // orders
	Sold                 float64 // of the confirmed ones
}

const waSaleSelect = `SELECT s.id::text, s.account_id::text, s.code, s.menu, s.active, s.created_at, s.updated_at,
	(SELECT count(*) FROM wa_orders o WHERE o.sale_id = s.id),
	(SELECT count(*) FROM wa_orders o WHERE o.sale_id = s.id AND o.confirmed_at IS NOT NULL AND o.status <> 'cancelado'),
	(SELECT COALESCE(sum(o.total), 0)::float8 FROM wa_orders o WHERE o.sale_id = s.id AND o.confirmed_at IS NOT NULL AND o.status <> 'cancelado')
	FROM wa_sales s `

func scanWASale(row pgx.Row) (WASale, error) {
	var s WASale
	err := row.Scan(&s.ID, &s.AccountID, &s.Code, &s.Menu, &s.Active, &s.CreatedAt, &s.UpdatedAt, &s.Opened, &s.Confirmed, &s.Sold)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// InsertWASale creates a sale; ok=false when its code is taken.
func InsertWASale(ctx context.Context, pool *pgxpool.Pool, s WASale) (ok bool, err error) {
	tag, err := pool.Exec(ctx, `INSERT INTO wa_sales (id, account_id, code, menu) VALUES ($1, $2, $3, $4) ON CONFLICT (code) DO NOTHING`,
		s.ID, s.AccountID, s.Code, s.Menu)
	return err == nil && tag.RowsAffected() == 1, err
}

// UpdateWASale replaces a sale's menu. Orders already open keep theirs.
func UpdateWASale(ctx context.Context, pool *pgxpool.Pool, accountID, id string, menu json.RawMessage) error {
	tag, err := pool.Exec(ctx, `UPDATE wa_sales SET menu = $3, updated_at = now() WHERE id = $2 AND account_id = $1`, accountID, id, menu)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// SetWASaleActive opens or closes a sale.
func SetWASaleActive(ctx context.Context, pool *pgxpool.Pool, accountID, id string, active bool) error {
	tag, err := pool.Exec(ctx, `UPDATE wa_sales SET active = $3, updated_at = now() WHERE id = $2 AND account_id = $1`, accountID, id, active)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// GetWASale reads one of the account's sales.
func GetWASale(ctx context.Context, pool *pgxpool.Pool, accountID, id string) (WASale, error) {
	return scanWASale(pool.QueryRow(ctx, waSaleSelect+`WHERE s.account_id = $1 AND s.id = $2`, accountID, id))
}

// WASaleByCode finds the sale of a link.
func WASaleByCode(ctx context.Context, pool *pgxpool.Pool, code string) (WASale, error) {
	return scanWASale(pool.QueryRow(ctx, waSaleSelect+`WHERE s.code = $1`, code))
}

// ListWASales lists the account's sales, open ones first.
func ListWASales(ctx context.Context, pool *pgxpool.Pool, accountID string) ([]WASale, error) {
	rows, err := pool.Query(ctx, waSaleSelect+`WHERE s.account_id = $1 ORDER BY s.active DESC, s.created_at DESC LIMIT 200`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WASale{}
	for rows.Next() {
		s, err := scanWASale(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// LogWASalePost counts a sale's post against the plan.
func LogWASalePost(ctx context.Context, pool *pgxpool.Pool, id, accountID, saleID, postID string) error {
	_, err := pool.Exec(ctx, `INSERT INTO wa_sale_posts (id, account_id, sale_id, post_id) VALUES ($1, $2, $3, $4)`, id, accountID, saleID, postID)
	return err
}

// WAOrder is a buyer's order, from the first message on.
type WAOrder struct {
	ID, AccountID, SaleID, Code   string
	Biz, Phone, BuyerName, Source string
	Status                        string
	Menu, State                   json.RawMessage
	Total                         float64
	ERPOrderID                    int
	ERPOrderName                  string
	ERPTotal                      float64
	ERPError                      string
	CreatedAt, UpdatedAt          time.Time
	ConfirmedAt                   *time.Time
}

const waOrderCols = `id::text, account_id::text, sale_id::text, code, business_phone_id, phone, buyer_name, source, status, menu, state,
	total::float8, erp_order_id, erp_order_name, erp_total::float8, erp_error, created_at, updated_at, confirmed_at`

func scanWAOrder(row pgx.Row) (WAOrder, error) {
	var o WAOrder
	err := row.Scan(&o.ID, &o.AccountID, &o.SaleID, &o.Code, &o.Biz, &o.Phone, &o.BuyerName, &o.Source, &o.Status, &o.Menu, &o.State,
		&o.Total, &o.ERPOrderID, &o.ERPOrderName, &o.ERPTotal, &o.ERPError, &o.CreatedAt, &o.UpdatedAt, &o.ConfirmedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrNotFound
	}
	return o, err
}

func scanWAOrders(rows pgx.Rows, err error) ([]WAOrder, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WAOrder{}
	for rows.Next() {
		o, err := scanWAOrder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// WAOrderIdle: an order nobody touched for this long is given up.
const WAOrderIdle = 3 * time.Hour

// OpenWAOrder starts an order; the buyer's previous unfinished one on the
// same number is given up. repeated: this message (Meta repeats webhooks)
// already started or moved the open one.
func OpenWAOrder(ctx context.Context, pool *pgxpool.Pool, o WAOrder, messageID string) (repeated bool, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	// One at a time per buyer: two webhooks may arrive together.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "wa_orders:"+o.Biz+":"+o.Phone); err != nil {
		return false, err
	}
	if messageID != "" {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wa_orders WHERE business_phone_id = $1 AND phone = $2
			AND created_at > now() - interval '7 days' AND state->'seen' ? $3)`, o.Biz, o.Phone, messageID).Scan(&repeated); err != nil || repeated {
			return repeated, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE wa_orders SET status = 'abandonado', updated_at = now()
		WHERE business_phone_id = $1 AND phone = $2 AND status = 'abierto'`, o.Biz, o.Phone); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO wa_orders (id, account_id, sale_id, code, business_phone_id, phone, buyer_name, source, menu, state)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		o.ID, o.AccountID, o.SaleID, o.Code, o.Biz, o.Phone, o.BuyerName, o.Source, o.Menu, o.State); err != nil {
		return false, err
	}
	return false, tx.Commit(ctx)
}

// StepWAOrder runs fn on the buyer's open order, locked, and saves what it
// leaves (state, status, total). ErrNotFound when there's none.
func StepWAOrder(ctx context.Context, pool *pgxpool.Pool, biz, phone string, fn func(o *WAOrder) error) (WAOrder, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return WAOrder{}, err
	}
	defer tx.Rollback(ctx)
	o, err := scanWAOrder(tx.QueryRow(ctx, `SELECT `+waOrderCols+` FROM wa_orders WHERE business_phone_id = $1 AND phone = $2
		AND status = 'abierto' AND updated_at > $3 FOR UPDATE`, biz, phone, time.Now().Add(-WAOrderIdle)))
	if err != nil {
		return o, err
	}
	if err := fn(&o); err != nil {
		return o, err
	}
	if _, err := tx.Exec(ctx, `UPDATE wa_orders SET state = $2, status = $3, total = $4, updated_at = now(),
		confirmed_at = CASE WHEN $3 = 'confirmado' THEN now() ELSE confirmed_at END WHERE id = $1`, o.ID, o.State, o.Status, o.Total); err != nil {
		return o, err
	}
	return o, tx.Commit(ctx)
}

// GetWAOrder reads one of the account's orders.
func GetWAOrder(ctx context.Context, pool *pgxpool.Pool, accountID, id string) (WAOrder, error) {
	return scanWAOrder(pool.QueryRow(ctx, `SELECT `+waOrderCols+` FROM wa_orders WHERE account_id = $1 AND id = $2`, accountID, id))
}

// ListWAOrders lists the account's confirmed orders, newest first.
func ListWAOrders(ctx context.Context, pool *pgxpool.Pool, accountID string) ([]WAOrder, error) {
	return scanWAOrders(pool.Query(ctx, `SELECT `+waOrderCols+` FROM wa_orders WHERE account_id = $1 AND confirmed_at IS NOT NULL
		ORDER BY confirmed_at DESC LIMIT 200`, accountID))
}

// SetWAOrderStatus moves a confirmed order from one status to another.
func SetWAOrderStatus(ctx context.Context, pool *pgxpool.Pool, id, from, to string) (bool, error) {
	tag, err := pool.Exec(ctx, `UPDATE wa_orders SET status = $3, updated_at = now() WHERE id = $1 AND status = $2 AND confirmed_at IS NOT NULL`, id, from, to)
	return err == nil && tag.RowsAffected() == 1, err
}

// ClaimWAOrderForERP takes the turn to create an order in the ERP; false
// when it's there or someone else is at it (a try that failed left its
// error; one that got cut frees the turn after 15 minutes).
func ClaimWAOrderForERP(ctx context.Context, pool *pgxpool.Pool, id string) (WAOrder, bool, error) {
	o, err := scanWAOrder(pool.QueryRow(ctx, `UPDATE wa_orders SET erp_try_at = now(), erp_tries = erp_tries + 1, erp_error = ''
		WHERE id = $1 AND erp_order_id = 0 AND confirmed_at IS NOT NULL AND status <> 'cancelado'
		  AND (erp_try_at IS NULL OR erp_error <> '' OR erp_try_at < now() - interval '15 minutes')
		RETURNING `+waOrderCols, id))
	if errors.Is(err, ErrNotFound) {
		return o, false, nil
	}
	return o, err == nil, err
}

// SetWAOrderERP records the result of creating the order in the ERP.
func SetWAOrderERP(ctx context.Context, pool *pgxpool.Pool, id string, erpID int, name string, total float64, problem string) error {
	_, err := pool.Exec(ctx, `UPDATE wa_orders SET erp_order_id = $2, erp_order_name = $3, erp_total = $4, erp_error = $5 WHERE id = $1`,
		id, erpID, name, total, problem)
	return err
}

// WAOrdersForERP are the confirmed orders the ERP doesn't have yet, whose
// next try is due (it waits longer each time, up to an hour).
func WAOrdersForERP(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT id::text FROM wa_orders WHERE erp_order_id = 0 AND confirmed_at IS NOT NULL AND status <> 'cancelado'
		AND confirmed_at > now() - interval '7 days'
		AND (erp_try_at IS NULL OR erp_try_at < now() - LEAST(erp_tries, 30) * interval '2 minutes') ORDER BY confirmed_at LIMIT 50`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CleanWAOrders gives up idle orders and forgets, after 30 days, the ones
// never confirmed (they hold a phone and maybe an address).
func CleanWAOrders(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `UPDATE wa_orders SET status = 'abandonado', updated_at = now() WHERE status = 'abierto' AND updated_at < $1`,
		time.Now().Add(-WAOrderIdle)); err != nil {
		return err
	}
	_, err := pool.Exec(ctx, `DELETE FROM wa_orders WHERE confirmed_at IS NULL AND status <> 'abierto' AND updated_at < now() - interval '30 days'`)
	return err
}
