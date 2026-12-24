# andrho-api

Accounts / authentication backend for the AndRho ecosystem. It owns account
signup, login, and JWT issuance, and registers each new account's `site_id`
with the shared **WebTracker** Postgres database so analytics ingestion
recognizes the site immediately.

`andrho-tracker-dashboard` verifies the access tokens this service issues
(same `JWT_SECRET`, HS256) and uses the `site_id` claim to authorize access to
`/api/sites/:siteId/*`. See [JWT contract](#jwt-contract) below — it must stay
stable for that integration to keep working.

## Stack

- Go 1.27, [Gin](https://github.com/gin-gonic/gin)
- PostgreSQL via [pgx/v5 pgxpool](https://github.com/jackc/pgx) — **two** separate pools:
  - `DATABASE_URL`: this service's own `accounts` / `refresh_tokens` tables.
  - `TRACKER_DATABASE_URL`: WebTracker's database, touched only to upsert into its `sites` table.
- Redis via [go-redis/v9](https://github.com/redis/go-redis), used for login rate-limiting.
- JWT via [golang-jwt/jwt/v5](https://github.com/golang-jwt/jwt).
- bcrypt via `golang.org/x/crypto/bcrypt`.

## Running locally

```bash
cp .env.example .env
# fill in DATABASE_URL, TRACKER_DATABASE_URL, REDIS_URL, JWT_SECRET

# Postgres + Redis, e.g. via Docker:
docker run -d --name andrho-api-pg -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=andrho_api -p 5432:5432 postgres:16
docker run -d --name andrho-api-redis -p 6379:6379 redis:7
# and a second database for the tracker's `sites` table (or point
# TRACKER_DATABASE_URL at your real WebTracker Postgres instance):
docker exec -it andrho-api-pg psql -U postgres -c "CREATE DATABASE tracker_test;"
docker exec -i andrho-api-pg psql -U postgres -d tracker_test < ../WebTracker/src/db/schema.sql

go run .
```

The `accounts` schema (`internal/db/schema.sql`) is applied automatically on
boot — `CREATE TABLE IF NOT EXISTS` throughout, safe to run on every start.
This service never writes DDL to the tracker database; it assumes WebTracker
already owns and migrates its own schema.

## Environment variables

| Variable                  | Default | Notes                                                                 |
|----------------------------|---------|------------------------------------------------------------------------|
| `PORT`                     | `8080`  | HTTP port.                                                             |
| `DATABASE_URL`              | —       | Postgres connection string for this service's own tables.             |
| `TRACKER_DATABASE_URL`      | —       | Postgres connection string for WebTracker's database (`sites` table only). |
| `REDIS_URL`                 | —       | Used for login rate-limiting.                                         |
| `JWT_SECRET`                | —       | HS256 signing secret. **Required** — the process refuses to start without it. Must match `andrho-tracker-dashboard`. |
| `JWT_ACCESS_TTL_MINUTES`    | `30`    | Access token lifetime.                                                |
| `JWT_REFRESH_TTL_DAYS`      | `30`    | Refresh token lifetime.                                               |
| `ALLOWED_ORIGINS`           | `*`     | CSV of allowed CORS origins for `/auth/*`. `*` or unset allows every origin (dev default — **restrict this to `andrho-tracker-dashboard`'s real domain in production**). |
| `GITHUB_REPOS`              | the 3 AndRho repos | CSV of `owner/name` repos merged by `GET /progress`. |
| `GITHUB_TOKEN`              | —       | Optional GitHub token for `GET /progress` (lifts the 60/hour anonymous limit). |
| `ANTHROPIC_API_KEY`         | —       | Optional. Enables Claude (`internal/ai`): the signup's description reading and suggestion, the dashboard's insights, and later the AndRho panel. Without it, rule-based fallbacks. |
| `ANTHROPIC_MODEL`           | `claude-sonnet-5-5` | Model for those calls. |
| `RSCRIPT_BIN`, `R_SCRIPTS_DIR` | `Rscript`, `stats` | Only for development: a local R used when `VPS_HOST` is unset. In production the Web section's R analyses run on the VPS (see below). |
| `VPS_HOST`, `VPS_PORT`, `VPS_USER`, `VPS_SSH_KEY`, `VPS_HOST_KEY`, `VPS_SCRIPTS_DIR` | — | The remote VPS where provisioning scripts run over SSH (see `../VPS/README.md`). Without `VPS_HOST`, ERP and WhatsApp provisioning wait for it. |
| `ODOO_ALLOW_PRIVATE`        | — | `true` lets `POST /account/erp` reach private addresses (development only). |
| `ODOO_DB_MODE`              | `shared` | `shared`, `dedicated` or `mixed` (dedicated for Galaxy). |
| `DASHBOARD_URL`             | — | The dashboard's address (e.g. `https://dev.andrho.com/dashboard/`). Each provisioned ERP sends people back there: its login page, logout and "Volver a AndRho". |
| `SECRETS_KEY`               | `JWT_SECRET` | Encrypts stored credentials (Odoo). Set once and keep. |
| `ANDRHO_ADMINS`             | — | CSV of emails: AndRho staff admins (internal metrics). |
| `ANDRHO_CREATORS`           | `test@andrho.dev` | CSV of emails: Creators (build customer sites). |
| `SITE_HOST_PATTERN`         | `{id}.web.andrho.com` | A client site's host; `{id}` is its subdomain. |
| `SITE_WILDCARD`             | `true` | One wildcard (`*.web.andrho.com` on sites-router) covers every site. `false` turns on the per-host Railway domain + Porkbun DNS (only for a client's own domain). |
| `RAILWAY_API_TOKEN`         | — | Railway API token with access to the `Clients` project. |
| `RAILWAY_CLIENTS_PROJECT_ID`, `RAILWAY_CLIENTS_ENVIRONMENT_ID` | — | The `Clients` project and its `production` environment, where each `site-<account_id>` service is created. Without them sites stay `deploying` and `account_sites.domain_state` says what's missing. |
| `SITES_API_URL`             | — | andrho-api's public URL, given to each client's site service (`ANDRHO_API_URL` there). |
| `SITES_TEMPLATE_REPO`, `SITES_TEMPLATE_BRANCH`, `SITES_TEMPLATE_ROOT` | `IngeniosoHacker/andrho-tracker-dashboard`, `main`, `sites` | What each client's service is deployed from. |
| `RAILWAY_ROUTER_SERVICE_ID` | — | sites-router's id, only for `SITE_WILDCARD=false`, a client's own domain or `cmd/sites-wildcard`. Replaces `RAILWAY_SITES_SERVICE_ID` (still read as a fallback). |
| `PORKBUN_API_KEY`, `PORKBUN_SECRET_KEY`, `SITE_DNS_ZONE` | —, —, `andrho.com` | Optional: only for own domains (`SITE_WILDCARD=false`) and `cmd/sites-wildcard`. |
| `PAYMENTS_ENABLED`          | `false` | Checkout charges through a `PaymentProvider` (`internal/billing`). There is no real provider yet: accounts are created with `billing_status=pending_payment`, `payment_skipped=true`. |
| `RECURRENTE_SECRET_KEY`     | — | Recurrente's secret key (`sk_test_…` sandbox, `sk_live_…` real). Turns on card payments: Configuración → Tu pago (`/account/billing*`, `handlers/payments.go`). |
| `RECURRENTE_TEST_AMOUNT`    | — | Quetzales. Every checkout charges this instead of the real price (tests). Leave empty in production. |
| `RECURRENTE_WEBHOOK_SECRET` | — | `whsec_…` from Recurrente's webhook for `POST /webhooks/recurrente` (Svix). Without it the webhook answers 503 and payments are confirmed when the dashboard asks. |
| `PAY_BEFORE_PREPARE`        | — | `true`: every new account that has to pay keeps its ERP, site, WhatsApp and brand task in `esperando_pago` until its first payment. Without it only signups that send `pay_now` (the new signup) wait. Turn it on once every site shows the payment. |
| `META_APP_ID`, `META_APP_SECRET` | — | AndRho's Meta app (venta en vivo). Without both, sellers can organize lives and print cards, but can't connect Facebook. |
| `META_VERIFY_TOKEN`         | — | Any long random string; the same one goes in Meta's Webhooks setup for `/meta/webhook`. |
| `API_PUBLIC_URL`            | — | This API's public URL (`https://api.andrho.com`). Facebook Login returns to `<API_PUBLIC_URL>/meta/callback`. |
| `META_GRAPH_VERSION`        | `v27.0` | Graph API version. |
| `META_LOGIN_CONFIG_ID`      | — | The Facebook Login for Business configuration id (founder/meta-cuenta-oficial.md §5). Needed in production: the app uses Login for Business, which WhatsApp Embedded Signup also requires. Without it the dialog asks for the permissions by name (classic Login, development only). |
| `LIVE_CONFIRM_MINUTES`      | `15` | How long a buyer has to tap "Sí" before the item goes to the next person who commented it. |
| `WHATSAPP_ENABLED`          | `false` | Turns AndRho's own WhatsApp number on (`internal/whatsapp`). Off, nothing is sent or read. |
| `WHATSAPP_TOKEN`            | — | A System User's permanent token with `whatsapp_business_messaging` (founder/meta-cuenta-oficial.md §8). Secret. |
| `WHATSAPP_PHONE_NUMBER_ID`  | — | The phone number id of AndRho's number (today: Meta's Cloud API test number). |
| `WHATSAPP_BUSINESS_ACCOUNT_ID` | — | The WhatsApp Business Account id (templates). |
| `LIVE_WHATSAPP_TEST`        | `false` | Lets live sales use AndRho's number with buyers when the store has no number of its own: **test only**, and ignored with `APP_ENV=production`. |
| `APP_ENV`                   | — | `production` on Railway's production service. Turns `LIVE_WHATSAPP_TEST` off for good. |
| `WHATSAPP_EMBEDDED_SIGNUP_ENABLED` | `false` | Each store connects its own WhatsApp (Embedded Signup) and its buyers get its number and name. Needs `META_WA_ES_CONFIG_ID`, `META_APP_ID` and `META_APP_SECRET`. |
| `META_WA_ES_CONFIG_ID`      | — | The Facebook Login for Business configuration **of the WhatsApp Embedded Signup type** (not the Pages one, `META_LOGIN_CONFIG_ID`). |
| `WHATSAPP_TEMPLATE_LIVE_CONFIRM` | — | An approved template (`{{1}}` item, `{{2}}` price) to ask a buyer who prefers WhatsApp after the 24 h window. Empty: only inside the window. |
| `WHATSAPP_TEMPLATE_LANG`    | `es` | The template's language code. |

In development, a `.env` file is loaded automatically (via `godotenv`) if
present; its absence is not an error. In production (Railway), env vars are
injected directly by the platform.

## Deploying on Railway

Deploy this as a **new service in the same Railway project** where `WebTracker`
and `andrho-tracker-dashboard` already run (so it can reference their existing
Postgres/Redis plugins instead of provisioning new ones).

1. **New service** → deploy from the `andrho-api` repo (GitHub) or via `railway up`
   from this directory. `railway.json` already sets the build/start commands
   (`go build -o bin/andrho-api .` / `./bin/andrho-api`), Nixpacks will detect
   Go from `go.mod` automatically.

2. **Postgres — can you reuse the same instance as the tracker? Yes.** Two ways,
   pick based on how much isolation you want:
   - **Simplest (works with zero extra setup):** point `DATABASE_URL` at the
     *exact same* `${{Postgres.DATABASE_URL}}` reference already used by
     `andrho-tracker-dashboard`, and set `TRACKER_DATABASE_URL` to that same
     value too. `accounts`/`refresh_tokens` (this service) and
     `sites`/`sessions`/`pageviews`/... (WebTracker) are just different tables
     in the same database — no name collisions, each service's
     `CREATE TABLE IF NOT EXISTS` migration only touches its own tables. This
     is the cheapest option (one Postgres plugin total) and is fine at this
     stage.
   - **Cleaner (separate logical database, same instance/plugin, a bit more
     setup):** connect once with `psql` to the shared Postgres and run
     `CREATE DATABASE andrho_api;`, then build `DATABASE_URL` by hand from the
     plugin's own variables with the dbname swapped, e.g.
     `postgresql://${{Postgres.PGUSER}}:${{Postgres.PGPASSWORD}}@${{Postgres.PGHOST}}:${{Postgres.PGPORT}}/andrho_api`.
     `TRACKER_DATABASE_URL` stays as `${{Postgres.DATABASE_URL}}` (the
     original tracker database). Keeps the accounts schema fully isolated from
     analytics data — nicer long-term, not required to ship today.
   - Either way: **WebTracker must have deployed (and migrated) at least once
     before the first signup** — signup fails if the `sites` table doesn't
     exist yet in whatever database `TRACKER_DATABASE_URL` points at.

3. **Redis — can you reuse the same instance? Yes, safely.** This service only
   uses Redis for login rate-limiting, under keys prefixed `ratelimit:login:*`
   — that never collides with WebTracker's own keys (`queue:events`,
   `sessions:active`, `session:meta:*`). Just set
   `REDIS_URL=${{Redis.REDIS_URL}}` pointing at the same Redis plugin
   WebTracker uses. No new plugin needed.

4. **Env vars** to set on this service (Settings → Variables):
   ```
   DATABASE_URL=${{Postgres.DATABASE_URL}}          # or the andrho_api-specific URL, see above
   TRACKER_DATABASE_URL=${{Postgres.DATABASE_URL}}  # always the tracker's database
   REDIS_URL=${{Redis.REDIS_URL}}
   JWT_SECRET=<generate one, e.g. `openssl rand -base64 48`>
   ALLOWED_ORIGINS=https://<your andrho-tracker-dashboard public domain>
   ```
   Leave `PORT` unset — Railway injects its own and this service already reads
   `process.env.PORT` (`config` package) / binds to it.

5. **Generate a public domain** for this service (Settings → Networking →
   Generate Domain) — `andrho-tracker-dashboard`'s browser-side code
   (`VITE_ANDRHO_API_URL`) and server-side code (`ANDRHO_API_URL`) both need
   this URL.

6. **Copy the same `JWT_SECRET` value to `andrho-tracker-dashboard`'s service
   variables too.** Both services must sign/verify with the identical secret
   or every request to the dashboard will 401. This is the one variable that
   *must* match exactly across both services — everything else is independent.

## Endpoints

All endpoints are under `/auth`. Responses are JSON; errors are always
`{"error": "<message>"}` with an appropriate HTTP status.

### `POST /auth/signup`

```bash
curl -X POST http://localhost:8080/auth/signup \
  -H "Content-Type: application/json" \
  -d '{"email":"jane@acme.com","password":"supersecret123","company_name":"Acme Rocket Co"}'
```

```json
{
  "access_token": "...",
  "refresh_token": "...",
  "account": { "email": "jane@acme.com", "company_name": "Acme Rocket Co", "site_id": "acme-rocket-co" }
}
```

- `201` on success, `400` on validation failure (basic email format, password
  ≥ 8 chars, non-empty company_name), `409` if the email is already registered.
- `site_id` is derived by slugifying `company_name` (lowercase, non-alphanumeric
  runs collapsed to `-`, trimmed). If that slug is already taken, a random
  4-hex-char suffix is appended and retried (a few attempts) until a free id
  is found — e.g. `acme-rocket-co-7746`.
- The new `site_id` is also upserted into WebTracker's `sites` table
  (`name = company_name`), mirroring the `INSERT ... ON CONFLICT (id) DO
  NOTHING` pattern already used by `WebTracker/src/routes/collect.js`'s
  `siteIsAllowed`, so ingestion recognizes the site immediately.

### `POST /auth/login`

```bash
curl -X POST http://localhost:8080/auth/login \
  -H "Content-Type: application/json" \
  -d '{"email":"jane@acme.com","password":"supersecret123"}'
```

Same response shape as signup. `200` on success, `401` on bad credentials
(the message is intentionally generic — it never reveals whether the email
exists). `429` if the email+IP pair has exceeded 10 attempts in the last 15
minutes (a fixed-window counter in Redis).

### `POST /auth/refresh`

```bash
curl -X POST http://localhost:8080/auth/refresh \
  -H "Content-Type: application/json" \
  -d '{"refresh_token":"<refresh_token>"}'
```

```json
{ "access_token": "...", "refresh_token": "..." }
```

`200` with a **new** access token **and** a new refresh token — refresh
tokens are rotated on every use (see [Design decisions](#design-decisions)).
`401` if the token is unknown, already used/rotated away, or expired.

### `POST /auth/logout`

```bash
curl -X POST http://localhost:8080/auth/logout \
  -H "Content-Type: application/json" \
  -d '{"refresh_token":"<refresh_token>"}'
```

Deletes the refresh token's row. Always `200 {"ok": true}` — logout is
idempotent, so calling it twice (or with an already-invalid token) is not an
error.

### `GET /auth/me`

```bash
curl http://localhost:8080/auth/me -H "Authorization: Bearer <access_token>"
```

```json
{ "email": "jane@acme.com", "company_name": "Acme Rocket Co", "site_id": "acme-rocket-co" }
```

`200` on a valid, unexpired access token; `401` otherwise. Reads the account
fresh from the database (keyed by the JWT's `sub`) rather than trusting the
token's claims verbatim, so it reflects any changes made after the token was
issued.

### `POST /waitlist`

Public, rate-limited (5/hour per IP). Stores one completed run of andrho's
waiting-list survey (`waitlist.html`). The API matches the answers to a plan
(`internal/recommend`) and stores `recommended_plan` and `suggested_modules`
itself; the response carries them for the survey's last screen:

```json
{ "id": "…", "recommendation": { "plan": "crecer", "scores": {…}, "reasons": ["…"], "suggestedModules": ["analitica", "…"] } }
```

### `POST /waitlist/recommendation`

Public, rate-limited (120/hour per IP), stores nothing. Same body as
`POST /waitlist` (any subset of the answers); returns the `recommendation`
object above. The survey calls it before its plan question to put the
"Recomendado para ti" badge on the matching plan.

Matching (`internal/recommend`): the answers become a few signals (wants
growth, wants order/control, runs on paper, scattered data, company size,
breadth of areas…), each plan has a weight per signal, the highest weighted
sum wins (ties go to the broader plan) and the strongest signals become the
`reasons`. Tuned with the profiles in `recommend_test.go`.
Selling through a Facebook or Instagram page (`salesMethods` has `redes`
and `socialNetworks` has `facebook` or `instagram`) is its own signal
(`socialSelling`). In `/analyzer/suggest`, when affordability
(`internal/afford`) leaves such a business on a plan without the Social
capability, `socialFloor` (`handlers/analyzer.go`) recommends the first plan
that has it if the business can stretch to it (`p_stretch` ≥ 0.5); if not,
the plan stays and `afford_reason` says where Facebook and Instagram start.

### `GET /progress`

Public. AndRho's development progress for the landing: the repos in
`GITHUB_REPOS` merged into one payload (`totalCommits`, `commitsPerWeek`,
per-repo counts, combined `contributors`, and the 10 latest commits across
all repos in `recent`). Cached in Redis for 10 minutes; if GitHub fails, the
last good copy (kept 7 days) is served. Set `GITHUB_TOKEN` (no scopes needed)
to lift GitHub's 60 requests/hour anonymous limit.

### `POST /auth/register`

The signup with setup (rate-limited, 10/h per IP). Both signup paths, quick
and custom, end here:

```json
{ "email": "...", "password": "...", "company_name": "...", "display_name": "...",
  "setup": "rapida | personalizada",
  "plan": "base | plataforma | despegue | en_orbita | galaxy",
  "addons": [{ "feature_id": "sitio_web_basico", "qty": 1 }],
  "modules": ["inventario", "sitio_web", "whatsapp"],
  "answers": { "...survey answers, optional" }, "description": "optional",
  "phone": "+502 5555 5555",
  "brand": { "essence": "...", "help": false, "logo": "data:image/png;base64,..." },
  "provision": { "meta": "", "whatsapp": "", "web_page": null } }
```

It creates the account (its `site_id` is the **client id** every service is
named after) and the owner, stores the setup (`account_setup`, logo ≤ 1 MB,
PNG/JPG/WebP) and provisions the services (`internal/provision`).

Every account gets an ERP: Odoo with inventory (`stock`) as its base, plus
the Odoo apps its modules need (`analyzer.OdooModules`; the analysis shows
them per package as `odoo_modules`):

| AndRho module | Odoo modules |
| --- | --- |
| *(always)* | `stock` |
| `ventas` | `point_of_sale` |
| `vencimientos` | `product_expiry` |
| `compras` | `purchase` |
| `produccion` | `mrp` |
| `finanzas` | `account` |
| `rrhh` | `hr` |
| `logistica`, `rutas` | `stock_delivery` |
| `agenda`, `citas` | `calendar` |
| `clientes` | `crm` |

The other `provision` fields are optional: whatever is left empty is filled
from what matches it, the WhatsApp module takes `phone`, the website module
sets `web_page`. Each service becomes a job in `provisioning_jobs`, run in
the background:

| Job | What it does | Waits for |
| --- | --- | --- |
| `erp` | Odoo + PostgreSQL on the VPS (`VPS/odoo/provision-client.sh` over SSH, `ODOO_MODULES` = the list above, image built from `andrho_odoo`); the access is stored in `odoo_connections`, password encrypted with `SECRETS_KEY` | `VPS_*` (`esperando_vps`) |
| `whatsapp` | With `WHATSAPP_EMBEDDED_SIGNUP_ENABLED`: waits for the store to connect its number from the dashboard (`esperando_cliente`), then shows the connection's progress; at start-up, jobs left in `esperando_meta` move there. Without it: the client in AndRho's WhatsApp solution (`VPS/whatsapp/register-client.sh`) | the store (`esperando_cliente`), or the VPS then Meta (`esperando_meta`) |
| `website` | The client's site (its own Railway service, see **Websites**) and a website task for Creators (`creator_tasks`) with the brand brief, assigned by the matching. Only when the plan or the `sitio_web_basico` add-on includes a website; otherwise the site is recorded as `offered` and starts by itself when the plan changes (`PATCH /account/plan`) | Railway (background) |
| `meta` | Waits for the owner to connect the Page (`esperando_cliente`: the panel's "Conectar aquí" or a single-use link, see Conectar Meta); done (`listo`) when a Page is chosen. At start-up, jobs left in `esperando_meta` move to `esperando_cliente` | the owner |

While the `erp` job runs, the script's `PROGRESS <0-100> <text>` lines
update the job's `progress` and `detail`, so the dashboard shows how far the
ERP is. The ERP's administrator is the account's owner (their email and
name); the script also returns the SSO secret, stored sealed in
`odoo_connections.sso_secret`.

Jobs waiting for the VPS or failed are retried every 10 minutes (5 tries).
The modules can't exceed the plan's limit (1, 2, 3, 6, all). Before
provisioning, the **checkout** (`internal/billing`) prices the plan and its
add-ons from the catalog (`internal/plans`) and stores them in
`account_plan`; with `PAYMENTS_ENABLED=false` nothing is charged
(`billing_status=pending_payment`, `payment_skipped=true`). The response adds
`checkout` (`quote`, `billing_status`, `payment_skipped`) and `site` (when
it was only offered). `GET /admin/billing/skipped` lists the accounts that
skipped payment (`db.PaymentSkippedQuery`, also runnable in psql).
`POST /account/billing/checkout {"kind": "plan", "interval": "year"}` charges a
year at once (`plans.AnnualMonths` = 11 months; 12 with a discount code: the
code and the free month don't add up), as a Recurrente item with
`billing_interval: year`.

### Plans: `GET /plans`, `POST /plans/quote`

The catalog (`internal/plans`) is the single source of plans, prices,
limits, capabilities and add-ons. Since 2026-12-24 (`Propuesta_final.md`)
every plan has all the software (unlimited users, every ERP module, FEL,
Facebook e Instagram, venta en vivo, pedidos por WhatsApp, AndRho por
WhatsApp, personal en obra); plans differ in capacity. Prices include IVA:

| | base | despegue | en_orbita | galaxy |
|---|---|---|---|---|
| Q/mes | 249 | 499 | 899 | 1,799 |
| sucursales | 1 | 3 | 6 | 15 |
| pedidos digitales/mes | 50 | 300 | 1,000 | 3,000 |
| facturas FEL/mes | 100 | 250 | 500 | 1,000 |
| sugerencias · publicaciones · comandos/mes | 5 · 8 · 30 | 15 · 30 · 100 | 40 · 90 · 200 | 100 · 200 · 300 |

`plataforma` is accepted as an old id of `base` (and `galactico` of
`galaxy`); at start `RepriceUnpaidPlans` brings unpaid purchases to today's
prices (paid ones keep theirs). Gates read capabilities
(`plans.Effective(plan, addons)`), never a plan's name.

Add-ons, the same on every plan (`plans.Addons`, one entry each in
`addonList`): `sucursal_extra` Q149, `pedidos_extra` (100) Q99,
`comandos_extra` (100) Q25, `creator_task` Q399, `soporte_llamada` (1 h)
Q175, plus the website (`site.go`: Q1,500 / 2,500 / 4,000 once + Q199/mes).
The capacity ones (sucursales, pedidos) are capped: they never cost more
than the difference with the next plan (`quote.capped`, `capCredit`,
`upgradeIsCheaper` then recommends moving up). `plans.Overages` is the
overage list (FEL Q0.25, grace 10 % / 72 h) and `plans.AnnualMonths` (11)
the yearly payment; `GET /plans` returns `addons`, `overage` and
`annual_months`.

`POST /plans/quote` `{ "plan": "base", "addons": [{ "feature_id": "sucursal_extra", "qty": 1 }], "needs": ["logistica"] }`
returns `plan` (with `includes`), `next_plan`, `features` (the add-ons
offered, the analysis' needs first, each with `featureId`, `label`,
`detail`, `addon` {price, max_qty, capacity, unit}, `requires`) and `quote`
(`basePrice`, `addons`, `addonsTotal`, `total`, `annualTotal`, `nextPlan`,
`nextPlanPrice`, `upgradeIsCheaper`, `capped`, `capCredit`).

Creator tasks per month are `creator_task` add-ons (no plan includes them);
accepting a suggestion beyond that answers `402` with
`code: "creator_quota"`. The website build doesn't count.

Not metered yet: counting digital orders and FEL invoices per month and
charging the overage. The capacities and prices are in the catalog.

`GET /account/provisioning` returns the setup, the jobs and the Creators
tasks of the account; `GET /account/logo` the uploaded logo. `/auth/me` now
includes `staff_role` (`admin` | `creator`) for AndRho's own team, synced at
boot from `ANDRHO_ADMINS` / `ANDRHO_CREATORS`.

### The account's ERP: `POST /account/erp` and `GET /erp/*`

The dashboard's Inventario, Clientes, Prospectos, Sucursales and Resumen
read the account's Odoo over JSON-RPC (`internal/odoo`): the one provisioned
at signup, or one the business already had, connected with
`POST /account/erp {url, db, login, password}` (admin+; the login is tested
first, the password stored encrypted, the URL must be public unless
`ODOO_ALLOW_PRIVATE=true` in development). Until there's a connection every
`/erp/*` answers `404 {"error":"erp_not_connected"}`.

| Endpoint | What |
| --- | --- |
| `GET /erp/status` | connected, url, db, login |
| `POST /erp/sso` | `{url, sso}`: where the dashboard's ERP button goes. For the ERP AndRho provisioned, a one-time address (60 s) that opens the user's session there with their AndRho email, no Odoo login (`internal/odoo/sso.go`, checked by `andrho_core` in the andrho_odoo repo). For an Odoo the business connected, its address. |
| `GET /erp/inventory` | products with stock, value at cost, out of stock / low (≤ 5), latest movements |
| `GET /erp/customers` | point-of-sale customers: total, orders, average ticket, last purchase, regulars who stopped coming |
| `GET /erp/leads` | CRM opportunities (or contacts without purchases when there's no CRM) |
| `GET /erp/branches` | warehouses and points of sale: open or not, today's sales |
| `GET /erp/history?category=ventas\|inventario\|clientes` | the operations, newest first |

`POST /erp/import` (editor+) migrates data from the business' previous
system into its Odoo (`internal/etl`): `{kind: products|customers, filename,
dry_run, rows: [{name, code, price, cost, qty, category, barcode} |
{name, email, phone, vat, street, city, company}]}`, up to 5000 rows. Transform
normalizes amounts (`Q1,250.50`, `1.250,50`), validates names, numbers and
emails, and de-duplicates (by code, email or name; the last row wins). A dry
run returns the report and a preview without writing; otherwise Load creates
or updates products (with stock as an inventory adjustment and categories)
and customers. `GET /erp/imports` lists the runs (`etl_runs`).

### Venta en vivo: `/live/*`, `/meta/*` and `GET /erp/locate`

Selling through Facebook lives (`founder/live-sale-spec.md`). Gated by the
plan's `live_sale` capability (every plan). The ERP side is the
`andrho_live_sale` module (`andrho_odoo` repo): lives and their items,
reservations in stock, shipping cards (PDF, four 10 × 10 cm per letter page)
and buyers (loyalty). AndRho talks to Meta (`internal/meta`) and holds the
rules (`internal/live`):

- `GET /live/status`; `POST /live/setup` (admin) installs the ERP module the
  first time (`update_list` + install).
- `GET /live/meta/connect` (admin) → Facebook Login → `GET /meta/callback`
  stores the seller's Pages (`meta_pages`, token sealed) and subscribes the
  Page to the webhook; `PUT /live/meta/page`, `DELETE /live/meta`.
- `GET /live/products`; `POST /live/sessions` ("Organizar venta": order and
  short live names, created in the ERP); `POST /live/sessions/:id/start`
  (finds the Page's live on air and polls its comments every 2 s; also
  automatic on the `live_videos` webhook); `…/end`; `…/publish` (one photo
  post per unsold item, "comenta Mío").
- A matching comment reserves the item and gets a private reply with Sí/No
  buttons (`live_claims`); "No" or no answer in `LIVE_CONFIRM_MINUTES` passes
  it to the next commenter. "Sí" confirms it in the ERP (card + stock
  reservation) and asks phone and address in Messenger (`live_threads`).
  On posts only "mío"/"Mío" counts; the post is deleted once confirmed.
- `GET /live/cards`, `POST /live/cards/print` (PDF through the ERP entry),
  `GET|PUT /live/settings` (card message and logo, loyalty), `GET /live/metrics`.
- `POST /meta/webhook` checks `X-Hub-Signature-256` with `META_APP_SECRET`;
  `GET /meta/webhook` answers Meta's check with `META_VERIFY_TOKEN`.
- Features by account: live sales are *available* with the plan's
  `live_sale` and *enabled* when the owner turns them on
  (`PUT /account/features/live_sale {enabled}`, `account_features`) or, if
  they never chose, for business type `en_vivo`. `GET /auth/me` carries
  `features`; `/live/*` answer 403 `feature_off` while off; plan, type and
  feature changes show or hide it in the ERP (`andrho_set_enabled`: the
  module's group, implied from internal users).
- The word buyers comment on posts is a setting (`claim_word`, "mío" by
  default), compared without case or accents.
- `GET /erp/locate?q=` is the dashboard's search bar (`internal/locate`):
  synonyms in Spanish ("productos" → Inventario › Productos, "en vivo" → the
  lives); `POST /erp/sso {next}` opens the ERP right there.

**CRM from the lives** (account features `live_crm`, on by default with
live sales, and `live_whatsapp`, offered once the store connected its own
WhatsApp and then on by default, or in the test mode off by default;
`PUT /account/features/:feature`):

- A comment that names an item makes its author a customer in the ERP (tag
  "Cliente", linked to the line and the live); comments without a match,
  messages to the Page and reactions (setting `capture_reactions`, off by
  default) make prospects ("Prospecto") with only the name and ids Meta
  gives. People who only watch a live aren't in Meta's API.
- The private reply carries a short notice about the data; "Sí" records the
  consent's date and channel on the contact. `privacy_url` (setting) closes
  the conversation.
- With `live_whatsapp`: a third button, "Chatear por WhatsApp" (wa.me to
  **the store's own number** with "Pedido AR-XXXX" typed, `live_link_codes`;
  the code only works on that number). That message joins the number to the
  same contact and order (only because the buyer wrote it), and the buyer
  can confirm and give shipping details there. Right before closing, AndRho
  asks "¿WhatsApp o Messenger?" and saves it on the contact; next time a
  buyer who prefers WhatsApp is also asked there (inside 24 h, or with the
  store's approved template `andrho_confirmar_apartado`, with "Sí / No"
  buttons). Without the store's number nothing goes by WhatsApp: Messenger
  only.
- `GET /live/sessions/:id/people` (a live's customers and prospects),
  `GET /live/contacts?kind=` (all, with preferred channel and conversion).
- Opening En vivo upgrades the ERP's `andrho_core` and `andrho_live_sale`
  when the image has a newer version (`odoo.UpgradeStale`).

End-to-end test (real Postgres and Odoo, fake Graph API):
`LIVE_IT_PG=… LIVE_IT_ODOO=… LIVE_IT_ODOO_DB=… go test -tags integration -run TestLiveEndToEnd ./internal/handlers/`.

### Facebook e Instagram: the `facebook` insights section, `GET /public/media/:token`

AndRho as "run your business on Facebook and Instagram from your ERP". The
ERP is the source of truth (products, stock, prices); Meta is the channel.
Everything goes through suggestions: AndRho detects (rules in Go,
`internal/insights/facebook.go`; Claude only words them), the owner
accepts in the panel (the suggestion shows the exact text that will be
published), AndRho executes (`internal/handlers/social.go`), and the ERP's
`andrho_social` module records what was published, where and when.

| Rule | Detects | Action on accept (`insights.Action.Type`) |
|---|---|---|
| Slow stock | ≥ 5 units and < 10 % sold in 30 days | `meta_post`: one post (one photo or a gallery of up to 10) on the Page and on Instagram, with the caption built from the ERP; scheduled at the Page's best slot when there is one |
| New products | created in the last 14 days, not in the catalog | `meta_catalog_sync`: upsert into the business's Meta catalog (created the first time in the Page's business portfolio) |
| Best slot | among the last 60 posts (≥ 8), the weekday + hour + format with ≥ 30 % more reactions + comments + shares | a `social` Creator task: "Repite el formato con varias fotos el jueves a las 7 pm" |
| Marketplace | 1–4 units, ≥ Q100, no sales in 30 days | `marketplace_draft`: a listing per product in the ERP (Redes sociales → Marketplace) for a person to copy into Marketplace and mark published. **There is no Marketplace API for regular sellers: no scraping, no scripted browser.** |

Products AndRho posted or listed in the last 14 days aren't suggested again.

- The first accepted action installs `andrho_social` in the ERP. Failures
  move the suggestion back to `sugerida` with the reason in `report`.
- Page posts: `meta.PagePost` (scheduled by Meta itself: 10 min to 30 days
  ahead). Instagram can't schedule through the API: the post waits in
  `meta_scheduled_posts` and `SocialLoop` (every minute) publishes it.
- Instagram and the catalog download the images themselves and the ERP
  isn't public: `GET /public/media/:token` serves a product's image from a
  signed link (HMAC with a key derived from `JWT_SECRET`, account + product +
  expiry: 2 h for Instagram, 400 days for the catalog, renewed on each sync).
  Needs `API_PUBLIC_URL`.
- The catalog needs the business's **user** token (a Page token can't
  manage catalogs): `GET /meta/callback` now also stores it sealed in
  `meta_accounts`, with the business and catalog ids.
- The best-slot rule reads reaction, comment and share counts
  (`pages_read_engagement`), not Page Insights metrics, which Meta keeps
  removing (`impressions`, `page_fans` in Nov 2025; reach in v26 / Jun 2026).
- The live sales stay as they are, one of the Facebook modules, sharing the
  same Meta connection (`meta_pages`) and the same `meta.Scopes`.

The dashboard's **Facebook e Instagram** section (`social_api.go`, gated by
the plan's `Social` capability, every plan; `features.facebook` in
`GET /auth/me`):

- `GET /social/status`: the Page, its Instagram, the catalog, the ERP and
  whether live sales are on (the section's En vivo tab).
- `GET /social/meta/connect` (admin): the same Facebook Login as the live
  sales without needing them on; the callback returns to `#/facebook`
  unless the account sells live (`#/envivo`).
- `GET /social/posts[?channel=facebook|instagram|catalog|marketplace]`,
  `GET /social/catalog`: read from the ERP's `andrho_social`.
- `POST /social/marketplace/:id/published` (editor, `{url}` optional): the
  owner or a Creator published the listing.
- `GET /social/metrics`: the Page's last 60 posts by format and weekday,
  and the five that did best.
- Accepting a Facebook suggestion without the capability answers 402
  `{"code": "plan"}`; `POST /insights/facebook` answers 403.

**Mixed design** (live sales and every Facebook module): the owner decides
and approves in AndRho's panel (on the phone); the staff works the result
in the ERP with normal list, kanban and form views; andrho-api is the
engine (Meta webhooks, tokens, Messenger, Claude, the rules). The ERP never
stores Meta tokens nor talks to Meta. Live sales: the panel connects the
Page, organizes the sale, starts and ends the live, follows comments and
reservations in real time, publishes what didn't sell and shows the
summary; the ERP has the lives as records, **Reservas**, the shipping cards
(Esperando datos → Por preparar → Lista → Enviada → Entregada, printed
there) and the buyers. The panel only shows the cards' state.

### Conectar Meta: `/meta/connection`, `/meta/links` and `/public/meta/link*`

One connection for the whole Facebook side (live sales and Facebook e
Instagram): Facebook Login, and with `META_LOGIN_CONFIG_ID` Facebook Login
for Business, which asks for the Page, Instagram and the catalog in one
screen (the configuration in Meta's dashboard must list `meta.Scopes`).
It can be done from the panel or from a link (`meta_connect.go`):

- `POST /meta/links` (admin, Social capability): `{via: copy|whatsapp|email|signup}` →
  `{url, expires_at, whatsapp_url, mailto}`. The link is
  `<site>/conectar/meta/?t=<32 random bytes>` (the site's origin comes from
  `DASHBOARD_URL`), valid **72 h**, **single use**, tied to the account;
  only its SHA-256 is stored (`meta_connect_links`) and creating one revokes
  the account's unused ones. `DELETE /meta/links` revokes them.
  A login that fails at Meta (error, no Pages) doesn't use the link up.
- `PUT /meta/page` (admin, Social capability): `{page_id}` picks the Page
  AndRho posts on when the login brought several (the panel's Facebook e
  Instagram section; `PUT /live/meta/page` is the same for live sales).
- The page (`andrho-tracker-dashboard/web/conectar/meta/`, `noindex`) reads
  `GET /public/meta/link?t=` (company, status, each permission in plain
  words) and `POST /public/meta/link/start {t}` gives the login URL; the
  OAuth `state` names the link. `GET /meta/callback` **consumes it**
  atomically (only once, only for its account, only while valid; a login
  cancelled at Facebook doesn't use it), stores the user and Page tokens
  sealed, and goes back to the page with `?r=ok&s=<select>`: for one hour
  `GET|POST /public/meta/link/pages` lists and selects the Page of that
  account only.
- `GET /meta/connection`: connected, the Pages, the permissions missing
  (`/me/permissions` against `meta.Scopes`), the login's state (`ok`,
  `expiring` within 14 days, `expired`, from `/debug_token`: the user token
  and the 90-day data access), whether to reconnect, and the last link.
- Events: `meta_link_created`, `meta_link_opened`, `meta_link_used`,
  `meta_link_revoked`, `meta_connected`, `meta_page_selected`.
- The signup ends with an optional "Conecta tu Facebook" (a link with
  `via: signup`), which can be skipped.
- Next: WhatsApp's Embedded Signup joins as one more product of the same
  link (`meta_connect_links.products`).

No new variables (`META_LOGIN_CONFIG_ID`, `DASHBOARD_URL`, `API_PUBLIC_URL`
already exist). Migration: `meta_connect_links` (schema.sql).

### Meta: auditoría de permisos (App Review)

Audited Dec 2026 against Meta's docs. Every permission needs **Advanced
Access** through App Review (AndRho uses Pages it doesn't own), Business
Verification, and one successful call with each permission in the 30 days
before submitting. Each permission is one more screencast: the set is kept
minimal.

| Función | API | Permiso | App Review | Guatemala | Decisión |
|---|---|---|---|---|---|
| Publicar en la página (texto, foto, galería) | `/{page}/photos` sin publicar + `/{page}/feed` con `attached_media` | `pages_manage_posts` (+ `pages_read_engagement`, `pages_show_list`) | Ya en la del live | Sí | ✅ Ronda 1 |
| Programar en la página | `/{page}/feed` con `published=false`, `scheduled_publish_time`, `unpublished_content_type=SCHEDULED` | los mismos | Ya en la del live | Sí | ✅ Ronda 1 (10 min a 30 días) |
| Publicar en Instagram (foto, carrusel ≤ 10) | `/{ig-user}/media` + `media_publish` | `instagram_basic` + `instagram_content_publish` | Sí (2 nuevos) | Sí (cuenta profesional ligada a la página) | ✅ Ronda 1 (100 publicaciones / 24 h; sin programación por API) |
| Comentarios de Instagram | `/{ig-media}/comments` + webhooks | `instagram_manage_comments` | Sí | Sí | ⏸ Ronda 2 |
| Messenger como bandeja + CRM | Send API + webhooks (ya existen) | `pages_messaging` (+ `pages_manage_metadata`) | Ya en la del live | Sí | ✅ Ronda 1 (ventana de 24 h) |
| Instagram Direct como bandeja | Instagram Messaging API | `instagram_manage_messages` | Sí | Sí | ⏸ Ronda 2 |
| Responder después de 24 h (hasta 7 días) | etiqueta `HUMAN_AGENT` | función Human Agent | Sí, aparte | Sí | ⏸ Si se pide |
| Catálogo desde Odoo | `/{catalog}/items_batch` (vertical commerce) | `catalog_management` (+ `business_management`) | Sí (nuevo) | La API sí | ✅ Ronda 1 |
| Uso del catálogo | — | — | — | Tienda y etiquetas de productos **sin confirmar** en GT; el pago ya no es dentro de la app desde sept. 2025 | Anuncios de catálogo y catálogo de WhatsApp; Tienda y etiquetas de productos solo después de confirmarlo en Commerce Manager |
| Facebook Marketplace | **No hay API pública**: solo programas de socios aprobados | — | Programa de socios | No para vendedores comunes | ✅ Flujo asistido (borrador en Odoo, copiar y publicar a mano); nunca scraping ni automatizar el navegador |
| Métricas de la página | Page Insights | `read_insights` | Sí | Sí | ⏸ Por ahora no: la regla de horario usa reacciones, comentarios y compartidos (`pages_read_engagement`) |
| Métricas de Instagram | `/{ig-media}/insights` | `instagram_manage_insights` | Sí | Sí | ⏸ Ronda 2 |

`meta.Scopes`, round 1: `pages_show_list`, `pages_read_engagement`,
`pages_read_user_content`, `pages_manage_engagement`,
`pages_manage_metadata`, `pages_messaging`, `pages_manage_posts`,
`business_management`, `instagram_basic`, `instagram_content_publish`,
`catalog_management`. To check before submitting: whether
`pages_manage_engagement` is needed besides `pages_messaging` for the
private replies (one screencast less).
### Meta's privacy callbacks: `POST /meta/data-deletion`, `POST /meta/deauthorize`

Required to take the Meta app Live (App settings → Basic): **Data deletion
request URL** `<API_PUBLIC_URL>/meta/data-deletion` and **Deauthorize
callback URL** `<API_PUBLIC_URL>/meta/deauthorize`. Both receive a
`signed_request` (checked with `META_APP_SECRET`) naming the person's
app-scoped id, stored in `meta_pages.fb_user_id` when they connect. AndRho
deletes the Pages they connected and their sealed tokens, unsubscribes them,
tells each account (event), and for data deletion answers `{url,
confirmation_code}`: `https://andrho.com/eliminar-datos/?codigo=<code>`, which
reads `GET /public/meta/data-deletion/:code`. Pages connected before
`fb_user_id` existed can only be removed by request (the page explains how).
Migration: `meta_pages.fb_user_id`, `meta_data_deletions`.

### The store's own WhatsApp: `/whatsapp/business` (Embedded Signup)

Everything that goes to a buyer (live sales, confirmations, CRM, notices)
leaves from **the store's number, with its name**; AndRho's number is only
the control channel. Behind `WHATSAPP_EMBEDDED_SIGNUP_ENABLED`; plans with
`own_number` (every plan). Audit and Meta's rules:
`docs/auditoria-whatsapp-por-cliente.md`.

- `GET /whatsapp/business`: number, display name and its approval, quality,
  Coexistence, payment (`needs_payment` + `payment_link` to WhatsApp
  Manager), templates and the `whatsapp` job. `GET /whatsapp/business/signup-config`
  (admin+): `app_id` and `config_id` for the dashboard's `FB.login`
  (Embedded Signup v5).
- `POST /whatsapp/business/connect {code, event, phone_number_id, …}`
  (admin+): exchanges the code (it lives 5 minutes) for the store's
  business token, reads the WABA from the token (`debug_token`, never from
  the browser), subscribes the app (`subscribed_apps`), registers the number
  with a random PIN or, with Coexistence, asks for Meta's two syncs and keeps
  nothing of them, reads name and quality, and creates the templates
  (`andrho_confirmar_apartado`, `andrho_aviso_pedido`, utility). Progress
  on the `whatsapp` job.
- `POST /whatsapp/business/refresh`, `DELETE /whatsapp/business` (admin+:
  unsubscribes and erases token and PIN; the number isn't deregistered).
- `whatsapp_accounts` (token and PIN sealed with `SECRETS_KEY`, never
  logged; status `pendiente | activo | sin_pago | desconectado`) and
  `whatsapp_templates` (used only when `APPROVED`). `WhatsAppCheckLoop`
  rereads every number every 6 h.
- Webhooks go by `metadata.phone_number_id`: AndRho's number → control
  routes; a store's number → its buyers (`waLive`; anything else is the
  store's own chat and AndRho stays quiet); unknown → logged and ignored.
  Also `account_update` (store removed AndRho → `desconectado`),
  `message_template_status_update`, quality and name updates, and failed
  sends with 131042 (`sin_pago`).
- `wa_inbound`, `wa_sessions` and `live_link_codes` are per pair of numbers
  (`business_phone_id`, `''` = AndRho's).

Test (real Postgres, fake Graph API): `WA_IT_PG=… go test -run WhatsApp ./internal/handlers/`.
**Pending on Meta**: real stores need AndRho verified as Tech Provider
(business verification, App Review, advanced access); in development mode it
works with accounts that have a role in the app (up to 10 sign-ups a week).

### Orders by WhatsApp: `/orders/*` (every plan)

A **sale** is a menu of ERP products with their options (size, extras…); its
wa.me link goes in a Facebook, Instagram or TikTok post, and the buyer
completes the order in the store's own number by tapping buttons and lists.
Needs the store's number connected (`/whatsapp/business`).

- `internal/waorder`: the conversation, pure (`Start`, `Step`). Every
  question has a version, so taps on old messages and repeated webhooks
  change nothing; after two messages it doesn't understand it goes quiet and
  the chat is the store's (`seguir` and `cancelar` always work).
- `GET /orders/products`, `GET|POST /orders/sales`, `PUT /orders/sales/:id`,
  `PUT /orders/sales/:id/active`. A sale has one link per place
  (`facebook`, `instagram`, `tiktok`, `directo`): the order keeps its source.
- `POST /orders/sales/:id/publish {caption}`: posts that text on the Page
  with the products' photos and the link; counts against `social_posts`.
- `GET /orders`, `PUT /orders/:id/status` (tells the buyer: free text inside
  24 h, the `andrho_aviso_pedido` template after; cancelling also cancels in
  the ERP), `POST /orders/:id/message` (inside 24 h only).
- Confirmed, the order becomes a confirmed `sale.order` (its code in
  `client_order_ref`, so it's never created twice). `sale_management` is
  installed the first time. The total is what the buyer agreed to: taxes on
  top are taken out of the lines. `WAOrderLoop` retries what the ERP missed.
- AndRho doesn't charge: `payment_info` says how to pay. Orders never
  confirmed are deleted after 30 days.
- Prices are the sale's: changing them in the ERP doesn't change the sale.
  Stock isn't checked in the chat.

Test: `WA_IT_PG=… WO_IT_ODOO=… WO_IT_ODOO_DB=… go test -run WAOrder ./internal/handlers/`.

### AndRho's WhatsApp: `/account/me/whatsapp` and `POST /meta/webhook`

AndRho's own number (`internal/whatsapp`), behind `WHATSAPP_ENABLED`: only
the **control channel** (owners and their team talking to AndRho) and
AndRho's notices to its own users; buyers never get it (except
`LIVE_WHATSAPP_TEST` outside production). Its webhook is the same
`/meta/webhook` (same app and signature); its messages go through
`waRoutes` in order (`internal/handlers/whatsapp.go`).

- `POST /account/me/whatsapp/link` gives the user a code (15 min, stored as
  a hash) and a wa.me link with "Vincular AndRho <code>" typed; sending it
  from their WhatsApp links that number to them (`users.whatsapp_phone`, one
  user per number). `GET /account/me/whatsapp` (masked number),
  `DELETE /account/me/whatsapp`.
- A linked user acts with their own role; a number nobody linked gets a
  short pointer to the dashboard. Outside AndRho's business, a short answer
  and a redirect (Meta's AI policy).
- `wa_inbound` keeps each number's last message: free-form replies only
  within 24 h; outside, only approved templates. `wa_sessions` holds what
  AndRho waits for from a number (confirmations).
- With Meta's test number only the 5 verified recipients get messages.

### Personal en obra: `/workforce/*` (En órbita and Galaxy)

For construction companies (sites without computers or company phones).
Capability `workforce` (plans with the WhatsApp control channel: En órbita
and Galaxy); feature `workforce`, on by default for business type
`construccion` (`PUT /account/features/workforce`). The ERP side is
`andrho_workforce` (`andrho_odoo` repo).

- Work sites (obras) are apart from the branches: `work_sites` and
  `work_site_supervisors`, mirrored in the ERP as `hr.work.location`.
  `POST /workforce/setup` (installs the module), `POST /workforce/sites`,
  `PUT /workforce/sites/:id`, `PUT /workforce/sites/:id/supervisors`,
  `PUT /workforce/settings {id_mode: name|code|both}` (admin).
- Role `supervisor` (outside the ranking): reaches only `/auth/*`,
  `/account/me/*` and `/workforce/*`, and only the sites assigned to them.
- By WhatsApp (`waWorkforce`): a photo with the name or code registers or
  updates the worker (`hr.employee`) at the site, asking which site when
  there are several and what's missing; "Cuadrilla X: A, B, en el nivel 3"
  reports a crew (members must exist at the site; Claude reads free text
  and anything it returns that isn't in the message is dropped); "Baja de X"
  archives the worker. Nothing is saved before the supervisor confirms.
- Photos go from Meta to the ERP in memory only: no copy in AndRho, never
  sent to Claude, erased from the ERP when the worker leaves.
- `GET /workforce/staff`: staff by site, crews, where they work, who
  reported each thing and when. `POST /workforce/employees/:id/terminate`.

End-to-end test: `LIVE_IT_PG=… LIVE_IT_ODOO=… WF_IT_ODOO_DB=… go test -tags integration -run TestWorkforceEndToEnd ./internal/handlers/`.

### Team presence and preferences

`PATCH /account/me/status {status, note}` (disponible, almorzando,
en_reunion, en_ruta, fuera), `POST /account/me/heartbeat` (the dashboard
calls it every minute while open) and `GET /account/presence` (everyone on
the account, `online` = seen in the last 3 minutes) back the Usuarios
section. `GET|PUT /account/me/preferences` stores a per-person JSON object
(≤ 8 KB), e.g. the cards on Inicio.

### `POST /insights/:section` (the AndRho panel)

Runs when a dashboard section is opened (cached 10 minutes per section;
`?refresh=1` recomputes). `internal/insights` extracts the section's data
(tracker sessions, pageviews and AI crawls for web; products, point-of-sale
orders and CRM leads from Odoo for the ERP sections; inicio/resumen
combine them), processes it with plain statistics (week-over-week change,
z-score anomalies, least-squares trend, days of stock cover, customers who
stopped coming) into findings (`resumen`, `comentario`, `notificacion`), and
proposes suggestions. With `ANTHROPIC_API_KEY`, Claude puts the findings
into plain language (it never computes numbers); otherwise rule-based text.
New proposals are filed as suggestions (`sugerida`) once per title, within
the plan's monthly quota (`quota_reached` tells when one was held back).
`POST /suggestions {section}` asks for one more the same way.

**Type of business** (`internal/business`). On top of the signup's
analysis, each account has a type: `servicios` (plumbing, electricity,
workshops…), `restaurantes` (food) or `ventas` (reselling products it
doesn't make); manufacturing has none for now. It's inferred at signup from
the sectors (or the description); `business.ClassifyAnswers` makes it
`en_vivo` ("Vende en redes") instead of `ventas` or none when the business
sells through its Facebook or Instagram page, or its description talks
about lives, Marketplace or selling "por redes" and changed with `GET|PUT
/account/business-type` (admin+). A type adds, after the analysis' own
picks, the modules businesses like it use (`type_modules` in the analyzer's
result), its Odoo apps to the ERP (e.g. `pos_restaurant`, `project`), the
dashboard's section order, what Inicio leads with, and the structure of its
website. Changing it proposes "Prepara tu ERP" (AndRho installs the apps).

**Websites** (`internal/sites`, `internal/provision/sites.go`). A business
without one (`hasWebsite: "no"`, or the `sitio_web` module) whose plan
includes a website gets `<subdomain>.web.andrho.com`: the subdomain is
reserved from its name (lower case, no accents, `[a-z0-9-]`, ≤ 40, no
reserved words, `-2`, `-3`… when taken); its own Railway service
`site-<account_id>` is created in the `Clients` project from the template
(`andrho-tracker-dashboard/sites`, `SITE_MODE=site`), its `*.up.railway.app`
domain removed, and once deployed it's `live` (`domain_state=wildcard`).
sites-router (same code, `SITE_MODE=router`, owns `*.web.andrho.com`)
forwards each host to its service over the private network. Every step is
idempotent and retried each minute (`SiteLoop`); old `web.<id>.andrho.com`
sites are moved at boot, keeping the old host (`legacy_host`) for a 301.
`GET /account/site` and `PUT /account/site/seo` (title, description, image,
Search Console token, branches for LocalBusiness) for the dashboard;
`GET /public/site?host=` for sites-router; `GET /public/sites/:siteId` and
`/logo` for the client's service. One-time wildcard setup:
`go run ./cmd/sites-wildcard` (see its doc comment).

**What the owner sees vs. the evidence.** Every proposal carries three
parts, stored apart on the suggestion: `body` (what to do, plain words),
`explain` (the "¿Por qué?" view: a headline, a chart — `comparacion`,
`tendencia`, `proporcion`, `cambio` or `pasos` —, what it means for the
business and how sure AndRho is, all in plain words) and `evidence` (the
statistics: n, F, p…). `evidence` is never returned by `GET /suggestions`;
only Creators see it, in their task's brief. When Claude rewrites the
proposals it points each one at the computed proposal it's based on, so
the picture and the action are never lost or invented.

**Accepting a suggestion** (`PATCH /suggestions/:id/status` →
`aceptada_en_proceso`, `internal/handlers/accept.go`) runs its `action`:

- `erp_install`: AndRho installs the Odoo apps in the account's ERP itself
  (`odoo.InstallModules`, in the background) and closes the suggestion when
  done. Clientes and Prospectos propose this when the ERP lacks Ventas
  (`point_of_sale`) or CRM (`crm`); these setup suggestions don't count
  against the plan's monthly quota.
- `creator` (the default): a Creator task assigned by `internal/matching`
  (skill 3.0, availability 1.5, load −1.5, on-time record 1.0, knows the
  client 1.0; see the package doc). The owner sees who took it; when the
  Creator delivers, the suggestion closes with the link. Rejecting an
  accepted suggestion cancels its task. Creators set their skills with
  `GET|PUT /creators/skills` (web, social, erp, contenido, diseno). Website
  tasks at signup use the same matching.

CORS allows `GET, POST, PUT, PATCH, DELETE, OPTIONS`: before, `PATCH`/`DELETE`
preflights were rejected and the browser reported "Failed to fetch".

**Web section: statistics in R.** Opening Web also runs
`internal/insights/webstats.go`, which calls two R scripts through
`internal/rstats`. They run **on the VPS**, over the same SSH connection as
the Odoo provisioning (`internal/vps`, `RunInput`): `VPS/stats/run-r.sh <name>`
with the JSON payload on stdin, one process per analysis, 20 s timeout. The
API on Railway needs no R.

- `stats/web_anova.R` — multifactor ANOVA of engagement (time on site and
  pages per visit on log scale, scroll depth) by traffic source, device,
  landing page, weekday/weekend and country, plus the source×device and
  landing×device interactions when their cells are populated. Type II sums
  of squares (right for unbalanced web data), partial η², Tukey HSD between
  levels, Brown-Forsythe and residual-skew checks, and a Kruskal-Wallis
  cross-check. Run twice: all human visits, and Google visits only (which
  landing pages Google sends people to that don't hold them).
- `stats/seo_ranks.R` — per-keyword position trend (least-squares slope,
  p-value) over 60 days of rank checks, and a factorial ANOVA of position on
  on-page factors (keyword in title, in h1, word count band) across the
  site's tracked keywords.

Only effects that are significant (p < 0.05), non-trivial (partial η² ≥ 1%)
and confirmed by the distribution-free test become findings, and each
proposal carries its evidence (n, F, p, ratio) so the Claude translation
can't inflate it.

The scripts are versioned here in `stats/` and installed on the VPS next to
`odoo/` and `whatsapp/` (the VPS needs `r-base-core` and `r-cran-jsonlite`):

```sh
install -d -o andrho -g andrho /opt/andrho/VPS/stats
install -o andrho -g andrho -m 644 stats/*.R stats/run-r.sh /opt/andrho/VPS/stats/
```

Re-run that after changing a script. Without `VPS_HOST` (and no local R) the
Web section keeps its Go statistics plus a plain week-over-week rank
comparison.
`go test ./internal/insights -run WebDeep` runs the whole thing against a
seeded tracker database (see the test for the env vars).

### Staff: `/admin/*` and `/creators/*`

For AndRho's own team (`staff` table, from `ANDRHO_ADMINS` /
`ANDRHO_CREATORS`; admins pass every creator check):

- `GET /admin/overview`: the waiting list in aggregate (counts per answer,
  daily signups, recommended vs. picked plan, latest "una sola cosa"
  answers), the accounts (plans, signup path, modules, provisioning) and
  `urgency`, the ranking of what to build first: requested + ½ suggested
  + ½ pains the module solves + 1½ accounts that switched it on.
- `GET /admin/waitlist?limit=&offset=`: the submissions.
- `GET /admin/game`: the landing minigame, from the tracker's events of
  `ANDRHO_SITE_ID` (`andrho`).
- `GET /admin/tokens?days=30`: AI tokens by source (`development`,
  `whatsapp`, `analyzer`, `insights`), model, day and account.
  `POST /admin/tokens` `{source, entries:[{date, model, input_tokens,
  output_tokens, note}]}` records usage the product doesn't see by itself
  (the team's development usage, by day).
- `POST /admin/accounts/:site_id/erp`: creates (or retries) the ERP of an
  account that has none: accounts from before provisioning existed, like
  AndRho's own (`ANDRHO_SITE_ID`), or whose job gave up after 5 attempts.
  Same job as the signup (progress, credentials and SSO saved); `409` if the
  account already has its ERP or its job is pending, running or done,
  because provisioning a client twice resets its admin password and SSO
  secret. `202` with the job otherwise.
- `GET /creators/tasks`: open tasks plus the creator's own (admins: all).
  `PATCH /creators/tasks/:id` with `action` `aceptar` | `entregar`
  (`delivery_url` required) | `liberar`. `GET /creators/tasks/:id/logo`.

### `POST /analyzer`, `/analyzer/describe` and `/analyzer/suggest`

Public, rate-limited per IP (120/h, 20/h and 30/h). The Analyzer
(`internal/analyzer`) turns what a business tells us into the AndRho setup
it needs.

- `/analyzer/describe` takes `{ "description": "..." }`, the signup's quick
  setup paragraph, and reads it with Claude (`ANTHROPIC_API_KEY`) or,
  without it, keyword rules (`description.source` says which) into
  `description.answers` (the survey's answers, sector questions included),
  `contact` (name, company, email, phone: the boarding pass), `brand`
  (`essence`, `has_brand`), `details` (website, current software, what to
  improve) and a `summary`. The signup then asks only the questions the
  paragraph didn't answer. It also returns the rules' `analysis` of those
  answers.
- `/analyzer/suggest` is the signup's suggestion, made once everything is
  asked: the survey's answers (same body as `/analyzer`, plus
  `websiteUrl`, `currentSoftware`, `improvement`, `satisfactionReason`),
  `description` and `brand: {choice, essence}`. The rules rank the modules
  and pick the plan that fits; Claude ranks them again with the project
  context and explains each one; the two are blended (`analyzer.blend`:
  Borda average for the order; Claude's modules stay, rule-only ones need
  the rules' top half; the areas the business asked for always stay; the
  plan meets halfway). Adds `summary`, `module_reasons` (by key) and
  `source` (`ia` or `reglas`). Without Claude, it's `/analyzer`.
- `/analyzer` takes the survey's answers (same body as
  `/waitlist/recommendation`) and applies only the rules.

All return:

- `needs`: every module the business needs, most important first.
- `packages`: one per plan of the catalog (every plan holds all the
  modules since 2026-12-24), each with its price, label, core
  (`plans.Includes`), the modules it includes, the ones it leaves out
  (`missing`) and a `pitch`.
- `recommended`: always `galaxy`, the package put forward;
  `best_fit` + `reasons`: the plan that strictly fits the answers.

Every Claude call records its tokens in `token_usage` (source `analyzer`).

### Project context for Claude

Every Claude prompt starts with `internal/ai/context/andrho.md` (embedded
in the binary; `ai.WithContext`): what AndRho is, what the site, the signup
and the dashboard do today, who the clients are and how to talk to them.
The module and plan catalog is not in it: prompts that need it get it from
`internal/analyzer/catalog.go`. **When a feature ships or changes, update
that file.**

### Articles: `GET|POST /articles`, `GET|PUT|DELETE /articles/:id`

Auth required; writing needs `editor`+. The account's site articles, managed
from the dashboard's Web > Artículos tab (written there or uploaded as a
`.md` file). Body:

```json
{ "title": "...", "slug": "optional, from the title", "description": "≤320",
  "keywords": ["target searches"], "tags": ["..."], "author": "...",
  "body": "Markdown", "path": "optional, default /articulos/<slug>.html",
  "status": "borrador | publicado" }
```

The slug is unique per account (409 otherwise). Publishing stamps
`published_at` the first time; an empty body can't be published. Lists
leave the body out and return `word_count` for reading time.

### `GET /public/sites/:siteId/articles[/:slug]`

Public. The published articles of the account that owns `site_id` (the
tracker's public id), for the site's own pages: the list without bodies, or
one article with its Markdown body. `Cache-Control: max-age=60`.

## JWT contract

**This is the contract `andrho-tracker-dashboard` relies on — do not change
it without coordinating with that repo.**

- Algorithm: **HS256**, secret from `JWT_SECRET` (shared between both services).
- Access token claims:
  - `sub` — account id (string UUID)
  - `email`
  - `site_id`
  - `company_name`
  - `exp`, `iat` — standard registered claims
- Access token TTL: `JWT_ACCESS_TTL_MINUTES` (default 30).
- The **refresh token is not a JWT**. It's a random 32-byte, base64url-encoded
  opaque string. The client stores and resends it verbatim; the server only
  ever persists its SHA-256 hash (`refresh_tokens.token_hash`), never the
  plaintext.
- Refresh token TTL: `JWT_REFRESH_TTL_DAYS` (default 30).

## Design decisions not fully pinned down by the spec

- **Refresh token rotation: yes.** Every successful `/auth/refresh` deletes
  the presented token's row and issues a brand new access+refresh pair. This
  limits the damage of a leaked refresh token (it can be used at most once
  before either the legitimate client or an attacker invalidates it, making
  reuse detectable) at the cost of clients needing to persist the rotated
  token after every refresh.
- **Error JSON shape:** always `{"error": "<human-readable message>"}`, no
  machine-readable error codes for now — add them later if
  `andrho-tracker-dashboard` needs to branch on specific failures.
- **Login rate limiting:** a simple fixed-window counter in Redis, keyed by
  `client IP + email` from the request body, capped at 10 attempts / 15
  minutes, returning `429`. If Redis is briefly unavailable the middleware
  fails open (login still works) rather than locking everyone out.
- **CORS:** applied only to the `/auth/*` group, allows `GET, POST, OPTIONS`
  and `Content-Type, Authorization` headers. `ALLOWED_ORIGINS=*` (or unset)
  reflects whatever `Origin` header was sent — convenient for local dev, but
  **must** be set to `andrho-tracker-dashboard`'s real origin(s) in production.
- **`site_id` generation** happens application-side (Go), not via a Postgres
  trigger/function, so the same slugify + collision-retry logic is easy to
  unit test and reason about.
- **UUIDs are generated in Go** (`google/uuid`) rather than via Postgres'
  `gen_random_uuid()`, to avoid depending on the `pgcrypto` extension being
  installed/enabled on the accounts database.

## Odoo integration (future work)

The `accounts.odoo_company_id` column exists in the schema but is **not**
populated or used by any endpoint yet. It's reserved for a future phase that
links an AndRho account to its corresponding company record in Odoo.

## Project layout

```
andrho-api/
├── main.go                    # wiring: config, both DB pools, redis, router
├── internal/
│   ├── config/                 # env var loading + defaults
│   ├── db/                     # accounts pool, schema.sql, migrate, accounts + refresh_tokens repos
│   ├── trackerdb/               # second pool -> TRACKER_DATABASE_URL, sites upsert only
│   ├── redisclient/              # redis client setup
│   ├── models/                  # Account / PublicAccount structs
│   ├── auth/                     # bcrypt, JWT issue/verify, refresh token generation, site_id slugify+retry
│   ├── handlers/                 # auth, team, suggestions, waitlist, progress, articles
│   ├── middleware/                # RequireAuth, CORS, login rate-limit
│   └── router/                    # Gin route registration
└── railway.json
```
