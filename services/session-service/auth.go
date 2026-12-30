package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

const (
	accessTokenTTL  = 15 * time.Minute
	refreshTokenTTL = 30 * 24 * time.Hour
)

// Claims mirror the shape user-auth issues so access tokens from this
// service are accepted by order-api, restaurant-ops and driver-ops.
type claims struct {
	Subject      string `json:"sub"`
	Role         string `json:"role"`
	RestaurantID string `json:"restaurant_id,omitempty"`
	DriverID     string `json:"driver_id,omitempty"`
	IssuedAt     int64  `json:"iat"`
	ExpiresAt    int64  `json:"exp"`
}

type server struct {
	db     *pgxpool.Pool
	store  Store
	secret []byte
}

func (s *server) signAccessToken(c claims) (string, error) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	unsigned := header + "." + base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(unsigned))
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// newRefreshToken returns a 256-bit cryptographically random token plus its
// SHA-256 hash, which is the only form persisted to the database.
func newRefreshToken() (token string, hash string, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(token))
	return token, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// hashToken hashes a presented refresh token for lookup by primary key.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// authenticate checks email/password against the auth_accounts table owned
// by user-auth. The portal parameter restricts which roles may open a
// session, matching user-auth's login behaviour.
func (s *server) authenticate(ctx context.Context, email, password, portal string) (claims, error) {
	var c claims
	var hash string
	err := s.db.QueryRow(ctx, `
		SELECT user_id::text, role, COALESCE(restaurant_id,''), COALESCE(driver_id,''), password_hash
		FROM auth_accounts WHERE email = $1`,
		strings.ToLower(strings.TrimSpace(email)),
	).Scan(&c.Subject, &c.Role, &c.RestaurantID, &c.DriverID, &hash)
	if err != nil {
		return claims{}, errors.New("invalid email or password")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return claims{}, errors.New("invalid email or password")
	}
	expected := map[string]string{
		"customer": "CUSTOMER", "restaurant": "RESTAURANT", "driver": "DRIVER",
	}[strings.ToLower(strings.TrimSpace(portal))]
	if expected == "" || c.Role != expected {
		return claims{}, errors.New("this account cannot access that portal")
	}
	now := time.Now()
	c.IssuedAt = now.Unix()
	c.ExpiresAt = now.Add(accessTokenTTL).Unix()
	return c, nil
}
