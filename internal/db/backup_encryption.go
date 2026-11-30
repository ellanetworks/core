// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/ellanetworks/core/internal/encryption"
)

const (
	secureDeleteDSN            = "?_secure_delete=on"
	encryptionTermsExistSQL    = "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = '" + EncryptionTermsTableName + "'"
	forgetBackupUpgradesSQL    = "UPDATE " + EncryptionTermsTableName + " SET upgrade = NULL WHERE upgrade IS NOT NULL"
	selectRestoredValueSQLFmt  = "SELECT rowid, %s, %s FROM %s WHERE length(%s) > 0"
	updateRestoredValueSQLFmt  = "UPDATE %s SET %s = ? WHERE rowid = ?"
	deleteBackupEncryptionSQLF = "DELETE FROM %s"
	memberKeysColumnSQL        = "SELECT COUNT(*) FROM pragma_table_info('" + ClusterMembersTableName + "') WHERE name = 'localTerm'"
	listLiveMemberKeysSQL      = "SELECT nodeID, encryptionKey, localTerm FROM " + ClusterMembersTableName
	forgetMemberKeysSQL        = "UPDATE " + ClusterMembersTableName + " SET encryptionKey = '', localTerm = 0"
	keepMemberKeysSQL          = "UPDATE " + ClusterMembersTableName + " SET encryptionKey = ?, localTerm = ? WHERE nodeID = ?"
)

var (
	ErrUnrestorableBackup         = errors.New("this cluster cannot restore the backup")
	errPlaintextInEncryptedBackup = errors.New("the backup's encryption is complete, but this secret is not encrypted: the backup was modified")
)

var encryptionTables = []string{EncryptionRootWrapsTableName, EncryptionKeyringTableName, EncryptionTermsTableName}

type restoredKeys struct {
	keyringID []byte
	terms     []uint32
}

func openSecureDelete(path string) (*sql.DB, error) {
	return sql.Open("sqlite3", path+secureDeleteDSN)
}

func forgetBackupUpgrades(ctx context.Context, path string) error {
	conn, err := openSecureDelete(path)
	if err != nil {
		return err
	}

	defer func() { _ = conn.Close() }()

	var tables int
	if err := conn.QueryRowContext(ctx, encryptionTermsExistSQL).Scan(&tables); err != nil {
		return fmt.Errorf("read the data key terms: %w", err)
	}

	if tables > 0 {
		if _, err := conn.ExecContext(ctx, forgetBackupUpgradesSQL); err != nil {
			return fmt.Errorf("leave the upgrade entries out: %w", err)
		}
	}

	return conn.Close()
}

func backupEncryptionKeys(ctx context.Context, q querier) (EncryptionKeys, error) {
	on, err := keyringExists(ctx, q)
	if err != nil || !on {
		return EncryptionKeys{}, err
	}

	return readEncryptionKeys(ctx, q)
}

func (db *Database) reencryptBackup(ctx context.Context, path string) (*restoredKeys, error) {
	live, err := db.EncryptionKeys(ctx)
	if err != nil {
		return nil, err
	}

	if live.Initialized() {
		if err := migrateStagedDBTo(ctx, path, db.cachedAppliedSchema()); err != nil {
			return nil, err
		}
	}

	conn, err := openSecureDelete(path)
	if err != nil {
		return nil, fmt.Errorf("open staged database: %w", err)
	}

	defer func() { _ = conn.Close() }()

	backup, err := backupEncryptionKeys(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("%w: read its encryption keys: %v", ErrInvalidBackupFile, err)
	}

	switch {
	case !live.Initialized() && !backup.Initialized():
		return nil, nil
	case !live.Initialized():
		return nil, fmt.Errorf("%w: its secrets are encrypted, and this cluster's encryption keys are not created yet", ErrUnrestorableBackup)
	}

	keys := db.keys()
	if keys == nil || !keys.Unlocked() || db.clusterKeys == nil {
		return nil, fmt.Errorf("%w: this node cannot re-encrypt the backup's secrets", encryption.ErrLocked)
	}

	keyringID, err := keys.KeyringID()
	if err != nil {
		return nil, err
	}

	var (
		from           *encryption.Keyring
		allowPlaintext = true
	)

	if backup.Initialized() {
		if allowPlaintext, err = keyringMigrating(ctx, conn); err != nil {
			return nil, fmt.Errorf("%w: read its keyring state: %v", ErrInvalidBackupFile, err)
		}

		if from, err = db.clusterKeys.BackupKeyring(ctx, backup); err != nil {
			return nil, err
		}

		defer from.Zeroize()
	}

	terms, err := reencryptSecrets(ctx, conn, from, keys, allowPlaintext)
	if err != nil {
		if errors.Is(err, encryption.ErrLocked) {
			return nil, err
		}

		return nil, fmt.Errorf("%w: re-encrypt it under this cluster's keys: %w", ErrUnrestorableBackup, err)
	}

	if err := conn.Close(); err != nil {
		return nil, fmt.Errorf("close staged database: %w", err)
	}

	return &restoredKeys{keyringID: keyringID, terms: terms}, nil
}

func reencryptSecrets(ctx context.Context, conn *sql.DB, from *encryption.Keyring, to *encryption.Keys, allowPlaintext bool) ([]uint32, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}

	defer func() { _ = tx.Rollback() }()

	var terms []uint32

	move := func(value []byte, at encryption.Location) ([]byte, error) {
		plain := value

		_, err := encryption.Term(value)

		plaintext := errors.Is(err, encryption.ErrNotEncrypted) ||
			(allowPlaintext && (errors.Is(err, encryption.ErrMalformed) || errors.Is(err, encryption.ErrUnsupportedVersion)))

		switch {
		case from != nil && !plaintext:
			if plain, err = from.Decrypt(value, at); err != nil {
				return nil, err
			}
		case !allowPlaintext:
			return nil, errPlaintextInEncryptedBackup
		}

		defer clear(plain)

		sealed, err := to.Encrypt(plain, at)
		if err != nil {
			return nil, err
		}

		term, err := encryption.Term(sealed)
		if err != nil {
			return nil, err
		}

		if !slices.Contains(terms, term) {
			terms = append(terms, term)
		}

		return sealed, nil
	}

	for _, c := range secretColumns {
		if !isReplicatedTable(c.Table) {
			continue
		}

		if err := reencryptColumn(ctx, tx, c, move); err != nil {
			return nil, fmt.Errorf("the %s: %w", c, err)
		}
	}

	return terms, tx.Commit()
}

func reencryptColumn(ctx context.Context, tx *sql.Tx, c secretColumn, move func([]byte, encryption.Location) ([]byte, error)) error {
	type moved struct {
		rowid int64
		value []byte
	}

	rowKey := "''"
	if c.RowKey != "" {
		rowKey = "CAST(" + c.RowKey + " AS TEXT)"
	}

	rows, err := tx.QueryContext(ctx, fmt.Sprintf(selectRestoredValueSQLFmt, rowKey, c.Column, c.Table, c.Column)) // #nosec: G201 -- table and column names come from the hardcoded secretColumns list
	if err != nil {
		return err
	}

	var all []moved

	for rows.Next() {
		var (
			rowid int64
			row   string
			value []byte
		)

		if err := rows.Scan(&rowid, &row, &value); err != nil {
			_ = rows.Close()
			return err
		}

		sealed, err := move(value, c.at(row))
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("row %q: %w", row, err)
		}

		all = append(all, moved{rowid, sealed})
	}

	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}

	update := fmt.Sprintf(updateRestoredValueSQLFmt, c.Table, c.Column) // #nosec: G201 -- table and column names come from the hardcoded secretColumns list

	for _, m := range all {
		if _, err := tx.ExecContext(ctx, update, m.value, m.rowid); err != nil {
			return err
		}
	}

	return nil
}

func (db *Database) keepEncryptionKeys(ctx context.Context, path string, restored *restoredKeys) error {
	if restored == nil {
		return nil
	}

	dest, err := openSecureDelete(path)
	if err != nil {
		return fmt.Errorf("open staged database: %w", err)
	}

	defer func() { _ = dest.Close() }()

	tx, err := dest.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback() }()

	for _, table := range encryptionTables {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(deleteBackupEncryptionSQLF, table)); err != nil { // #nosec: G201 -- table comes from the hardcoded encryptionTables list
			return fmt.Errorf("clear the backup's %s: %w", table, err)
		}

		if err := copyTableRowsTx(ctx, db.reader(), tx, table); err != nil {
			return err
		}
	}

	if err := keepMemberKeys(ctx, db.reader(), tx); err != nil {
		return err
	}

	kept, err := readEncryptionKeys(ctx, tx)
	if err != nil {
		return err
	}

	if !bytes.Equal(kept.KeyringID, restored.keyringID) {
		return fmt.Errorf("%w: the backup was re-encrypted under another keyring", ErrStaleDataKey)
	}

	for _, term := range restored.terms {
		if !slices.Contains(kept.Terms, term) {
			return fmt.Errorf("%w: the backup was re-encrypted under the data key term %d", ErrStaleDataKey, term)
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	return dest.Close()
}

type memberKeys struct {
	nodeID        string
	encryptionKey string
	localTerm     int64
}

func keepMemberKeys(ctx context.Context, live querier, dest *sql.Tx) error {
	members, err := queryAll(ctx, live, listLiveMemberKeysSQL, func(row scanner) (memberKeys, error) {
		var m memberKeys

		err := row.Scan(&m.nodeID, &m.encryptionKey, &m.localTerm)

		return m, err
	})
	if err != nil {
		return fmt.Errorf("read the members' encryption keys: %w", err)
	}

	if _, err := dest.ExecContext(ctx, forgetMemberKeysSQL); err != nil {
		return fmt.Errorf("clear the backup's member encryption keys: %w", err)
	}

	for _, m := range members {
		if _, err := dest.ExecContext(ctx, keepMemberKeysSQL, m.encryptionKey, m.localTerm, m.nodeID); err != nil {
			return fmt.Errorf("keep the encryption keys of member %s: %w", m.nodeID, err)
		}
	}

	return nil
}

func forgetBundleMemberKeys(ctx context.Context, path string) error {
	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		return fmt.Errorf("open restored db: %w", err)
	}

	defer func() { _ = conn.Close() }()

	var columns int
	if err := conn.QueryRowContext(ctx, memberKeysColumnSQL).Scan(&columns); err != nil {
		return fmt.Errorf("look up the members' encryption keys: %w", err)
	}

	if columns > 0 {
		if _, err := conn.ExecContext(ctx, forgetMemberKeysSQL); err != nil {
			return fmt.Errorf("clear the backup's member encryption keys: %w", err)
		}
	}

	return conn.Close()
}
