package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type issueRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Portal   string `json:"portal"` // customer | restaurant | driver
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

type sessionResponse struct {
	AccessToken      string          `json:"access_token"`
	TokenType        string          `json:"token_type"`
	ExpiresIn        int             `json:"expires_in"`
	RefreshToken     string          `json:"refresh_token"`
	RefreshExpiresIn int64           `json:"refresh_expires_in"`
	User             sessionUserInfo `json:"user"`
}

type sessionUserInfo struct {
	UserID       string `json:"user_id"`
	Role         string `json:"role"`
	RestaurantID string `json:"restaurant_id,omitempty"`
	DriverID     string `json:"driver_id,omitempty"`
}

// handleIssue verifies credentials against auth_accounts and opens a new
// session: a 15-minute access token plus a 30-day rotating refresh token.
func (s *server) handleIssue(w http.ResponseWriter, r *http.Request) {
	var req issueRequest
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Email) == "" || req.Password == "" || strings.TrimSpace(req.Portal) == "" {
		fail(w, 400, "VALIDATION_ERROR", "email, password and portal are required")
		return
	}

	c, err := s.authenticate(r.Context(), req.Email, req.Password, req.Portal)
	if err != nil {
		fail(w, 401, "UNAUTHORIZED", err.Error())
		return
	}

	token, tokenHash, err := newRefreshToken()
	if err != nil {
		fail(w, 500, "TOKEN_ERROR", "could not create session")
		return
	}
	if err = s.store.SaveRefreshToken(r.Context(), tokenHash, c.Subject, time.Now().Add(refreshTokenTTL)); err != nil {
		fail(w, 500, "DATABASE_ERROR", "could not store session")
		return
	}

	accessToken, err := s.signAccessToken(c)
	if err != nil {
		fail(w, 500, "TOKEN_ERROR", "could not sign token")
		return
	}

	write(w, 200, sessionResponse{
		AccessToken:      accessToken,
		TokenType:        "Bearer",
		ExpiresIn:        int(accessTokenTTL.Seconds()),
		RefreshToken:     token,
		RefreshExpiresIn: int64(refreshTokenTTL.Seconds()),
		User: sessionUserInfo{
			UserID:       c.Subject,
			Role:         c.Role,
			RestaurantID: c.RestaurantID,
			DriverID:     c.DriverID,
		},
	})
}

// handleRefresh validates the presented refresh token and rotates it:
// the old token becomes invalid immediately and a new one is returned.
func (s *server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.RefreshToken) == "" {
		fail(w, 400, "VALIDATION_ERROR", "refresh_token is required")
		return
	}

	presentedHash := hashToken(req.RefreshToken)
	rt, err := s.store.GetRefreshToken(r.Context(), presentedHash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			fail(w, 401, "INVALID_REFRESH_TOKEN", "refresh token is not recognised")
		} else {
			fail(w, 500, "DATABASE_ERROR", "could not validate refresh token")
		}
		return
	}
	if time.Now().After(rt.ExpiresAt) {
		_ = s.store.DeleteRefreshToken(r.Context(), presentedHash)
		fail(w, 401, "REFRESH_TOKEN_EXPIRED", "refresh token has expired; sign in again")
		return
	}

	newToken, newHash, err := newRefreshToken()
	if err != nil {
		fail(w, 500, "TOKEN_ERROR", "could not refresh session")
		return
	}
	expiresAt := time.Now().Add(refreshTokenTTL)
	if err = s.store.RotateRefreshToken(r.Context(), presentedHash, newHash, rt.UserID, expiresAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			fail(w, 401, "INVALID_REFRESH_TOKEN", "refresh token was already used")
		} else {
			fail(w, 500, "DATABASE_ERROR", "could not rotate refresh token")
		}
		return
	}

	// Claims are rebuilt from the database so a role change or deleted
	// account takes effect at the next refresh, not 30 days later.
	c, err := s.claimsForUser(r.Context(), rt.UserID)
	if err != nil {
		fail(w, 401, "ACCOUNT_NOT_FOUND", "account no longer exists")
		return
	}
	accessToken, err := s.signAccessToken(c)
	if err != nil {
		fail(w, 500, "TOKEN_ERROR", "could not sign token")
		return
	}

	write(w, 200, sessionResponse{
		AccessToken:      accessToken,
		TokenType:        "Bearer",
		ExpiresIn:        int(accessTokenTTL.Seconds()),
		RefreshToken:     newToken,
		RefreshExpiresIn: int64(refreshTokenTTL.Seconds()),
		User: sessionUserInfo{
			UserID:       c.Subject,
			Role:         c.Role,
			RestaurantID: c.RestaurantID,
			DriverID:     c.DriverID,
		},
	})
}

// handleRevoke invalidates the presented refresh token. It always reports
// success for unknown tokens so the endpoint cannot be used to enumerate
// valid sessions.
func (s *server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.RefreshToken) == "" {
		fail(w, 400, "VALIDATION_ERROR", "refresh_token is required")
		return
	}
	if err := s.store.DeleteRefreshToken(r.Context(), hashToken(req.RefreshToken)); err != nil {
		fail(w, 500, "DATABASE_ERROR", "could not revoke session")
		return
	}
	write(w, 200, map[string]string{"status": "revoked"})
}

// claimsForUser reloads role and portal identity from auth_accounts.
func (s *server) claimsForUser(ctx context.Context, userID string) (claims, error) {
	var c claims
	err := s.db.QueryRow(ctx, `
		SELECT user_id::text, role, COALESCE(restaurant_id,''), COALESCE(driver_id,'')
		FROM auth_accounts WHERE user_id = $1`, userID,
	).Scan(&c.Subject, &c.Role, &c.RestaurantID, &c.DriverID)
	if err != nil {
		return claims{}, err
	}
	now := time.Now()
	c.IssuedAt = now.Unix()
	c.ExpiresAt = now.Add(accessTokenTTL).Unix()
	return c, nil
}
