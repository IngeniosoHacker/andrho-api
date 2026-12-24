// Command andrho-api is the accounts/auth backend for the AndRho ecosystem.
// See README.md for the full API contract.
package main

import (
	"context"
	"log"
	"time"

	"github.com/google/uuid"

	"github.com/IngeniosoHacker/andrho-api/internal/config"
	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/handlers"
	"github.com/IngeniosoHacker/andrho-api/internal/redisclient"
	"github.com/IngeniosoHacker/andrho-api/internal/router"
	"github.com/IngeniosoHacker/andrho-api/internal/trackerdb"
)

func main() {
	ctx := context.Background()
	cfg := config.Load()

	if cfg.JWTSecret == "" {
		log.Fatal("main: JWT_SECRET is required")
	}

	accountsPool, err := db.New(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("main: connect accounts db: %v", err)
	}
	defer accountsPool.Close()

	if err := db.Migrate(ctx, accountsPool); err != nil {
		log.Fatalf("main: migrate accounts db: %v", err)
	}

	// One-time-per-account backfill: every account created before the
	// multi-user/roles migration gets an 'owner' user row generated from its
	// legacy email/password_hash. Idempotent, safe on every boot (see
	// db.BackfillOwnerUsers).
	if n, err := db.BackfillOwnerUsers(ctx, accountsPool, uuid.NewString); err != nil {
		log.Fatalf("main: backfill owner users: %v", err)
	} else if n > 0 {
		log.Printf("main: backfilled %d owner user(s) for pre-existing accounts", n)
	}

	trackerPool, err := trackerdb.New(ctx, cfg.TrackerDatabaseURL)
	if err != nil {
		log.Fatalf("main: connect tracker db: %v", err)
	}
	defer trackerPool.Close()

	redisClient, err := redisclient.New(ctx, cfg.RedisURL)
	if err != nil {
		log.Fatalf("main: connect redis: %v", err)
	}
	defer redisClient.Close()

	h, err := handlers.New(accountsPool, trackerPool, redisClient, cfg)
	if err != nil {
		log.Fatalf("main: %v", err)
	}

	// AndRho's own team (staff table) from ANDRHO_CREATORS / ANDRHO_ADMINS.
	// Admins last: someone in both lists is an admin (admins pass every
	// creator check anyway).
	for _, s := range []struct {
		role   string
		emails []string
	}{{"creator", cfg.StaffCreators}, {"admin", cfg.StaffAdmins}} {
		if _, err := db.SyncStaff(ctx, accountsPool, s.role, s.emails); err != nil {
			log.Printf("main: sync staff: %v", err)
		}
	}

	// Provisioning that waits for the VPS (or failed) is retried in the
	// background once VPS_* is configured.
	// Unpaid purchases at today's catalog prices (a no-op once they are).
	go h.RepriceUnpaidPlans(ctx)
	go h.Provision.RetryLoop(ctx, 10*time.Minute, h.ProvisionAccount)
	// Venta en vivo: lives on air are read again after a restart, and
	// unanswered confirmations pass to the next commenter.
	go h.LiveLoop(ctx)
	go h.SocialLoop(ctx)
	go h.WAOrderLoop(ctx)
	// Each store's own WhatsApp: name, quality, payment and templates
	// (only with WHATSAPP_EMBEDDED_SIGNUP_ENABLED).
	go h.WhatsAppCheckLoop(ctx)
	// Client sites: create each site-<account_id> service in Railway's
	// Clients project and mark it live once deployed (internal/provision/sites.go).
	go h.Provision.SiteLoop(ctx, time.Minute, h.ProvisionAccount)
	if !h.Provision.VPS.Enabled() {
		log.Println("main: VPS_HOST is not set, ERP/WhatsApp provisioning will wait for it")
	}

	r := router.New(h)

	addr := ":" + cfg.Port
	log.Printf("main: andrho-api listening on %s", addr)
	if err := r.Run(addr); err != nil {
		log.Fatalf("main: server error: %v", err)
	}
}
