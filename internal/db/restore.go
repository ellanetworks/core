// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

// SPDX-FileCopyrightText: Ella Networks Inc.

package db

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	ellaraft "github.com/ellanetworks/core/internal/raft"
	"go.opentelemetry.io/otel/trace"
)

const (
	manifestArchiveName = "manifest.json"
	partialSuffix       = ".partial"
	// maxBackupMemberSize caps a single tar member at 2 GiB; combined with
	// maxBackupTotalSize this defends against decompression bombs.
	maxBackupMemberSize = 2 << 30
	// maxBackupTotalSize caps the cumulative bytes extracted from a single
	// backup, regardless of how many members it contains.
	maxBackupTotalSize = 4 << 30
)

// validateSQLiteFile runs PRAGMA integrity_check against the file.
func validateSQLiteFile(ctx context.Context, path string) error {
	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		return fmt.Errorf("failed to open file as SQLite database: %w", err)
	}

	defer func() { _ = conn.Close() }()

	var result string
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("integrity check query failed: %w", err)
	}

	if result != "ok" {
		return fmt.Errorf("integrity check returned: %s", result)
	}

	return nil
}

func readFSMStateLastApplied(ctx context.Context, path string) (int64, error) {
	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		return 0, fmt.Errorf("open SQLite database: %w", err)
	}

	defer func() { _ = conn.Close() }()

	var lastApplied int64

	if err := conn.QueryRowContext(ctx,
		"SELECT lastApplied FROM fsm_state WHERE id = 1").Scan(&lastApplied); err != nil {
		return 0, fmt.Errorf("read fsm_state.lastApplied: %w", err)
	}

	return lastApplied, nil
}

// extractBackupArchive reads a backup tar.gz from r and writes the
// database file to dbDestPath. The archive carries exactly two members:
// manifest.json and ella.db. Unknown members, missing required members,
// oversize files, duplicate entries, and path traversal attempts are
// rejected.
func extractBackupArchive(r io.Reader, dbDestPath string) error {
	gzReader, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("failed to open gzip stream: %w", err)
	}

	defer func() { _ = gzReader.Close() }()

	tarReader := tar.NewReader(gzReader)

	var (
		sawManifest    bool
		sawDB          bool
		totalExtracted int64
		manifestSum    string
		dbHasher       = sha256.New()
	)

	for {
		hdr, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("failed to read tar entry: %w", err)
		}

		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("unexpected tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}

		// Reject path traversal.
		if strings.Contains(hdr.Name, "..") || strings.HasPrefix(hdr.Name, "/") {
			return fmt.Errorf("invalid tar entry name %q", hdr.Name)
		}

		if hdr.Size < 0 || hdr.Size > maxBackupMemberSize {
			return fmt.Errorf("tar entry %q has invalid size %d", hdr.Name, hdr.Size)
		}

		if totalExtracted+hdr.Size > maxBackupTotalSize {
			return fmt.Errorf("tar entry %q would exceed total extracted budget of %d bytes", hdr.Name, maxBackupTotalSize)
		}

		totalExtracted += hdr.Size

		switch hdr.Name {
		case manifestArchiveName:
			if sawManifest {
				return fmt.Errorf("duplicate tar entry %q", hdr.Name)
			}

			data, err := io.ReadAll(io.LimitReader(tarReader, maxBackupMemberSize))
			if err != nil {
				return fmt.Errorf("failed to read manifest: %w", err)
			}

			var m BackupManifest
			if err := json.Unmarshal(data, &m); err != nil {
				return fmt.Errorf("failed to decode manifest: %w", err)
			}

			if m.Version < 1 || m.Version > BackupManifestVersion {
				return fmt.Errorf("unsupported backup manifest version %d", m.Version)
			}

			manifestSum = m.DBSHA256
			sawManifest = true

		case DBFilename:
			if sawDB {
				return fmt.Errorf("duplicate tar entry %q", hdr.Name)
			}

			if err := writeArchiveMember(dbDestPath, io.TeeReader(tarReader, dbHasher), hdr.Size); err != nil {
				return fmt.Errorf("failed to write %s: %w", DBFilename, err)
			}

			sawDB = true

		default:
			return fmt.Errorf("unexpected backup member %q", hdr.Name)
		}
	}

	if !sawManifest {
		return errors.New("backup is missing manifest.json")
	}

	if !sawDB {
		return fmt.Errorf("backup is missing %s", DBFilename)
	}

	if manifestSum != "" {
		actual := hex.EncodeToString(dbHasher.Sum(nil))
		if actual != manifestSum {
			return fmt.Errorf("%s digest mismatch: manifest declares %s, archive contains %s", DBFilename, manifestSum, actual)
		}
	}

	return concludeArchiveRead(gzReader)
}

func concludeArchiveRead(gzReader *gzip.Reader) error {
	trailing, err := io.ReadAll(gzReader)
	if err != nil {
		return fmt.Errorf("backup archive is truncated or corrupt: %w", err)
	}

	for _, b := range trailing {
		if b != 0 {
			return fmt.Errorf("backup archive has %d unexpected trailing bytes", len(trailing))
		}
	}

	return nil
}

// ExtractForRestore extracts a backup bundle's database to dbPath. Used by
// the offline first-boot recovery path before db.NewDatabase has run.
//
// After extraction, fsm_state.lastApplied is reset to 0 in the
// extracted database. The backup captures the source leader's
// lastApplied, but the DR-restored node bootstraps raft fresh at
// index 0 — without the reset, FSM.Apply would skip the first writes
// as "already applied" until raft caught up to the source's index.
func ExtractForRestore(bundlePath, dbPath string) error {
	f, err := os.Open(bundlePath) // #nosec: G304 -- path comes from the operator via fixed-path convention
	if err != nil {
		return fmt.Errorf("open bundle: %w", err)
	}

	defer func() { _ = f.Close() }()

	destDir := filepath.Dir(dbPath)

	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", destDir, err)
	}

	partialPath := dbPath + partialSuffix

	if err := removeSQLiteFile(partialPath); err != nil {
		return fmt.Errorf("clear stale %s: %w", partialPath, err)
	}

	defer func() { _ = removeSQLiteFile(partialPath) }()

	if err := extractBackupArchive(f, partialPath); err != nil {
		return err
	}

	ctx := context.Background()

	if err := validateSQLiteFile(ctx, partialPath); err != nil {
		return fmt.Errorf("backup bundle is not a valid SQLite database: %w", err)
	}

	if err := resetFSMStateInRestoredDB(partialPath); err != nil {
		return err
	}

	if err := resetUERegistrationsInRestoredDB(ctx, partialPath); err != nil {
		return err
	}

	if err := forgetBundleMemberKeys(ctx, partialPath); err != nil {
		return err
	}

	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(partialPath + suffix)
	}

	if err := os.Rename(partialPath, dbPath); err != nil {
		return fmt.Errorf("install restored database: %w", err)
	}

	if dir, err := os.Open(destDir); err == nil { // #nosec: G304 — destDir is the configured database directory, opened only to fsync the rename
		_ = dir.Sync()
		_ = dir.Close()
	}

	return nil
}

func removeSQLiteFile(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	return nil
}

// resetFSMStateInRestoredDB opens the extracted ella.db with a
// short-lived connection and sets fsm_state.lastApplied to 0. The
// source node's fsm_state row comes through the archive; the restored
// node starts raft fresh at index 0, so it must not inherit the
// source's applied index.
func resetFSMStateInRestoredDB(dbPath string) error {
	conn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return fmt.Errorf("open extracted db: %w", err)
	}

	defer func() { _ = conn.Close() }()

	ctx := context.Background()

	if err := ellaraft.EnsureFSMStateSchema(ctx, conn); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx,
		"UPDATE fsm_state SET lastApplied = 0, lastAppliedTerm = 0, configuration = NULL, configurationIndex = 0 WHERE id = 1"); err != nil {
		return fmt.Errorf("reset fsm_state.lastApplied: %w", err)
	}

	return nil
}

func writeArchiveMember(destPath string, src io.Reader, size int64) error {
	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) // #nosec: G304 — destination is the configured database path or a staging file under db.Dir()
	if err != nil {
		return err
	}

	if _, err := io.CopyN(out, src, size); err != nil {
		_ = out.Close()
		return err
	}

	return out.Close()
}

func restoreLocalOnlyTables(ctx context.Context, livePath, destPath string) error {
	live, err := sql.Open("sqlite3", livePath)
	if err != nil {
		return fmt.Errorf("open live database: %w", err)
	}

	defer func() { _ = live.Close() }()

	dest, err := sql.Open("sqlite3", destPath)
	if err != nil {
		return fmt.Errorf("open staged snapshot database: %w", err)
	}

	defer func() { _ = dest.Close() }()

	tx, err := dest.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin restore of local-only tables: %w", err)
	}

	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	for _, table := range localOnlyTables {
		var exists int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists); err != nil || exists == 0 {
			continue
		}

		if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s", table)); err != nil {
			return fmt.Errorf("clear restored %s: %w", table, err)
		}

		var inLive int
		if err := live.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&inLive); err != nil {
			return fmt.Errorf("look up %s in live database: %w", table, err)
		}

		if inLive == 0 {
			continue
		}

		if err := copyTableRowsTx(ctx, live, tx, table); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restore of local-only tables: %w", err)
	}

	tx = nil

	return nil
}

func tableColumns(ctx context.Context, q querier, table string) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}

	defer func() { _ = rows.Close() }()

	var columns []string

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}

		columns = append(columns, name)
	}

	return columns, rows.Err()
}

func copyTableRowsTx(ctx context.Context, src *sql.DB, dest *sql.Tx, table string) error {
	srcColumns, err := tableColumns(ctx, src, table)
	if err != nil {
		return fmt.Errorf("list columns for %s: %w", table, err)
	}

	destColumns, err := tableColumns(ctx, dest, table)
	if err != nil {
		return fmt.Errorf("list restored columns for %s: %w", table, err)
	}

	columns := slices.DeleteFunc(srcColumns, func(c string) bool { return !slices.Contains(destColumns, c) })

	rows, err := src.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s", strings.Join(columns, ", "), table)) // #nosec: G201 -- table comes from the hardcoded localOnlyTables or encryptionTables list; columns come from sqlite metadata
	if err != nil {
		return fmt.Errorf("query rows for %s: %w", table, err)
	}

	defer func() { _ = rows.Close() }()

	placeholders := make([]string, len(columns))
	for i := range placeholders {
		placeholders[i] = "?"
	}

	insertStmt := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", // #nosec: G201 -- table comes from the hardcoded localOnlyTables or encryptionTables list; columns come from sqlite metadata
		table,
		strings.Join(columns, ", "),
		strings.Join(placeholders, ", "))

	stmt, err := dest.PrepareContext(ctx, insertStmt)
	if err != nil {
		return fmt.Errorf("prepare insert for %s: %w", table, err)
	}

	defer func() { _ = stmt.Close() }()

	values := make([]any, len(columns))

	scanArgs := make([]any, len(columns))
	for i := range values {
		scanArgs[i] = &values[i]
	}

	for rows.Next() {
		if err := rows.Scan(scanArgs...); err != nil {
			return fmt.Errorf("scan row for %s: %w", table, err)
		}

		if _, err := stmt.ExecContext(ctx, values...); err != nil {
			return fmt.Errorf("insert row for %s: %w", table, err)
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate rows for %s: %w", table, err)
	}

	return nil
}

// RestoreLocalTables implements ellaraft.Applier. It replaces the
// local-only tables in destPath with this node's rows from livePath.
func (db *Database) RestoreLocalTables(ctx context.Context, livePath, destPath string) error {
	return restoreLocalOnlyTables(ctx, livePath, destPath)
}

// Restore replaces the database file with the contents of the backup tar.gz
// in backupFile. In HA mode, the restored database is fed to raft as an
// external snapshot via raft.Restore; followers receive it via InstallSnapshot.
// In standalone mode, the file is swapped directly.
func (db *Database) Restore(ctx context.Context, backupFile *os.File) error {
	// Concurrency guard: only one restore at a time.
	if !db.restoreMu.TryLock() {
		return ErrRestoreInProgress
	}
	defer db.restoreMu.Unlock()

	ctx, span := tracer.Start(ctx, "db/restore", trace.WithSpanKind(trace.SpanKindClient))
	defer span.End()

	if db.conn() == nil {
		err := fmt.Errorf("database connection is not initialized")
		recordSpanError(span, err)

		return err
	}

	if backupFile == nil {
		err := fmt.Errorf("backup file is nil")
		recordSpanError(span, err)

		return err
	}

	if _, err := backupFile.Seek(0, io.SeekStart); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to rewind backup file: %w", err)
	}

	// Stage the archive and validate the embedded SQLite file.
	stageDir, err := os.MkdirTemp(db.Dir(), "restore-stage-*")
	if err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to create restore stage directory: %w", err)
	}

	defer func() { _ = os.RemoveAll(stageDir) }()

	stagedDB := filepath.Join(stageDir, DBFilename)

	if err := extractBackupArchive(backupFile, stagedDB); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("%w: %v", ErrInvalidBackupFile, err)
	}

	if err := validateSQLiteFile(ctx, stagedDB); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("%w: %v", ErrInvalidBackupFile, err)
	}

	backupLastApplied, err := readFSMStateLastApplied(ctx, stagedDB)
	if err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("%w: %v", ErrInvalidBackupFile, err)
	}

	currentLastApplied, err := readFSMStateLastApplied(ctx, db.Path())
	if err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("read current fsm_state.lastApplied: %w", err)
	}

	if backupLastApplied > currentLastApplied {
		err := fmt.Errorf("%w: backup=%d current=%d", ErrRestoreBackupAhead, backupLastApplied, currentLastApplied)
		recordSpanError(span, err)

		return err
	}

	if err := resetUERegistrationsInRestoredDB(ctx, stagedDB); err != nil {
		recordSpanError(span, err)

		return err
	}

	if err := db.migrateStagedDB(ctx, stagedDB); err != nil {
		recordSpanError(span, err)

		return err
	}

	restored, err := db.reencryptBackup(ctx, stagedDB)
	if err != nil {
		recordSpanError(span, err)

		return err
	}

	defer db.pauseCommands()()

	if err := db.keepEncryptionKeys(ctx, stagedDB, restored); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("keep this cluster's encryption keys: %w", err)
	}

	// Stream the validated SQLite file as an external snapshot into Raft.
	// raft.Restore injects the snapshot, bumps the index past commitIndex,
	// and triggers FSM.Restore on every node (which handles local-table
	// preservation, file swap, and connection reopening). In HA mode the
	// leader also replicates the snapshot to followers via InstallSnapshot.
	f, err := os.Open(stagedDB) // #nosec: G304 — path is under stageDir
	if err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("open staged database for restore: %w", err)
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("stat staged database: %w", err)
	}

	if err := db.raftManager.UserRestore(f, info.Size(), db.proposeTimeout); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("raft restore: %w", err)
	}

	return nil
}

func (db *Database) migrateStagedDB(ctx context.Context, path string) error {
	return migrateStagedDBTo(ctx, path, db.migrationCeiling)
}

func migrateStagedDBTo(ctx context.Context, path string, version int) error {
	conn, err := openSQLiteConnection(ctx, path)
	if err != nil {
		return fmt.Errorf("open staged database: %w", err)
	}

	defer func() { _ = conn.Close() }()

	if err := runMigrations(ctx, conn, version); err != nil {
		return fmt.Errorf("migrate staged database: %w", err)
	}

	return nil
}

// SelfRestore re-injects this node's current database state as a raft user
// snapshot. It is used on the first leader transition of a node that booted
// from a restore bundle.
//
// Background: when a node bootstraps from an ella.db extracted from a backup
// bundle, raft starts with an empty log. Any log entries the new leader then
// produces (PKI mint, join-token issue, etc.) are commands that assume the
// restored DB state. A fresh joiner replaying those entries from index 1
// against a just-migrated empty DB would not reach the same state.
//
// raft.Restore fixes this by installing a user-provided snapshot as the
// authoritative baseline: it bumps the log past the snapshot's index, removes
// old monotonic log entries, and forces new joiners through InstallSnapshot
// rather than log replay. Must be called on the leader, before any FSM work
// (setupLeaderPKI, etc.) that would otherwise pollute the log.
func (db *Database) SelfRestore(ctx context.Context) error {
	if !db.restoreMu.TryLock() {
		return ErrRestoreInProgress
	}
	defer db.restoreMu.Unlock()

	if db.conn() == nil {
		return fmt.Errorf("database connection is not initialized")
	}

	if db.raftManager == nil {
		return fmt.Errorf("clustering not enabled")
	}

	stageDir, err := os.MkdirTemp(db.Dir(), "self-restore-*")
	if err != nil {
		return fmt.Errorf("create self-restore stage dir: %w", err)
	}

	defer func() { _ = os.RemoveAll(stageDir) }()

	stagedDB := filepath.Join(stageDir, DBFilename)

	if _, err := db.PlainDB().ExecContext(ctx, "VACUUM INTO ?", stagedDB); err != nil {
		return fmt.Errorf("VACUUM INTO self-restore stage: %w", err)
	}

	f, err := os.Open(stagedDB) // #nosec: G304 — path is under stageDir
	if err != nil {
		return fmt.Errorf("open self-restore stage: %w", err)
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat self-restore stage: %w", err)
	}

	defer db.pauseCommands()()

	if err := db.raftManager.UserRestore(f, info.Size(), db.proposeTimeout); err != nil {
		return fmt.Errorf("raft self-restore: %w", err)
	}

	return nil
}
