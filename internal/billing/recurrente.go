package billing

// Recurrente (recurrente.com, Guatemala) charges the plans by card: one
// checkout per account with the monthly total as a recurring item (and the
// website's construction as a one-time item), shown inside the dashboard
// (embed=true) or opened as its own page. Discount codes are ours
// (internal/discounts): Recurrente only ever sees the final amount.
//
// Env:
//   RECURRENTE_SECRET_KEY      sk_test_… (sandbox) or sk_live_…; without it
//                              payments stay off.
//   RECURRENTE_TEST_AMOUNT     optional, quetzales: every checkout charges
//                              this instead of the real price (tests).
//   RECURRENTE_WEBHOOK_SECRET  whsec_… (Svix), for POST /webhooks/recurrente.
//   RECURRENTE_API_URL         defaults to https://app.recurrente.com/api.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Recurrente is the API client. The zero value (no key) is disabled.
type Recurrente struct {
	Key        string
	BaseURL    string
	TestAmount int // quetzales; 0 = charge the real price
	HTTP       *http.Client
}

// RecurrenteFromEnv reads the RECURRENTE_* variables.
func RecurrenteFromEnv() *Recurrente {
	r := &Recurrente{
		Key:     strings.TrimSpace(os.Getenv("RECURRENTE_SECRET_KEY")),
		BaseURL: strings.TrimRight(os.Getenv("RECURRENTE_API_URL"), "/"),
		HTTP:    &http.Client{Timeout: 20 * time.Second},
	}
	if r.BaseURL == "" {
		r.BaseURL = "https://app.recurrente.com/api"
	}
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("RECURRENTE_TEST_AMOUNT"))); err == nil && n > 0 {
		r.TestAmount = n
	}
	return r
}

// Enabled reports whether there is a key.
func (r *Recurrente) Enabled() bool { return r != nil && r.Key != "" }

// Sandbox reports a test key (nothing is really charged).
func (r *Recurrente) Sandbox() bool { return strings.HasPrefix(r.Key, "sk_test_") }

// CheckoutItem is one line of a checkout. Amount in quetzales.
type CheckoutItem struct {
	Name      string
	Amount    int
	Recurring bool // monthly, or yearly with Yearly
	Yearly    bool
}

// CheckoutRequest is what POST /checkouts gets.
type CheckoutRequest struct {
	Items      []CheckoutItem
	SuccessURL string
	CancelURL  string
	Metadata   map[string]string
	CustomerID string // prefills the payer's name and email
}

// RecurrenteCheckout is Recurrente's checkout (the fields we read).
type RecurrenteCheckout struct {
	ID          string            `json:"id"`
	Status      string            `json:"status"` // unpaid | paid | …
	CheckoutURL string            `json:"checkout_url"`
	LiveMode    bool              `json:"live_mode"`
	Total       int               `json:"total_in_cents"`
	Metadata    map[string]string `json:"metadata"`
	Payment     *struct {
		ID string `json:"id"`
	} `json:"payment"`
}

// Paid reports a paid checkout.
func (c RecurrenteCheckout) Paid() bool { return c.Status == "paid" }

// ErrRecurrente is an error answer from Recurrente.
var ErrRecurrente = errors.New("recurrente")

func (r *Recurrente) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.BaseURL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-SECRET-KEY", r.Key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRecurrente, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%w: %s %s: %d %s", ErrRecurrente, method, path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%w: %s %s: %v", ErrRecurrente, method, path, err)
		}
	}
	return nil
}

// CreateCheckout creates a checkout (card only).
func (r *Recurrente) CreateCheckout(ctx context.Context, cr CheckoutRequest) (RecurrenteCheckout, error) {
	items := make([]map[string]any, 0, len(cr.Items))
	for _, it := range cr.Items {
		m := map[string]any{"name": it.Name, "currency": "GTQ", "amount_in_cents": it.Amount * 100, "quantity": 1}
		if it.Recurring {
			m["charge_type"] = "recurring"
			m["billing_interval"] = "month"
			if it.Yearly {
				m["billing_interval"] = "year"
			}
			m["billing_interval_count"] = 1
		} else {
			m["charge_type"] = "one_time"
		}
		// Card only: Recurrente reads this per item (inline items), not at the root.
		m["payment_method_types"] = []string{"card"}
		items = append(items, m)
	}
	body := map[string]any{
		"items":       items,
		"success_url": cr.SuccessURL,
		"cancel_url":  cr.CancelURL,
		"metadata":    cr.Metadata,
	}
	if cr.CustomerID != "" {
		body["customer_id"] = cr.CustomerID
	}
	var out RecurrenteCheckout
	err := r.do(ctx, http.MethodPost, "/checkouts", body, &out)
	return out, err
}

// Customer finds or creates the Recurrente customer for an email (found by
// email), so its checkouts come with the name and email filled in.
func (r *Recurrente) Customer(ctx context.Context, email, name string) (string, error) {
	body := map[string]any{"email": email}
	if name != "" {
		body["name"] = name
	}
	var out struct {
		ID string `json:"id"`
	}
	err := r.do(ctx, http.MethodPost, "/customers", body, &out)
	return out.ID, err
}

// GetCheckout reads a checkout (the source of truth for "paid").
func (r *Recurrente) GetCheckout(ctx context.Context, id string) (RecurrenteCheckout, error) {
	var out RecurrenteCheckout
	err := r.do(ctx, http.MethodGet, "/checkouts/"+id, nil, &out)
	return out, err
}

// VerifySvix checks a webhook's Svix signature: HMAC-SHA256 with the
// secret's base64 part over "id.timestamp.body", within 5 minutes.
func VerifySvix(secret, id, timestamp, signatures string, body []byte, now time.Time) bool {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil || id == "" {
		return false
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(ts, 0)); d > 5*time.Minute || d < -5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "." + string(body)))
	want := mac.Sum(nil)
	for _, s := range strings.Fields(signatures) {
		v, sig, ok := strings.Cut(s, ",")
		if !ok || v != "v1" {
			continue
		}
		got, err := base64.StdEncoding.DecodeString(sig)
		if err == nil && hmac.Equal(got, want) {
			return true
		}
	}
	return false
}
