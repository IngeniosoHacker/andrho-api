package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MetaAccount is the business's Meta login and catalog (meta_accounts).
type MetaAccount struct {
	AccountID  string
	UserToken  []byte // sealed
	BusinessID string
	CatalogID  string
}

// SaveMetaUserToken stores (or refreshes) the business's sealed user token.
// fbUserID is who logged in; when a different Facebook user reconnects,
// the business and catalog of the previous login are forgotten (the new
// token may not manage them) and found again on the next catalog sync.
func SaveMetaUserToken(ctx context.Context, pool *pgxpool.Pool, accountID string, sealed []byte, connectedBy, fbUserID string) error {
	_, err := pool.Exec(ctx,
		`INSERT INTO meta_accounts (account_id, user_token, connected_by, fb_user_id) VALUES ($1, $2, NULLIF($3, '')::uuid, $4)
		 ON CONFLICT (account_id) DO UPDATE SET user_token = $2, connected_by = NULLIF($3, '')::uuid, updated_at = now(),
		   business_id = CASE WHEN meta_accounts.fb_user_id <> '' AND $4 <> '' AND meta_accounts.fb_user_id <> $4 THEN '' ELSE meta_accounts.business_id END,
		   catalog_id  = CASE WHEN meta_accounts.fb_user_id <> '' AND $4 <> '' AND meta_accounts.fb_user_id <> $4 THEN '' ELSE meta_accounts.catalog_id END,
		   fb_user_id  = CASE WHEN $4 <> '' THEN $4 ELSE meta_accounts.fb_user_id END`,
		accountID, sealed, connectedBy, fbUserID)
	return err
}

// GetMetaAccount returns ErrNotFound when the business never connected.
func GetMetaAccount(ctx context.Context, pool *pgxpool.Pool, accountID string) (MetaAccount, error) {
	m := MetaAccount{AccountID: accountID}
	err := pool.QueryRow(ctx, `SELECT user_token, business_id, catalog_id FROM meta_accounts WHERE account_id = $1`, accountID).
		Scan(&m.UserToken, &m.BusinessID, &m.CatalogID)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// SetMetaCatalog remembers the business and catalog AndRho syncs to.
func SetMetaCatalog(ctx context.Context, pool *pgxpool.Pool, accountID, businessID, catalogID string) error {
	_, err := pool.Exec(ctx, `UPDATE meta_accounts SET business_id = $2, catalog_id = $3, updated_at = now() WHERE account_id = $1`,
		accountID, businessID, catalogID)
	return err
}

// ScheduledPost is an Instagram post waiting for its time.
type ScheduledPost struct {
	ID                      int64
	AccountID, PageID, IGID string
	Caption                 string
	ProductIDs              []int32
	PublishAt               time.Time
	OdooPostID              int
}

func QueueScheduledPost(ctx context.Context, pool *pgxpool.Pool, p ScheduledPost) (int64, error) {
	var id int64
	err := pool.QueryRow(ctx,
		`INSERT INTO meta_scheduled_posts (account_id, page_id, ig_user_id, caption, product_ids, publish_at, odoo_post_id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		p.AccountID, p.PageID, p.IGID, p.Caption, p.ProductIDs, p.PublishAt, p.OdooPostID).Scan(&id)
	return id, err
}

// ClaimDueScheduledPosts marks due posts as taken ('publishing') and
// returns them, so two instances never publish the same one.
func ClaimDueScheduledPosts(ctx context.Context, pool *pgxpool.Pool, now time.Time, limit int) ([]ScheduledPost, error) {
	rows, err := pool.Query(ctx,
		`UPDATE meta_scheduled_posts SET status = 'publishing', claimed_at = now()
		 WHERE id IN (SELECT id FROM meta_scheduled_posts WHERE status = 'pending' AND publish_at <= $1
		              ORDER BY publish_at LIMIT $2 FOR UPDATE SKIP LOCKED)
		 RETURNING id, account_id, page_id, ig_user_id, caption, product_ids, publish_at, odoo_post_id`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScheduledPost{}
	for rows.Next() {
		var p ScheduledPost
		if err := rows.Scan(&p.ID, &p.AccountID, &p.PageID, &p.IGID, &p.Caption, &p.ProductIDs, &p.PublishAt, &p.OdooPostID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ReleaseScheduledPost puts a claimed post that wasn't started back in
// the queue (the loop is shutting down).
func ReleaseScheduledPost(ctx context.Context, pool *pgxpool.Pool, id int64) error {
	_, err := pool.Exec(ctx, `UPDATE meta_scheduled_posts SET status = 'pending', claimed_at = NULL WHERE id = $1 AND status = 'publishing'`, id)
	return err
}

// FailStuckScheduledPosts marks failed the posts left 'publishing' for
// longer than `after` (the instance died mid-publish) and returns them.
// Not retried: Instagram may already have the post.
func FailStuckScheduledPosts(ctx context.Context, pool *pgxpool.Pool, after time.Duration) ([]ScheduledPost, error) {
	rows, err := pool.Query(ctx,
		`UPDATE meta_scheduled_posts SET status = 'failed', error = 'Se interrumpió al publicar'
		 WHERE status = 'publishing' AND (claimed_at IS NULL OR claimed_at < now() - make_interval(secs => $1))
		 RETURNING id, account_id, page_id, ig_user_id, caption, product_ids, publish_at, odoo_post_id`, after.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScheduledPost{}
	for rows.Next() {
		var p ScheduledPost
		if err := rows.Scan(&p.ID, &p.AccountID, &p.PageID, &p.IGID, &p.Caption, &p.ProductIDs, &p.PublishAt, &p.OdooPostID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func FinishScheduledPost(ctx context.Context, pool *pgxpool.Pool, id int64, status, errText string) error {
	_, err := pool.Exec(ctx, `UPDATE meta_scheduled_posts SET status = $2, error = $3 WHERE id = $1`, id, status, errText)
	return err
}

// CountSocialPostsThisMonth counts the "publícalo" suggestions accepted this
// month (a failed one goes back to sugerida and doesn't count). except is
// the suggestion being accepted right now (already aceptada_en_proceso when
// the quota is checked), which must not count against itself; "" = none.
func CountSocialPostsThisMonth(ctx context.Context, pool *pgxpool.Pool, accountID, except string) (int, error) {
	var n int
	err := pool.QueryRow(ctx,
		`SELECT (SELECT COUNT(*) FROM suggestions
		 WHERE account_id = $1 AND action->>'type' = 'meta_post' AND id::text <> $2
		   AND status IN ('aceptada_en_proceso', 'terminada') AND updated_at >= date_trunc('month', now()))
		 + (SELECT COUNT(*) FROM wa_sale_posts WHERE account_id = $1 AND created_at >= date_trunc('month', now()))`, accountID, except).Scan(&n)
	return n, err
}

// DeleteMetaAccount forgets the business's Meta login (Meta's data deletion
// and deauthorize callbacks).
func DeleteMetaAccount(ctx context.Context, pool *pgxpool.Pool, accountID string) error {
	_, err := pool.Exec(ctx, `DELETE FROM meta_accounts WHERE account_id = $1`, accountID)
	return err
}
