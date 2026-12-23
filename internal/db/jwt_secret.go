// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
)

const JWTSecretTableName = "jwt_secret"

const (
	getJWTSecretSQL    = `SELECT secret FROM ` + JWTSecretTableName + ` WHERE singleton=TRUE`                                                                      // #nosec: G101
	upsertJWTSecretSQL = `INSERT INTO ` + JWTSecretTableName + ` (singleton, secret) VALUES (TRUE, ?) ON CONFLICT(singleton) DO UPDATE SET secret=excluded.secret` // #nosec: G101
)

const countJWTSecretSQL = `SELECT COUNT(*) FROM ` + JWTSecretTableName + ` WHERE singleton=TRUE`

type JWTSecret struct {
	Secret []byte
}

// InitializeJWTSecret generates and stores a JWT secret if one does not already exist.
// If a secret already exists, this is a no-op.
func (db *Database) InitializeJWTSecret(ctx context.Context) error {
	exists, err := db.jwtSecretExists(ctx)
	if err != nil {
		return fmt.Errorf("failed to check for existing JWT secret: %w", err)
	}

	if exists {
		return nil
	}

	secret := make([]byte, jwtSecretSize)
	if _, err := rand.Read(secret); err != nil {
		return fmt.Errorf("failed to generate JWT secret: %w", err)
	}

	return db.SetJWTSecret(ctx, secret)
}

func (db *Database) jwtSecretExists(ctx context.Context) (bool, error) {
	n, err := queryCount(ctx, db.reader(), countJWTSecretSQL)
	if err != nil {
		return false, fmt.Errorf("query failed: %w", err)
	}

	return n > 0, nil
}

func (db *Database) GetJWTSecret(ctx context.Context) (_ []byte, err error) {
	ctx, finish := startDBQuery(ctx, JWTSecretTableName, "SELECT")
	defer func() { finish(err) }()

	var row JWTSecret

	err = db.reader().QueryRowContext(ctx, getJWTSecretSQL).Scan(&row.Secret)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	secret, _, err := db.openSecret(ctx, row.Secret, jwtSecretColumn.at(""), requireSecret)
	if err != nil {
		return nil, err
	}

	return secret, nil
}

func (db *Database) SetJWTSecret(ctx context.Context, secret []byte) (err error) {
	ctx, finish := startDBQuery(ctx, JWTSecretTableName, "UPSERT")
	defer func() { finish(err) }()

	return db.withSealer(ctx, func(s sealer) error {
		sealed, err := s.seal(secret, jwtSecretColumn.at(""))
		if err != nil {
			return err
		}

		_, err = opSetJWTSecret.Invoke(ctx, db, &bytesPayload{Value: sealed})

		return err
	})
}

// RotateJWTSecret atomically updates the JWT secret and deletes all sessions
// within a single transaction. If either operation fails, both are rolled back.
func (db *Database) RotateJWTSecret(ctx context.Context, newSecret []byte) (err error) {
	ctx, finish := startDBQuery(ctx, JWTSecretTableName, "ROTATE")
	defer func() { finish(err) }()

	return db.withSealer(ctx, func(s sealer) error {
		sealed, err := s.seal(newSecret, jwtSecretColumn.at(""))
		if err != nil {
			return err
		}

		_, err = opRotateJWTSecret.Invoke(ctx, db, &bytesPayload{Value: sealed})

		return err
	})
}
