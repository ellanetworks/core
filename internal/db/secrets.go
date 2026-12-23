// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
)

const (
	cipherIDSize    = 16
	staleKeyRetries = 2

	keyringTableExistsSQL = "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = '" + EncryptionKeyringTableName + "'"
	liveTermSQL           = "SELECT COUNT(*) FROM " + EncryptionTermsTableName + " WHERE term = ?"
)

var (
	ErrStaleDataKey  = errors.New("a secret is encrypted under a data key the cluster no longer uses")
	ErrUndecryptable = errors.New("the stored secret cannot be decrypted")
	ErrPrunedDataKey = errors.New("the stored secret is encrypted under a data key the cluster removed")
)

var undecryptableReads = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "app_encryption_undecryptable_reads_total",
	Help: "Reads of a stored secret that could not be decrypted.",
})

type plaintextRefusedError struct {
	err error
}

func (e *plaintextRefusedError) Error() string { return e.err.Error() }

func (e *plaintextRefusedError) Unwrap() error { return e.err }

func (e *plaintextRefusedError) Is(target error) bool { return target == ErrStaleDataKey }

func plaintextRefused(err error) error {
	return &plaintextRefusedError{err: err}
}

type secretColumn struct {
	Table  string
	Column string
	RowKey string
}

var (
	permanentKeyColumn    = secretColumn{SubscribersTableName, "permanentKey", "id"}
	opcColumn             = secretColumn{SubscribersTableName, "opc", "id"}
	operatorCodeColumn    = secretColumn{OperatorTableName, "operatorCode", ""}
	homeNetworkKeyColumn  = secretColumn{HomeNetworkKeysTableName, "private_key", "id"}
	jwtSecretColumn       = secretColumn{JWTSecretTableName, "secret", ""}
	clientSecretColumn    = secretColumn{OIDCSettingsTableName, "clientSecret", ""}
	seppCAKeyColumn       = secretColumn{SEPPCATableName, "keyPEM", ""}
	seppIdentityKeyColumn = secretColumn{SEPPIdentitiesTableName, "keyPEM", "seppID"}
	joinHMACColumn        = secretColumn{ClusterJoinHMACTableName, "hmacKey", ""}
	bgpPasswordColumn     = secretColumn{BGPPeersTableName, "password", "cipherID"}
)

var secretColumns = []secretColumn{
	permanentKeyColumn,
	opcColumn,
	operatorCodeColumn,
	homeNetworkKeyColumn,
	jwtSecretColumn,
	clientSecretColumn,
	seppCAKeyColumn,
	seppIdentityKeyColumn,
	joinHMACColumn,
	bgpPasswordColumn,
}

func (c secretColumn) at(row string) encryption.Location {
	return encryption.Location{Table: c.Table, Column: c.Column, Row: row}
}

func (c secretColumn) String() string {
	return c.Table + "." + c.Column
}

func cipherIDRow(cipherID []byte) string {
	return hex.EncodeToString(cipherID)
}

func newCipherID() []byte {
	id := make([]byte, cipherIDSize)
	_, _ = rand.Read(id)

	return id
}

func (db *Database) keys() *encryption.Keys {
	if db.clusterKeys == nil {
		return nil
	}

	return db.clusterKeys.Keys()
}

func (db *Database) EncryptionUnlocked() bool {
	keys := db.keys()

	return keys != nil && keys.Unlocked()
}

const (
	encryptionUnknown uint64 = iota
	encryptionOff
	encryptionOn
)

type encryptionState struct {
	generation atomic.Uint64
	cached     atomic.Uint64
}

func (s *encryptionState) invalidate() {
	s.generation.Add(1)
}

func (s *encryptionState) load() (uint64, uint64) {
	generation := s.generation.Load()
	cached := s.cached.Load()

	if cached>>2 != generation {
		return generation, encryptionUnknown
	}

	return generation, cached & 3
}

func (s *encryptionState) store(generation, state uint64) {
	s.cached.Store(generation<<2 | state)
}

func (db *Database) encryptionInitialized(ctx context.Context) (bool, error) {
	generation, state := db.encryption.load()
	if state != encryptionUnknown {
		return state == encryptionOn, nil
	}

	on, err := db.readEncryptionInitialized(ctx)
	if err != nil {
		return false, err
	}

	state = encryptionOff
	if on {
		state = encryptionOn
	}

	db.encryption.store(generation, state)

	return on, nil
}

func (db *Database) readEncryptionInitialized(ctx context.Context) (bool, error) {
	if errors.Is(db.checkOpSchema(encryptionSchema), ErrMigrationPending) {
		return false, nil
	}

	var keyrings int
	if err := db.reader().QueryRowContext(ctx, countEncryptionKeyringSQL).Scan(&keyrings); err != nil {
		return false, fmt.Errorf("read the keyring: %w", err)
	}

	return keyrings > 0, nil
}

func (db *Database) requireUnlocked(ctx context.Context) error {
	on, err := db.encryptionInitialized(ctx)
	if err != nil || !on {
		return err
	}

	if keys := db.keys(); keys == nil || !keys.Unlocked() {
		return encryption.ErrLocked
	}

	return nil
}

type sealer struct {
	keys *encryption.Keys
	on   bool
}

func (db *Database) sealer(ctx context.Context) (sealer, error) {
	on, err := db.encryptionInitialized(ctx)
	if err != nil {
		return sealer{}, err
	}

	return sealer{keys: db.keys(), on: on}, nil
}

func (s sealer) seal(plaintext []byte, loc encryption.Location) ([]byte, error) {
	if !s.on || len(plaintext) == 0 {
		return plaintext, nil
	}

	if s.keys == nil {
		return nil, fmt.Errorf("encrypt %s.%s: %w", loc.Table, loc.Column, encryption.ErrLocked)
	}

	sealed, err := s.keys.Encrypt(plaintext, loc)
	if err != nil {
		return nil, fmt.Errorf("encrypt %s.%s: %w", loc.Table, loc.Column, err)
	}

	return sealed, nil
}

func (s sealer) sealText(plaintext string, loc encryption.Location) (string, []byte, error) {
	if !s.on || plaintext == "" {
		return plaintext, nil, nil
	}

	sealed, err := s.seal([]byte(plaintext), loc)
	if err != nil {
		return "", nil, err
	}

	return "", sealed, nil
}

func (db *Database) withSealer(ctx context.Context, write func(s sealer) error) error {
	for attempt := 0; ; attempt++ {
		s, err := db.sealer(ctx)
		if err != nil {
			return err
		}

		err = write(s)
		if !errors.Is(err, ErrStaleDataKey) || attempt == staleKeyRetries || db.clusterKeys == nil {
			return err
		}

		db.encryption.invalidate()

		if reloadErr := db.clusterKeys.Unlock(ctx); reloadErr != nil {
			return err
		}
	}
}

type secretRead int

const (
	requireSecret secretRead = iota
	omitUndecryptable
	omitUnavailable
)

func (db *Database) openSecret(ctx context.Context, stored []byte, loc encryption.Location, mode secretRead) ([]byte, bool, error) {
	if len(stored) == 0 {
		return stored, true, nil
	}

	on, err := db.encryptionInitialized(ctx)
	if err != nil {
		return nil, false, err
	}

	if !on {
		return stored, true, nil
	}

	_, termErr := encryption.Term(stored)
	if termErr != nil && db.migratingPlaintext(ctx, termErr) {
		return stored, true, nil
	}

	var plaintext []byte

	err = termErr
	if err == nil {
		plaintext, err = db.decrypt(stored, loc)
	}

	if err == nil {
		return plaintext, true, nil
	}

	kind := secretFailure(err)

	switch {
	case kind == encryption.ErrLocked && mode == omitUnavailable:
		return nil, false, nil
	case !undecryptable(kind) && !errors.Is(kind, encryption.ErrNotEncrypted):
		return nil, false, fmt.Errorf("decrypt %s.%s: %w", loc.Table, loc.Column, kind)
	}

	undecryptableReads.Inc()
	logger.DBLog.Warn("A stored secret cannot be decrypted", zap.String("table", loc.Table), zap.String("column", loc.Column),
		zap.String("row", loc.Row), zap.String("reason", kind.Error()))

	if mode == requireSecret {
		return nil, false, fmt.Errorf("%w: %s.%s: %w", ErrUndecryptable, loc.Table, loc.Column, kind)
	}

	return nil, false, nil
}

var (
	errSecretUnreadable = errors.New("the stored secret cannot be read")

	secretFailures = []error{
		ErrPrunedDataKey,
		encryption.ErrLocked,
		encryption.ErrNotEncrypted,
		encryption.ErrUnsupportedVersion,
		encryption.ErrMalformed,
		encryption.ErrAuthentication,
		encryption.ErrInvalidLocation,
	}
)

func secretFailure(err error) error {
	for _, kind := range secretFailures {
		if errors.Is(err, kind) {
			return kind
		}
	}

	return errSecretUnreadable
}

func (db *Database) openText(ctx context.Context, stored []byte, loc encryption.Location, mode secretRead) (string, bool, error) {
	plaintext, ok, err := db.openSecret(ctx, stored, loc, mode)

	return string(plaintext), ok, err
}

func (db *Database) decrypt(stored []byte, loc encryption.Location) ([]byte, error) {
	keys := db.keys()
	if keys == nil {
		return nil, encryption.ErrLocked
	}

	plaintext, err := keys.Decrypt(stored, loc)
	if errors.Is(err, encryption.ErrUnknownTerm) && prunedTerm(keys, stored) {
		return nil, fmt.Errorf("%w: %w", ErrPrunedDataKey, err)
	}

	if errors.Is(err, encryption.ErrUnknownTerm) {
		return nil, fmt.Errorf("%w: %w", encryption.ErrLocked, err)
	}

	return plaintext, err
}

func undecryptable(err error) bool {
	return errors.Is(err, encryption.ErrAuthentication) || errors.Is(err, encryption.ErrMalformed) ||
		errors.Is(err, encryption.ErrUnsupportedVersion) || errors.Is(err, ErrPrunedDataKey)
}

func prunedTerm(keys *encryption.Keys, stored []byte) bool {
	term, err := encryption.Term(stored)
	if err != nil {
		return false
	}

	terms, err := keys.Terms()

	return err == nil && len(terms) > 0 && term < terms[0]
}

func keyringExists(ctx context.Context, q querier) (bool, error) {
	var tables int
	if err := q.QueryRowContext(ctx, keyringTableExistsSQL).Scan(&tables); err != nil {
		return false, fmt.Errorf("read the keyring: %w", err)
	}

	if tables == 0 {
		return false, nil
	}

	var keyrings int
	if err := q.QueryRowContext(ctx, countEncryptionKeyringSQL).Scan(&keyrings); err != nil {
		return false, fmt.Errorf("read the keyring: %w", err)
	}

	return keyrings > 0, nil
}

func requireSealed(ctx context.Context, q querier, value []byte, c secretColumn) error {
	term, err := encryption.Term(value)
	if err != nil {
		return plaintextRefused(fmt.Errorf("the %s is not encrypted: %w", c, err))
	}

	var live int
	if err := q.QueryRowContext(ctx, liveTermSQL, term).Scan(&live); err != nil {
		return fmt.Errorf("read the data key terms: %w", err)
	}

	if live == 0 {
		return fmt.Errorf("%w: the %s uses the data key term %d", ErrStaleDataKey, c, term)
	}

	return nil
}

func requireKeyring(ctx context.Context, q querier) error {
	on, err := keyringExists(ctx, q)
	if err != nil {
		return err
	}

	if !on {
		return invalidCommand(errors.New("the command carries encrypted secrets, but the cluster has no encryption keys"))
	}

	return nil
}

func storedText(ctx context.Context, q querier, plaintext string, sealed []byte, c secretColumn) (any, error) {
	on, err := keyringExists(ctx, q)
	if err != nil {
		return nil, err
	}

	switch {
	case !on && sealed != nil:
		return nil, invalidCommand(fmt.Errorf("the %s is encrypted, but the cluster has no encryption keys", c))
	case !on:
		return plaintext, nil
	case plaintext != "":
		return nil, plaintextRefused(fmt.Errorf("the %s is not encrypted", c))
	case len(sealed) == 0:
		return "", nil
	}

	if err := requireSealed(ctx, q, sealed, c); err != nil {
		return nil, err
	}

	return sealed, nil
}

func storedBytes(ctx context.Context, q querier, value []byte, c secretColumn) ([]byte, error) {
	if len(value) == 0 {
		return value, nil
	}

	on, err := keyringExists(ctx, q)
	if err != nil || !on {
		return value, err
	}

	if err := requireSealed(ctx, q, value, c); err != nil {
		return nil, err
	}

	return value, nil
}
