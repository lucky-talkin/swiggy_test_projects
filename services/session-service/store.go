package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store interface {
	SaveRefreshToken(ctx context.Context, tokenHash, userID string, expiresAt time.Time) error
	GetRefreshToken(ctx context.Context, tokenHash string) (*RefreshToken, error)
	DeleteRefreshToken(ctx context.Context, tokenHash string) error
	// RotateRefreshToken atomically deletes the presented token and
	// inserts the replacement, so a refresh token is single-use.
	RotateRefreshToken(ctx context.Context, oldTokenHash, newTokenHash, userID string, expiresAt time.Time) error
	DeleteExpired(ctx context.Context) error
}

type RefreshToken struct {
	TokenHash string
	UserID    string
	ExpiresAt time.Time
}

type postgresStore struct {
	db *pgxpool.Pool
}

func NewPostgresStore(db *pgxpool.Pool) Store {
	return &postgresStore{db: db}
}

func (s *postgresStore) SaveRefreshToken(ctx context.Context, tokenHash, userID string, expiresAt time.Time) error {
	_, err := s.db.Exec(ctx,
		"INSERT INTO refresh_tokens (token_hash, user_id, expires_at) VALUES ($1, $2, $3)",
		tokenHash, userID, expiresAt)
	return err
}

func (s *postgresStore) GetRefreshToken(ctx context.Context, tokenHash string) (*RefreshToken, error) {
	var rt RefreshToken
	err := s.db.QueryRow(ctx,
		"SELECT token_hash, user_id, expires_at FROM refresh_tokens WHERE token_hash = $1",
		tokenHash).Scan(&rt.TokenHash, &rt.UserID, &rt.ExpiresAt)
	if err != nil {
		return nil, err
	}
	return &rt, nil
}

func (s *postgresStore) DeleteRefreshToken(ctx context.Context, tokenHash string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM refresh_tokens WHERE token_hash = $1", tokenHash)
	return err
}

func (s *postgresStore) RotateRefreshToken(ctx context.Context, oldTokenHash, newTokenHash, userID string, expiresAt time.Time) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Lock the row so two concurrent refreshes cannot both rotate it.
	tag, err := tx.Exec(ctx, "DELETE FROM refresh_tokens WHERE token_hash = $1", oldTokenHash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	if _, err = tx.Exec(ctx,
		"INSERT INTO refresh_tokens (token_hash, user_id, expires_at) VALUES ($1, $2, $3)",
		newTokenHash, userID, expiresAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *postgresStore) DeleteExpired(ctx context.Context) error {
	_, err := s.db.Exec(ctx, "DELETE FROM refresh_tokens WHERE expires_at < NOW()")
	return err
}
