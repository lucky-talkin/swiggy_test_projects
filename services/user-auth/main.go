package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

type tokenClaims struct {
	Subject      string `json:"sub"`
	Role         string `json:"role"`
	RestaurantID string `json:"restaurant_id,omitempty"`
	DriverID     string `json:"driver_id,omitempty"`
	IssuedAt     int64  `json:"iat"`
	ExpiresAt    int64  `json:"exp"`
}
type server struct {
	db     *pgxpool.Pool
	secret []byte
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
 CREATE TABLE IF NOT EXISTS auth_accounts(
  user_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  email TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL CHECK(role IN ('CUSTOMER','RESTAURANT','DRIVER','ADMIN')),
  restaurant_id TEXT,
  driver_id TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  CHECK((role <> 'RESTAURANT') OR restaurant_id IS NOT NULL),
  CHECK((role <> 'DRIVER') OR driver_id IS NOT NULL)
 );
 CREATE UNIQUE INDEX IF NOT EXISTS auth_accounts_restaurant_uq ON auth_accounts(restaurant_id) WHERE restaurant_id IS NOT NULL;
 CREATE UNIQUE INDEX IF NOT EXISTS auth_accounts_driver_uq ON auth_accounts(driver_id) WHERE driver_id IS NOT NULL;
 `)
	if err != nil {
		log.Fatal(err)
	}
	secret := env("JWT_SECRET", "")
	if len(secret) < 32 {
		log.Fatal("JWT_SECRET must contain at least 32 characters")
	}
	s := &server{db: db, secret: []byte(secret)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		write(w, 200, map[string]string{"service": "user-auth", "status": "ok"})
	})
	mux.HandleFunc("POST /v1/auth/register", s.registerCustomer)
	mux.HandleFunc("POST /v1/auth/login", s.login)
	mux.HandleFunc("POST /v1/auth/admin/accounts", s.provisionPortalAccount)
	port := env("PORT", "8081")
	log.Printf("user-auth listening on :%s", port)
	log.Fatal((&http.Server{Addr: ":" + port, Handler: mux, ReadHeaderTimeout: 5 * time.Second}).ListenAndServe())
}

func (s *server) registerCustomer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decode(w, r, &req) {
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	if !strings.Contains(req.Email, "@") || len(req.Password) < 10 || len(req.Password) > 72 {
		fail(w, 400, "email and password (10-72 characters) are required")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		fail(w, 500, "could not secure password")
		return
	}
	var c tokenClaims
	err = s.db.QueryRow(r.Context(), `INSERT INTO auth_accounts(email,password_hash,role) VALUES($1,$2,'CUSTOMER') RETURNING user_id::text,role`, req.Email, string(hash)).Scan(&c.Subject, &c.Role)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			fail(w, 409, "email is already registered")
		} else {
			fail(w, 500, "could not create account")
		}
		return
	}
	s.issue(w, c)
}
func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Portal   string `json:"portal"`
	}
	if !decode(w, r, &req) {
		return
	}
	var c tokenClaims
	var hash string
	err := s.db.QueryRow(r.Context(), `SELECT user_id::text,role,COALESCE(restaurant_id,''),COALESCE(driver_id,''),password_hash FROM auth_accounts WHERE email=$1`, strings.ToLower(strings.TrimSpace(req.Email))).Scan(&c.Subject, &c.Role, &c.RestaurantID, &c.DriverID, &hash)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		fail(w, 401, "invalid email or password")
		return
	}
	expected := map[string]string{"customer": "CUSTOMER", "restaurant": "RESTAURANT", "driver": "DRIVER"}[strings.ToLower(req.Portal)]
	if expected == "" || c.Role != expected {
		fail(w, 403, "this account cannot access that portal")
		return
	}
	s.issue(w, c)
}
func (s *server) provisionPortalAccount(w http.ResponseWriter, r *http.Request) {
	key := env("ADMIN_PROVISIONING_KEY", "")
	if key == "" || !hmac.Equal([]byte(r.Header.Get("X-Admin-Provisioning-Key")), []byte(key)) {
		fail(w, 401, "admin provisioning access denied")
		return
	}
	var req struct {
		Email        string `json:"email"`
		Password     string `json:"password"`
		Role         string `json:"role"`
		RestaurantID string `json:"restaurant_id"`
		DriverID     string `json:"driver_id"`
	}
	if !decode(w, r, &req) {
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	req.Role = strings.ToUpper(strings.TrimSpace(req.Role))
	if !strings.Contains(req.Email, "@") || len(req.Password) < 10 || len(req.Password) > 72 {
		fail(w, 400, "valid email and password (10-72 characters) are required")
		return
	}
	if req.Role != "RESTAURANT" && req.Role != "DRIVER" {
		fail(w, 400, "only RESTAURANT or DRIVER accounts can be provisioned")
		return
	}
	if req.Role == "DRIVER" {
		var exists bool
		err := s.db.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM drivers WHERE driver_id=$1)", req.DriverID).Scan(&exists)
		if err != nil || !exists {
			fail(w, 404, "driver does not exist")
			return
		}
	} else if strings.TrimSpace(req.RestaurantID) == "" {
		fail(w, 400, "restaurant_id is required")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		fail(w, 500, "could not secure password")
		return
	}
	var id string
	err = s.db.QueryRow(r.Context(), `INSERT INTO auth_accounts(email,password_hash,role,restaurant_id,driver_id) VALUES($1,$2,$3,NULLIF($4,''),NULLIF($5,'')) RETURNING user_id::text`, req.Email, string(hash), req.Role, req.RestaurantID, req.DriverID).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			fail(w, 409, "email or portal identity already has an account")
		} else {
			fail(w, 500, "could not create account")
		}
		return
	}
	write(w, 201, map[string]string{"user_id": id, "email": req.Email, "role": req.Role})
}
func (s *server) issue(w http.ResponseWriter, c tokenClaims) {
	now := time.Now()
	c.IssuedAt = now.Unix()
	c.ExpiresAt = now.Add(15 * time.Minute).Unix()
	h, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	p, _ := json.Marshal(c)
	unsigned := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(p)
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(unsigned))
	write(w, 200, map[string]any{"access_token": unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), "token_type": "Bearer", "expires_in": 900, "user": map[string]string{"user_id": c.Subject, "role": c.Role, "restaurant_id": c.RestaurantID, "driver_id": c.DriverID}})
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
