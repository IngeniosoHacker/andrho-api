package meta

import (
	"context"
	"net/url"
	"time"
)

// Granted lists the permissions the person granted (GET /me/permissions).
func (c *Client) Granted(ctx context.Context, userToken string) ([]string, error) {
	var res struct {
		Data []struct {
			Permission string `json:"permission"`
			Status     string `json:"status"`
		} `json:"data"`
	}
	if err := c.get(ctx, "me/permissions", url.Values{"access_token": {userToken}}, &res); err != nil {
		return nil, err
	}
	out := []string{}
	for _, p := range res.Data {
		if p.Status == "granted" {
			out = append(out, p.Permission)
		}
	}
	return out, nil
}

// Missing are the Scopes not in granted.
func Missing(granted []string) []string {
	have := map[string]bool{}
	for _, g := range granted {
		have[g] = true
	}
	out := []string{}
	for _, s := range Scopes {
		if !have[s] {
			out = append(out, s)
		}
	}
	return out
}

// TokenInfo is what Meta says about a token (GET /debug_token).
type TokenInfo struct {
	Valid bool
	// ExpiresAt: zero when it doesn't expire. DataAccessExpiresAt: when
	// AndRho stops reading the business's data unless they log in again
	// (90 days after the last login).
	ExpiresAt, DataAccessExpiresAt time.Time
}

func (c *Client) DebugToken(ctx context.Context, token string) (TokenInfo, error) {
	var res struct {
		Data struct {
			IsValid             bool  `json:"is_valid"`
			ExpiresAt           int64 `json:"expires_at"`
			DataAccessExpiresAt int64 `json:"data_access_expires_at"`
		} `json:"data"`
	}
	if err := c.get(ctx, "debug_token", url.Values{"input_token": {token}, "access_token": {c.AppID + "|" + c.AppSecret}}, &res); err != nil {
		return TokenInfo{}, err
	}
	ti := TokenInfo{Valid: res.Data.IsValid}
	if res.Data.ExpiresAt > 0 {
		ti.ExpiresAt = time.Unix(res.Data.ExpiresAt, 0)
	}
	if res.Data.DataAccessExpiresAt > 0 {
		ti.DataAccessExpiresAt = time.Unix(res.Data.DataAccessExpiresAt, 0)
	}
	return ti, nil
}
