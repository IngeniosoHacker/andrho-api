package meta

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// MeID is the app-scoped id of the person a user token belongs to.
func (c *Client) MeID(ctx context.Context, userToken string) (string, error) {
	var res struct {
		ID string `json:"id"`
	}
	err := c.get(ctx, "me", url.Values{"access_token": {userToken}, "fields": {"id"}}, &res)
	return res.ID, err
}

// ErrSignedRequest: the signed_request isn't Meta's (bad signature or form).
var ErrSignedRequest = errors.New("meta: invalid signed_request")

// ParseSignedRequest checks a signed_request (data deletion and deauthorize
// callbacks: "<sig>.<payload>", base64url, HMAC-SHA256 with the app secret)
// and returns the app-scoped user id it names.
func (c *Client) ParseSignedRequest(signed string) (string, error) {
	sigPart, payloadPart, ok := strings.Cut(signed, ".")
	if !ok || c.AppSecret == "" {
		return "", ErrSignedRequest
	}
	dec := base64.RawURLEncoding
	sig, err := dec.DecodeString(strings.TrimRight(sigPart, "="))
	if err != nil {
		return "", ErrSignedRequest
	}
	payload, err := dec.DecodeString(strings.TrimRight(payloadPart, "="))
	if err != nil {
		return "", ErrSignedRequest
	}
	mac := hmac.New(sha256.New, []byte(c.AppSecret))
	mac.Write([]byte(payloadPart))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return "", ErrSignedRequest
	}
	var data struct {
		Algorithm string `json:"algorithm"`
		UserID    string `json:"user_id"`
	}
	if json.Unmarshal(payload, &data) != nil || !strings.EqualFold(data.Algorithm, "HMAC-SHA256") || data.UserID == "" {
		return "", ErrSignedRequest
	}
	return data.UserID, nil
}
