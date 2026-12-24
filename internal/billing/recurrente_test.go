package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"strconv"
	"testing"
	"time"
)

func sign(key []byte, id, ts, body string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(id + "." + ts + "." + body))
	return "v1," + base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func TestVerifySvix(t *testing.T) {
	key := []byte("una-llave-de-prueba-32-bytes!!!!")
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	now := time.Unix(1_800_000_000, 0)
	ts := strconv.FormatInt(now.Unix(), 10)
	body := `{"event_type":"payment_intent.succeeded"}`
	good := sign(key, "msg_1", ts, body)
	cases := []struct {
		name        string
		id, ts, sig string
		body        string
		now         time.Time
		want        bool
	}{
		{"válida", "msg_1", ts, good, body, now, true},
		{"varias firmas", "msg_1", ts, "v1,AAAA " + good, body, now, true},
		{"cuerpo cambiado", "msg_1", ts, good, body + " ", now, false},
		{"otro id", "msg_2", ts, good, body, now, false},
		{"vieja", "msg_1", ts, good, body, now.Add(6 * time.Minute), false},
		{"sin firma", "msg_1", ts, "", body, now, false},
	}
	for _, c := range cases {
		if got := VerifySvix(secret, c.id, c.ts, c.sig, []byte(c.body), c.now); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// RECURRENTE_IT=1 with a sandbox key: creates a Q5 checkout and reads it.
func TestRecurrenteSandbox(t *testing.T) {
	if os.Getenv("RECURRENTE_IT") == "" {
		t.Skip("RECURRENTE_IT not set")
	}
	r := RecurrenteFromEnv()
	if !r.Enabled() || !r.Sandbox() {
		t.Fatal("needs a sk_test_ key")
	}
	ctx := context.Background()
	cus, err := r.Customer(ctx, "prueba-it@andrho.dev", "Prueba AndRho")
	if err != nil || cus == "" {
		t.Fatalf("customer: %q %v", cus, err)
	}
	ch, err := r.CreateCheckout(ctx, CheckoutRequest{
		CustomerID: cus,
		Items:      []CheckoutItem{{Name: "AndRho prueba", Amount: 5, Recurring: true}},
		SuccessURL: "https://andrho.com/dashboard/?pago=ok", CancelURL: "https://andrho.com/dashboard/?pago=cancelado",
		Metadata: map[string]string{"account_id": "it-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ch.ID == "" || ch.CheckoutURL == "" || ch.LiveMode || ch.Total != 500 {
		t.Fatalf("checkout: %+v", ch)
	}
	got, err := r.GetCheckout(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Paid() || got.Metadata["account_id"] != "it-test" {
		t.Fatalf("get: %+v", got)
	}
	t.Logf("checkout %s", ch.CheckoutURL)
}
