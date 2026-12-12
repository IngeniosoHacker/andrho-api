package meta

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
)

// signedRequest builds one the way Meta does.
func signedRequest(secret, payload string) string {
	p := base64.RawURLEncoding.EncodeToString([]byte(payload))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(p))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) + "." + p
}

func TestParseSignedRequest(t *testing.T) {
	c := New("app", "s3cret", "", "")
	id, err := c.ParseSignedRequest(signedRequest("s3cret", `{"algorithm":"HMAC-SHA256","user_id":"218471","issued_at":1}`))
	if err != nil || id != "218471" {
		t.Fatal(id, err)
	}
	for name, sr := range map[string]string{
		"other secret": signedRequest("nope", `{"algorithm":"HMAC-SHA256","user_id":"1"}`),
		"no user":      signedRequest("s3cret", `{"algorithm":"HMAC-SHA256"}`),
		"other algo":   signedRequest("s3cret", `{"algorithm":"none","user_id":"1"}`),
		"garbage":      "abc",
		"empty":        "",
	} {
		if _, err := c.ParseSignedRequest(sr); !errors.Is(err, ErrSignedRequest) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
