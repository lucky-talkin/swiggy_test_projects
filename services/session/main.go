package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type claims struct {
	Subject      string `json:"sub"`
	Role         string `json:"role"`
	RestaurantID string `json:"restaurant_id,omitempty"`
	DriverID     string `json:"driver_id,omitempty"`
	IssuedAt     int64  `json:"iat"`
	ExpiresAt    int64  `json:"exp"`
}

type sessionResponse struct {
	AccessToken  string         `json:"access_token"`
	RefreshToken string         `json:"refresh_token"`
	TokenType    string         `json:"token_type"`
	ExpiresIn    int            `json:"expires_in"`
	User         map[string]string `json:"user"`
}

type server struct {
	db     *pgxpool.Pool
	secret []byte
	auth   string
	client *http.Client
}

func main() {
	ctx := context.Background()
	db, err := pgxpool.New(ctx, env("DATABASE_URL", "postgres://food:food@localhost:5432/food_delivery?sslmode=disable"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	if err = db.Ping(ctx); err != nil {
		log.Fatal(err)
	}
	_, err = db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS auth_sessions (
			session_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			user_id TEXT NOT NULL,
			role TEXT NOT NULL,
			restaurant_id TEXT,
			driver_id TEXT,
			refresh_hash TEXT NOT NULL UNIQUE,
			expires_at TIMESTAMPTZ NOT NULL,
			revoked_at TIMESTAMPTZ,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`)
	if err != nil {
		log.Fatal(err)
	}
	secret := env("JWT_SECRET", "")
	if len(secret) < 32 {
		log.Fatal("JWT_SECRET must contain at least 32 characters")
	}
	s := &server{
		db: db, secret: []byte(secret),
		auth: strings.TrimRight(env("USER_AUTH_URL", "http://user-auth:8081"), "/"),
		client: &http.Client{Timeout: 8 * time.Second},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		write(w, 200, map[string]string{"service": "session", "status": "ok"})
	})
	mux.HandleFunc("POST /v1/sessions/login", s.login)
	mux.HandleFunc("POST /v1/sessions/register", s.register)
	mux.HandleFunc("POST /v1/sessions/refresh", s.refresh)
	mux.HandleFunc("POST /v1/sessions/logout", s.logout)
	port := env("PORT", "8089")
	log.Printf("session listening on :%s", port)
	log.Fatal((&http.Server{Addr: ":" + port, Handler: mux, ReadHeaderTimeout: 5 * time.Second}).ListenAndServe())
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	s.proxyAuth(w, r, "/v1/auth/login")
}

func (s *server) register(w http.ResponseWriter, r *http.Request) {
	s.proxyAuth(w, r, "/v1/auth/register")
}

func (s *server) proxyAuth(w http.ResponseWriter, r *http.Request, path string) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		fail(w, 400, "invalid request body")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.auth+path, strings.NewReader(string(body)))
	if err != nil {
		fail(w, 500, "could not reach authentication service")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		fail(w, 502, "authentication service is unavailable")
		return
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(raw)
		return
	}
	var issued struct {
		AccessToken string            `json:"access_token"`
		User        map[string]string `json:"user"`
	}
	if json.Unmarshal(raw, &issued) != nil || issued.AccessToken == "" || issued.User["user_id"] == "" {
		fail(w, 502, "authentication service returned an incomplete response")
		return
	}
	c := claims{Subject: issued.User["user_id"], Role: issued.User["role"], RestaurantID: issued.User["restaurant_id"], DriverID: issued.User["driver_id"]}
	refresh, err := s.store(r.Context(), c)
	if err != nil {
		fail(w, 500, "could not start session")
		return
	}
	write(w, 200, sessionResponse{
		AccessToken: issued.AccessToken, RefreshToken: refresh, TokenType: "Bearer", ExpiresIn: 900, User: issued.User,
	})
}

func (s *server) refresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.RefreshToken) == "" {
		fail(w, 400, "refresh_token is required")
		return
	}
	var c claims
	err := s.db.QueryRow(r.Context(), `
		UPDATE auth_sessions SET revoked_at = NOW()
		WHERE refresh_hash = $1 AND revoked_at IS NULL AND expires_at > NOW()
		RETURNING user_id, role, COALESCE(restaurant_id,''), COALESCE(driver_id,'')`, hashToken(req.RefreshToken)).
		Scan(&c.Subject, &c.Role, &c.RestaurantID, &c.DriverID)
	if err != nil {
		fail(w, 401, "session expired, sign in again")
		return
	}
	next, err := s.store(r.Context(), c)
	if err != nil {
		fail(w, 500, "could not refresh session")
		return
	}
	access := signToken(s.secret, c, 15*time.Minute)
	write(w, 200, sessionResponse{
		AccessToken: access, RefreshToken: next, TokenType: "Bearer", ExpiresIn: 900,
		User: map[string]string{"user_id": c.Subject, "role": c.Role, "restaurant_id": c.RestaurantID, "driver_id": c.DriverID},
	})
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.RefreshToken != "" {
		_, _ = s.db.Exec(r.Context(), `UPDATE auth_sessions SET revoked_at = NOW() WHERE refresh_hash = $1 AND revoked_at IS NULL`, hashToken(req.RefreshToken))
	}
	write(w, 200, map[string]string{"status": "signed_out"})
}

func (s *server) store(ctx context.Context, c claims) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	_, err := s.db.Exec(ctx, `INSERT INTO auth_sessions(user_id, role, restaurant_id, driver_id, refresh_hash, expires_at)
		VALUES ($1,$2,NULLIF($3,''),NULLIF($4,''),$5,$6)`,
		c.Subject, c.Role, c.RestaurantID, c.DriverID, hashToken(token), time.Now().Add(30*24*time.Hour))
	return token, err
}

func signToken(secret []byte, c claims, ttl time.Duration) string {
	now := time.Now()
	c.IssuedAt = now.Unix()
	c.ExpiresAt = now.Add(ttl).Unix()
	h, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	p, _ := json.Marshal(c)
	unsigned := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(p)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(unsigned))
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		fail(w, 400, "invalid request body")
		return false
	}
	return true
}
func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, msg string) {
	write(w, status, map[string]string{"error": msg})
}
func env(k, f string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return f
}
