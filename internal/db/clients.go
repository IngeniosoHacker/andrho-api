package db

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// AndRho's customers, for the staff-only "Clientes AndRho" view
// (GET /admin/accounts, GET /admin/accounts/:site_id).

// ClientRow is one account in the list.
type ClientRow struct {
	SiteID        string     `json:"site_id"`
	CompanyName   string     `json:"company_name"`
	Email         string     `json:"email"`
	OwnerName     string     `json:"owner_name"`
	Phone         string     `json:"phone"`
	Plan          string     `json:"plan"`
	BusinessType  string     `json:"business_type"`
	Total         int        `json:"total"`       // al mes, before any discount
	SetupTotal    int        `json:"setup_total"` // once
	BillingStatus string     `json:"billing_status"`
	DiscountCode  string     `json:"discount_code"`
	Users         int        `json:"users"`
	JobsOpen      int        `json:"jobs_open"` // provisioning jobs not done yet
	CreatedAt     time.Time  `json:"created_at"`
	LastSeenAt    *time.Time `json:"last_seen_at"` // last token refresh
}

// ClientFilter narrows the list.
type ClientFilter struct {
	Query  string // company, email or site id
	Plan   string
	Status string // billing_status, or "none" for accounts without a purchase
	Limit  int
	Offset int
}

// ListClients returns accounts, newest first, and how many match.
func ListClients(ctx context.Context, pool *pgxpool.Pool, f ClientFilter) ([]ClientRow, int, error) {
	where := []string{"true"}
	args := []any{}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		p := arg("%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%")
		where = append(where, fmt.Sprintf("(a.company_name ILIKE %[1]s OR a.email ILIKE %[1]s OR a.site_id ILIKE %[1]s)", p))
	}
	if f.Plan != "" {
		where = append(where, "a.plan = "+arg(f.Plan))
	}
	switch f.Status {
	case "":
	case "none":
		where = append(where, "p.account_id IS NULL")
	default:
		where = append(where, "p.billing_status = "+arg(f.Status))
	}
	from := ` FROM accounts a
	  LEFT JOIN account_plan p ON p.account_id = a.id
	  LEFT JOIN account_setup s ON s.account_id = a.id
	  LEFT JOIN discount_redemptions r ON r.account_id = a.id
	  WHERE ` + strings.Join(where, " AND ")

	var total int
	if err := pool.QueryRow(ctx, `SELECT count(*)`+from, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("db: count clients: %w", err)
	}
	limit, offset := arg(f.Limit), arg(f.Offset)
	rows, err := pool.Query(ctx, `SELECT a.site_id, a.company_name, a.email,
	    COALESCE((SELECT display_name FROM users WHERE account_id = a.id AND role = 'owner' ORDER BY created_at LIMIT 1), ''),
	    COALESCE(s.phone, ''), a.plan, a.business_type, COALESCE(p.total, 0), COALESCE(p.setup_total, 0),
	    COALESCE(p.billing_status, ''), COALESCE(r.code, ''),
	    (SELECT count(*) FROM users WHERE account_id = a.id),
	    (SELECT count(*) FROM provisioning_jobs WHERE account_id = a.id AND status <> 'listo'),
	    a.created_at,
	    (SELECT max(created_at) FROM refresh_tokens WHERE account_id = a.id)`+
		from+` ORDER BY a.created_at DESC LIMIT `+limit+` OFFSET `+offset, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("db: list clients: %w", err)
	}
	defer rows.Close()
	out := []ClientRow{}
	for rows.Next() {
		var c ClientRow
		if err := rows.Scan(&c.SiteID, &c.CompanyName, &c.Email, &c.OwnerName, &c.Phone, &c.Plan, &c.BusinessType,
			&c.Total, &c.SetupTotal, &c.BillingStatus, &c.DiscountCode, &c.Users, &c.JobsOpen, &c.CreatedAt, &c.LastSeenAt); err != nil {
			return nil, 0, err
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}

// ClientConnections says what the account has connected, without secrets.
type ClientConnections struct {
	ERP       string `json:"erp"`       // the Odoo URL, "" if none
	MetaPage  string `json:"meta_page"` // the selected Facebook Page's name
	Instagram bool   `json:"instagram"` // that Page has an Instagram account
	WhatsApp  string `json:"whatsapp"`  // its own number, "" if none or disconnected
}

// GetClientConnections reads the account's ERP, Facebook Page and WhatsApp.
func GetClientConnections(ctx context.Context, pool *pgxpool.Pool, accountID string) (ClientConnections, error) {
	var c ClientConnections
	err := pool.QueryRow(ctx, `SELECT
	    COALESCE((SELECT url FROM odoo_connections WHERE account_id = $1), ''),
	    COALESCE((SELECT name FROM meta_pages WHERE account_id = $1 AND selected LIMIT 1), ''),
	    COALESCE((SELECT ig_user_id <> '' FROM meta_pages WHERE account_id = $1 AND selected LIMIT 1), false),
	    COALESCE((SELECT display_phone_number FROM whatsapp_accounts WHERE account_id = $1 AND disconnected_at IS NULL
	              ORDER BY connected_at DESC LIMIT 1), '')`, accountID,
	).Scan(&c.ERP, &c.MetaPage, &c.Instagram, &c.WhatsApp)
	if err != nil {
		return c, fmt.Errorf("db: client connections: %w", err)
	}
	return c, nil
}
