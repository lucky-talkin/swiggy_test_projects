package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	ctx := context.Background()
	dbURL := env("DATABASE_URL", "postgres://food:food@localhost:5432/food_delivery?sslmode=disable")
	db, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	if err = db.Ping(ctx); err != nil {
		log.Fatal(err)
	}

	// Refresh tokens are stored hashed so a database leak does not
	// hand out usable session tokens.
	if _, err = db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS refresh_tokens (
			token_hash TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			expires_at TIMESTAMPTZ NOT NULL
		);
		CREATE INDEX IF NOT EXISTS refresh_tokens_user_idx ON refresh_tokens(user_id);
	`); err != nil {
		log.Fatal(err)
	}

	secret := env("JWT_SECRET", "")
	if len(secret) < 32 {
		log.Fatal("JWT_SECRET must be set and at least 32 characters long")
	}

	store := NewPostgresStore(db)
	s := &server{db: db, store: store, secret: []byte(secret)}

	// Periodically purge expired refresh tokens.
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		for range ticker.C {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := store.DeleteExpired(cleanupCtx); err != nil {
				log.Printf("refresh token cleanup failed: %v", err)
			}
			cancel()
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		write(w, 200, map[string]string{"service": "session-service", "status": "ok"})
	})
	mux.HandleFunc("POST /v1/session/issue", s.handleIssue)
	mux.HandleFunc("POST /v1/session/refresh", s.handleRefresh)
	mux.HandleFunc("POST /v1/session/revoke", s.handleRevoke)

	port := env("PORT", "8089")
	log.Printf("session-service listening on :%s", port)
	log.Fatal((&http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}).ListenAndServe())
}

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, msg string) {
	write(w, status, map[string]string{"error": code, "message": msg})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		fail(w, 400, "INVALID_JSON", "invalid request body")
		return false
	}
	return true
}

func env(k, f string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return f
}
