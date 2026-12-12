package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MetaLink is a "Conectar Meta" link (meta_connect_links).
type MetaLink struct {
	ID, AccountID string
	Products      []string
	Via           string
	CreatedBy     string
	ExpiresAt     time.Time
	OpenedAt      *time.Time
	UsedAt        *time.Time
	RevokedAt     *time.Time
}

// Status: valid, used, expired or revoked.
func (l MetaLink) Status(now time.Time) string {
	switch {
	case l.UsedAt != nil:
		return "used"
	case l.RevokedAt != nil:
		return "revoked"
	case now.After(l.ExpiresAt):
		return "expired"
	}
	return "valid"
}

// CreateMetaLink stores a new link and revokes the account's other unused
// ones: only the newest link works.
func CreateMetaLink(ctx context.Context, pool *pgxpool.Pool, l MetaLink, tokenHash []byte) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE meta_connect_links SET revoked_at = now()
		WHERE account_id = $1 AND used_at IS NULL AND revoked_at IS NULL`, l.AccountID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO meta_connect_links (id, account_id, token_hash, products, via, created_by, expires_at)
		 VALUES ($1, $2, $3, $4, $5, NULLIF($6, '')::uuid, $7)`,
		l.ID, l.AccountID, tokenHash, l.Products, l.Via, l.CreatedBy, l.ExpiresAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const metaLinkCols = `id, account_id, products, via, COALESCE(created_by::text, ''), expires_at, opened_at, used_at, revoked_at`

func scanMetaLink(row pgx.Row) (MetaLink, error) {
	var l MetaLink
	err := row.Scan(&l.ID, &l.AccountID, &l.Products, &l.Via, &l.CreatedBy, &l.ExpiresAt, &l.OpenedAt, &l.UsedAt, &l.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

func GetMetaLinkByHash(ctx context.Context, pool *pgxpool.Pool, tokenHash []byte) (MetaLink, error) {
	return scanMetaLink(pool.QueryRow(ctx, `SELECT `+metaLinkCols+` FROM meta_connect_links WHERE token_hash = $1`, tokenHash))
}

func GetMetaLink(ctx context.Context, pool *pgxpool.Pool, id string) (MetaLink, error) {
	return scanMetaLink(pool.QueryRow(ctx, `SELECT `+metaLinkCols+` FROM meta_connect_links WHERE id = $1`, id))
}

// MarkMetaLinkOpened records the first time the link was opened; it
// reports whether this was it.
func MarkMetaLinkOpened(ctx context.Context, pool *pgxpool.Pool, id string) (bool, error) {
	tag, err := pool.Exec(ctx, `UPDATE meta_connect_links SET opened_at = now() WHERE id = $1 AND opened_at IS NULL`, id)
	return tag.RowsAffected() == 1, err
}

// UseMetaLink consumes the link for accountID: only once, only while valid.
func UseMetaLink(ctx context.Context, pool *pgxpool.Pool, id, accountID string) (MetaLink, error) {
	return scanMetaLink(pool.QueryRow(ctx,
		`UPDATE meta_connect_links SET used_at = now()
		 WHERE id = $1 AND account_id = $2 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > now()
		 RETURNING `+metaLinkCols, id, accountID))
}

// ReleaseMetaLink makes a link usable again when the login it started
// failed (Meta error, no Pages): the owner retries with the same link.
func ReleaseMetaLink(ctx context.Context, pool *pgxpool.Pool, id string) error {
	_, err := pool.Exec(ctx, `UPDATE meta_connect_links SET used_at = NULL WHERE id = $1`, id)
	return err
}

// LatestMetaLink is the account's newest link (for the panel).
func LatestMetaLink(ctx context.Context, pool *pgxpool.Pool, accountID string) (MetaLink, error) {
	return scanMetaLink(pool.QueryRow(ctx, `SELECT `+metaLinkCols+` FROM meta_connect_links WHERE account_id = $1 ORDER BY created_at DESC LIMIT 1`, accountID))
}

// RevokeMetaLinks invalidates the account's unused links.
func RevokeMetaLinks(ctx context.Context, pool *pgxpool.Pool, accountID string) error {
	_, err := pool.Exec(ctx, `UPDATE meta_connect_links SET revoked_at = now() WHERE account_id = $1 AND used_at IS NULL AND revoked_at IS NULL`, accountID)
	return err
}
