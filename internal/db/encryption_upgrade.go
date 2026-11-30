// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

type KeyringState int

const (
	KeyringAbsent KeyringState = iota
	KeyringMigrating
	KeyringEnabled
)

const (
	verifyBatch = 500

	getKeyringStateAndIDSQL = "SELECT state, keyringID FROM " + EncryptionKeyringTableName + " WHERE id = 1"
	completeMigrationSQL    = "UPDATE " + EncryptionKeyringTableName + " SET state = '" + keyringStateEnabled + "' WHERE id = 1"

	plaintextWhereSQLFmt    = "length(CAST(%[1]s AS BLOB)) > 0 AND NOT (typeof(%[1]s) = 'blob' AND length(%[1]s) >= ? AND substr(%[1]s, 1, 2) = x'E101')"
	plaintextCountSQLFmt    = "SELECT COUNT(*) FROM %s WHERE %s"
	plaintextSingleSQLFmt   = "SELECT CAST(%s AS BLOB) FROM %s WHERE %s"
	encryptPlainRowSQLFmt   = "UPDATE %[1]s SET %[2]s = ? WHERE %[3]s = ? AND CAST(%[2]s AS BLOB) = ?"
	encryptPlainSingleSQLFm = "UPDATE %[1]s SET %[2]s = ? WHERE CAST(%[2]s AS BLOB) = ?"
	verifySingleSQLFmt      = "SELECT CAST(%[1]s AS BLOB) FROM %[2]s WHERE length(CAST(%[1]s AS BLOB)) > 0"

	localPlaintextBGPSQLFmt = "SELECT id, CAST(password AS BLOB) FROM " + BGPPeersTableName + " WHERE %s ORDER BY id"
	encryptLocalBGPSQL      = "UPDATE " + BGPPeersTableName + " SET password = ?, cipherID = ? WHERE id = ? AND CAST(password AS BLOB) = ?"
)

const (
	plaintextPermanentKeysSQL    = "SELECT id, CAST(permanentKey AS BLOB) FROM " + SubscribersTableName + " WHERE length(CAST(permanentKey AS BLOB)) > 0 AND NOT (typeof(permanentKey) = 'blob' AND length(permanentKey) >= ? AND substr(permanentKey, 1, 2) = x'E101') ORDER BY id LIMIT ?"
	plaintextOPcsSQL             = "SELECT id, CAST(opc AS BLOB) FROM " + SubscribersTableName + " WHERE length(CAST(opc AS BLOB)) > 0 AND NOT (typeof(opc) = 'blob' AND length(opc) >= ? AND substr(opc, 1, 2) = x'E101') ORDER BY id LIMIT ?"
	plaintextHomeNetworkKeysSQL  = "SELECT id, CAST(private_key AS BLOB) FROM " + HomeNetworkKeysTableName + " WHERE length(CAST(private_key AS BLOB)) > 0 AND NOT (typeof(private_key) = 'blob' AND length(private_key) >= ? AND substr(private_key, 1, 2) = x'E101') ORDER BY id LIMIT ?"
	plaintextSEPPIdentityKeysSQL = "SELECT seppID, CAST(keyPEM AS BLOB) FROM " + SEPPIdentitiesTableName + " WHERE length(CAST(keyPEM AS BLOB)) > 0 AND NOT (typeof(keyPEM) = 'blob' AND length(keyPEM) >= ? AND substr(keyPEM, 1, 2) = x'E101') ORDER BY seppID LIMIT ?"

	verifyPermanentKeysSQL    = "SELECT id, CAST(permanentKey AS BLOB) FROM " + SubscribersTableName + " WHERE id > ? AND length(CAST(permanentKey AS BLOB)) > 0 ORDER BY id LIMIT ?"
	verifyOPcsSQL             = "SELECT id, CAST(opc AS BLOB) FROM " + SubscribersTableName + " WHERE id > ? AND length(CAST(opc AS BLOB)) > 0 ORDER BY id LIMIT ?"
	verifyHomeNetworkKeysSQL  = "SELECT id, CAST(private_key AS BLOB) FROM " + HomeNetworkKeysTableName + " WHERE id > ? AND length(CAST(private_key AS BLOB)) > 0 ORDER BY id LIMIT ?"
	verifySEPPIdentityKeysSQL = "SELECT seppID, CAST(keyPEM AS BLOB) FROM " + SEPPIdentitiesTableName + " WHERE seppID > ? AND length(CAST(keyPEM AS BLOB)) > 0 ORDER BY seppID LIMIT ?"
)

var (
	plaintextRowsSQL = map[secretColumn]string{
		permanentKeyColumn:    plaintextPermanentKeysSQL,
		opcColumn:             plaintextOPcsSQL,
		homeNetworkKeyColumn:  plaintextHomeNetworkKeysSQL,
		seppIdentityKeyColumn: plaintextSEPPIdentityKeysSQL,
	}

	verifyRowsSQL = map[secretColumn]string{
		permanentKeyColumn:    verifyPermanentKeysSQL,
		opcColumn:             verifyOPcsSQL,
		homeNetworkKeyColumn:  verifyHomeNetworkKeysSQL,
		seppIdentityKeyColumn: verifySEPPIdentityKeysSQL,
	}
)

func (c secretColumn) plaintextWhere() string {
	return fmt.Sprintf(plaintextWhereSQLFmt, c.Column)
}

func isCiphertext(value []byte) bool {
	_, err := encryption.Term(value)
	return err == nil
}

func (db *Database) EncryptionState(ctx context.Context) (KeyringState, error) {
	state, _, err := db.keyringState(ctx, db.reader())
	return state, err
}

func (db *Database) keyringState(ctx context.Context, q querier) (KeyringState, []byte, error) {
	if errors.Is(db.checkOpSchema(encryptionSchema), ErrMigrationPending) {
		return KeyringAbsent, nil, nil
	}

	var (
		state string
		id    []byte
	)

	err := q.QueryRowContext(ctx, getKeyringStateAndIDSQL).Scan(&state, &id)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return KeyringAbsent, nil, nil
	case err != nil:
		return KeyringAbsent, nil, fmt.Errorf("read the keyring state: %w", err)
	case state == keyringStateMigrating:
		return KeyringMigrating, id, nil
	}

	return KeyringEnabled, id, nil
}

func (db *Database) UpgradeEncryption(ctx context.Context) (bool, error) {
	if db.clusterKeys == nil || !db.IsLeader() || errors.Is(db.checkOpSchema(encryptionSchema), ErrMigrationPending) {
		return false, nil
	}

	keys, err := db.EncryptionKeys(ctx)
	if err != nil || keys.Initialized() {
		return false, err
	}

	holdsData, err := db.jwtSecretExists(ctx)
	if err != nil || !holdsData {
		return false, err
	}

	sealed, keyring, err := db.clusterKeys.CreateKeys(ctx)
	if err != nil {
		return false, fmt.Errorf("create the encryption keys: %w", err)
	}

	_, err = opUpgradeEncryption.Invoke(ctx, db, &initializeEncryptionPayload{
		Fingerprint: sealed.Wrap.Fingerprint,
		KeyType:     sealed.Wrap.Type,
		Mechanism:   sealed.Wrap.Mechanism,
		WrappedRoot: sealed.Wrap.Wrapped,
		KeyringID:   sealed.KeyringID,
		Keyring:     sealed.Keyring,
	})

	db.encryption.invalidate()

	if err != nil {
		keyring.Zeroize()

		return false, fmt.Errorf("store the encryption keys: %w", err)
	}

	db.clusterKeys.KeysCreated(ctx, sealed, keyring)

	return true, nil
}

func (db *Database) applyUpgradeEncryption(ctx context.Context, p *initializeEncryptionPayload) (any, error) {
	if err := p.validate(); err != nil {
		return nil, invalidCommand(err)
	}

	if p.JWTSecret != nil || p.JoinHMACKey != nil {
		return nil, invalidCommand(errors.New("an upgrade encrypts the existing cluster secrets, and carries none"))
	}

	q := db.runner(ctx)

	var keyrings int
	if err := q.QueryRowContext(ctx, countEncryptionKeyringSQL).Scan(&keyrings); err != nil {
		return nil, fmt.Errorf("read the keyring: %w", err)
	}

	if keyrings > 0 {
		return nil, ErrEncryptionInitialized
	}

	return nil, insertEncryptionKeys(ctx, q, p, keyringStateMigrating)
}

func insertEncryptionKeys(ctx context.Context, q querier, p *initializeEncryptionPayload, state string) error {
	if _, err := q.ExecContext(ctx, insertEncryptionRootWrapSQL, p.Fingerprint, p.KeyType, p.Mechanism, p.WrappedRoot); err != nil {
		return fmt.Errorf("insert the root key wrap: %w", err)
	}

	if _, err := q.ExecContext(ctx, insertEncryptionKeyringSQL, p.KeyringID, firstTerm, p.Keyring, state); err != nil {
		return fmt.Errorf("insert the keyring: %w", err)
	}

	if _, err := q.ExecContext(ctx, insertEncryptionTermSQL, firstTerm, applyTime(ctx).Unix()); err != nil {
		return fmt.Errorf("insert the first data key term: %w", err)
	}

	return nil
}

func plaintextValues(ctx context.Context, q querier, columns []secretColumn) (int, error) {
	total := 0

	for _, c := range columns {
		var n int
		if err := q.QueryRowContext(ctx, fmt.Sprintf(plaintextCountSQLFmt, c.Table, c.plaintextWhere()), encryption.Overhead).Scan(&n); err != nil {
			return 0, fmt.Errorf("count the plaintext %s values: %w", c, err)
		}

		total += n
	}

	return total, nil
}

func (db *Database) PlaintextValues(ctx context.Context) (_ int, err error) {
	ctx, finish := startDBQuery(ctx, EncryptionKeyringTableName, "SELECT")
	defer func() { finish(err) }()

	return plaintextValues(ctx, db.reader(), secretColumnsWhere(true))
}

func plaintextRows(ctx context.Context, q querier, columns []secretColumn, limit int) ([]staleRow, error) {
	var out []staleRow

	for _, c := range columns {
		if len(out) >= limit {
			break
		}

		key, keyed := c.key()
		if !keyed {
			var value []byte

			err := q.QueryRowContext(ctx, fmt.Sprintf(plaintextSingleSQLFmt, c.Column, c.Table, c.plaintextWhere()), encryption.Overhead).Scan(&value)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}

			if err != nil {
				return nil, fmt.Errorf("read the %s: %w", c, err)
			}

			out = append(out, staleRow{value: ReencryptedValue{Table: c.Table, Column: c.Column, Old: value}, at: c.at("")})

			continue
		}

		query, ok := plaintextRowsSQL[c]
		if !ok {
			return nil, fmt.Errorf("the %s has no query for its plaintext values", c)
		}

		rows, err := queryAll(ctx, q, query,
			func(row scanner) (staleRow, error) {
				var (
					r      staleRow
					rowKey any
				)

				if err := row.Scan(&rowKey, &r.value.Old); err != nil {
					return staleRow{}, err
				}

				r.value.Table, r.value.Column, r.value.Row = c.Table, c.Column, key.row(rowKey)
				r.at = c.at(r.value.Row)

				return r, nil
			}, encryption.Overhead, limit-len(out))
		if err != nil {
			return nil, fmt.Errorf("read the %s: %w", c, err)
		}

		out = append(out, rows...)
	}

	return out, nil
}

func (db *Database) EncryptPlaintext(ctx context.Context, limit int) (selected, encrypted int, err error) {
	ctx, finish := startDBQuery(ctx, EncryptionKeyringTableName, "UPDATE")
	defer func() { finish(err) }()

	keys := db.keys()
	if keys == nil || !keys.Unlocked() {
		return 0, 0, encryption.ErrLocked
	}

	rows, err := plaintextRows(ctx, db.reader(), secretColumnsWhere(true), min(limit, maxReencryptValues))
	if err != nil || len(rows) == 0 {
		return 0, 0, err
	}

	batch := &reencryptPayload{Values: make([]ReencryptedValue, 0, len(rows))}

	defer func() {
		for _, v := range batch.Values {
			clear(v.Old)
		}
	}()

	for _, r := range rows {
		r.value.New, err = keys.Encrypt(r.value.Old, r.at)
		if err != nil {
			clear(r.value.Old)
			return 0, 0, err
		}

		batch.Values = append(batch.Values, r.value)
	}

	encrypted, err = opEncryptPlaintext.Invoke(ctx, db, batch)
	if err != nil {
		return 0, 0, err
	}

	return len(rows), encrypted, nil
}

func (db *Database) applyEncryptPlaintext(ctx context.Context, p *reencryptPayload) (any, error) {
	if len(p.Values) > maxReencryptValues {
		return nil, invalidCommand(fmt.Errorf("%d encrypted values, want at most %d", len(p.Values), maxReencryptValues))
	}

	q := db.runner(ctx)

	if err := requireKeyring(ctx, q); err != nil {
		return nil, err
	}

	updated := 0

	for _, v := range p.Values {
		c, ok := replicatedSecretNamed(v.Table, v.Column)
		if !ok {
			return nil, invalidCommand(fmt.Errorf("%s.%s is not a secret", v.Table, v.Column))
		}

		if len(v.New) == 0 || len(v.Old) == 0 {
			return nil, invalidCommand(fmt.Errorf("an encrypted %s is empty", c))
		}

		if isCiphertext(v.Old) {
			return nil, invalidCommand(fmt.Errorf("the %s to encrypt is already encrypted", c))
		}

		if err := requireSealed(ctx, q, v.New, c); err != nil {
			return nil, err
		}

		var (
			res sql.Result
			err error
		)

		if key, keyed := c.key(); keyed {
			row, rowErr := key.arg(v.Row)
			if rowErr != nil {
				return nil, invalidCommand(fmt.Errorf("the %s row %q: %w", c, v.Row, rowErr))
			}

			res, err = q.ExecContext(ctx, fmt.Sprintf(encryptPlainRowSQLFmt, c.Table, c.Column, c.RowKey), v.New, row, v.Old)
		} else {
			res, err = q.ExecContext(ctx, fmt.Sprintf(encryptPlainSingleSQLFm, c.Table, c.Column), v.New, v.Old)
		}

		if err != nil {
			return nil, fmt.Errorf("encrypt the %s: %w", c, err)
		}

		n, err := res.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("rows affected: %w", err)
		}

		updated += int(n)
	}

	return updated, nil
}

type SecretsVerification struct {
	Verified  int
	Plaintext int
	Failed    int
}

func (db *Database) VerifySecrets(ctx context.Context) (_ SecretsVerification, err error) {
	ctx, finish := startDBQuery(ctx, EncryptionKeyringTableName, "SELECT")
	defer func() { finish(err) }()

	keys := db.keys()
	if keys == nil || !keys.Unlocked() {
		return SecretsVerification{}, encryption.ErrLocked
	}

	var out SecretsVerification

	for _, c := range secretColumnsWhere(true) {
		if err := db.verifyColumn(ctx, keys, c, &out); err != nil {
			return SecretsVerification{}, err
		}
	}

	return out, nil
}

func (db *Database) verifyColumn(ctx context.Context, keys *encryption.Keys, c secretColumn, out *SecretsVerification) error {
	key, keyed := c.key()
	if !keyed {
		var value []byte

		err := db.reader().QueryRowContext(ctx, fmt.Sprintf(verifySingleSQLFmt, c.Column, c.Table)).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read the %s: %w", c, err)
		}

		verifyValue(keys, value, c.at(""), out)

		return nil
	}

	query, ok := verifyRowsSQL[c]
	if !ok {
		return fmt.Errorf("the %s has no verification query", c)
	}

	after := key.start()

	for {
		var last any

		rows, err := queryAll(ctx, db.reader(), query, func(row scanner) (staleRow, error) {
			var r staleRow

			if err := row.Scan(&last, &r.value.Old); err != nil {
				return staleRow{}, err
			}

			r.at = c.at(key.row(last))

			return r, nil
		}, after, verifyBatch)
		if err != nil {
			return fmt.Errorf("read the %s: %w", c, err)
		}

		for _, r := range rows {
			verifyValue(keys, r.value.Old, r.at, out)
		}

		if len(rows) < verifyBatch {
			return nil
		}

		if after, err = key.arg(key.row(last)); err != nil {
			return err
		}
	}
}

func verifyValue(keys *encryption.Keys, value []byte, loc encryption.Location, out *SecretsVerification) {
	if !isCiphertext(value) {
		clear(value)

		out.Plaintext++

		logger.DBLog.Warn("A stored secret is still not encrypted", zap.String("table", loc.Table), zap.String("column", loc.Column),
			zap.String("row", loc.Row))

		return
	}

	plain, err := keys.Decrypt(value, loc)
	if err != nil {
		out.Failed++

		logger.DBLog.Error("A stored secret cannot be decrypted", zap.String("table", loc.Table), zap.String("column", loc.Column),
			zap.String("row", loc.Row), zap.Error(err))

		return
	}

	clear(plain)

	out.Verified++
}

type completeMigrationPayload struct {
	KeyringID []byte `json:"keyringID"`
}

func (db *Database) CompleteEncryptionMigration(ctx context.Context) (err error) {
	ctx, finish := startDBQuery(ctx, EncryptionKeyringTableName, "UPDATE")
	defer func() { finish(err) }()

	keys, err := db.EncryptionKeys(ctx)
	if err != nil {
		return err
	}

	_, err = opCompleteEncryptionMigration.Invoke(ctx, db, &completeMigrationPayload{KeyringID: keys.KeyringID})

	db.encryption.invalidate()

	return err
}

func (db *Database) applyCompleteEncryptionMigration(ctx context.Context, p *completeMigrationPayload) (any, error) {
	q := db.runner(ctx)

	st, err := readEncryptionKeys(ctx, q)
	if err != nil {
		return nil, err
	}

	switch {
	case !st.Initialized():
		return nil, invalidCommand(errors.New("the cluster has no encryption keys"))
	case !bytes.Equal(st.KeyringID, p.KeyringID):
		return nil, ErrKeysChanged
	}

	plaintext, err := plaintextValues(ctx, q, secretColumnsWhere(true))
	if err != nil {
		return nil, err
	}

	if plaintext > 0 {
		return nil, fmt.Errorf("%w: %d stored secrets are not encrypted yet", ErrEncryptionMigrating, plaintext)
	}

	floor, bounded, err := memberTermFloor(ctx, q)
	if err != nil {
		return nil, err
	}

	if bounded && floor < firstTerm {
		return nil, fmt.Errorf("%w: a cluster member has not encrypted its own secrets yet", ErrEncryptionMigrating)
	}

	if _, err := q.ExecContext(ctx, completeMigrationSQL); err != nil {
		return nil, fmt.Errorf("complete the encryption migration: %w", err)
	}

	return nil, nil
}

type localPlaintext struct {
	id    int64
	value []byte
}

func localPlaintextPasswords(ctx context.Context, q querier) ([]localPlaintext, error) {
	rows, err := queryAll(ctx, q, fmt.Sprintf(localPlaintextBGPSQLFmt, bgpPasswordColumn.plaintextWhere()), func(row scanner) (localPlaintext, error) {
		var p localPlaintext

		err := row.Scan(&p.id, &p.value)

		return p, err
	}, encryption.Overhead)
	if err != nil {
		return nil, fmt.Errorf("read the BGP passwords: %w", err)
	}

	return rows, nil
}

func (db *Database) encryptLocalPlaintext(ctx context.Context, keys *encryption.Keys) (int, error) {
	rows, err := localPlaintextPasswords(ctx, db.writer())
	if err != nil {
		return 0, err
	}

	encrypted := 0

	for _, r := range rows {
		cipherID := newCipherID()

		sealed, err := keys.Encrypt(r.value, bgpPasswordColumn.at(cipherIDRow(cipherID)))
		if err != nil {
			clear(r.value)
			return encrypted, err
		}

		res, err := db.writer().ExecContext(ctx, encryptLocalBGPSQL, sealed, cipherID, r.id, r.value)
		clear(r.value)

		if err != nil {
			return encrypted, fmt.Errorf("encrypt the %s: %w", bgpPasswordColumn, err)
		}

		if n, err := res.RowsAffected(); err == nil {
			encrypted += int(n)
		}
	}

	if encrypted > 0 {
		db.publishOpTopics([]Topic{TopicBGPPeers}, 0)
	}

	return encrypted, nil
}

func (db *Database) localPlaintextRemains(ctx context.Context) (bool, error) {
	n, err := plaintextValues(ctx, db.reader(), secretColumnsWhere(false))
	return n > 0, err
}

func (db *Database) migratingPlaintext(ctx context.Context, err error) bool {
	if !errors.Is(err, encryption.ErrNotEncrypted) && !errors.Is(err, encryption.ErrMalformed) && !errors.Is(err, encryption.ErrUnsupportedVersion) {
		return false
	}

	migrating, stateErr := keyringMigrating(ctx, db.reader())

	return stateErr == nil && migrating
}

var (
	opUpgradeEncryption           = registerChangesetOp("UpgradeEncryption", (*Database).applyUpgradeEncryption, AffectsTopic(TopicEncryption), RequireSchema(encryptionSchema))
	opEncryptPlaintext            = registerChangesetOpReturning[reencryptPayload, int]("EncryptPlaintext", (*Database).applyEncryptPlaintext, RequireSchema(encryptionSchema))
	opCompleteEncryptionMigration = registerChangesetOp("CompleteEncryptionMigration", (*Database).applyCompleteEncryptionMigration, AffectsTopic(TopicEncryption), RequireSchema(encryptionSchema))
)
