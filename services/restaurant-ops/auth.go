package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type portalClaims struct {
	Subject      string `json:"sub"`
	Role         string `json:"role"`
	RestaurantID string `json:"restaurant_id"`
	DriverID     string `json:"driver_id"`
	ExpiresAt    int64  `json:"exp"`
}

func (a *app) portalIdentity(w http.ResponseWriter, r *http.Request) (portalClaims, bool) {
	var c portalClaims
	token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	parts := strings.Split(token, ".")
	secret := env("JWT_SECRET", "")
	headerBytes, headerErr := base64.RawURLEncoding.DecodeString(parts[0])
	var header struct {
		Alg string `json:"alg"`
	}
	if headerErr != nil || json.Unmarshal(headerBytes, &header) != nil || header.Alg != "HS256" {
		fail(w, 401, "UNAUTHORIZED", "unsupported token algorithm")
		return c, false
	}
	if len(parts) != 3 || len(secret) < 32 {
		fail(w, 401, "UNAUTHORIZED", "valid bearer token required")
		return c, false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		fail(w, 401, "UNAUTHORIZED", "invalid access token")
		return c, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(payload, &c) != nil || c.Subject == "" || c.ExpiresAt <= time.Now().Unix() {
		fail(w, 401, "UNAUTHORIZED", "expired or invalid access token")
		return c, false
	}
	return c, true
}
