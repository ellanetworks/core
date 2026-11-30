// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

// SPDX-FileCopyrightText: Ella Networks Inc.

package db

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/ellanetworks/core/internal/pki"
	"go.opentelemetry.io/otel/trace"
)

// BackupManifestVersion is the on-disk version of the backup tar.gz
// format. Archives carry manifest.json and ella.db; all replicated
// state (including the encrypted secrets and the encryption keyring) is
// inside ella.db.
const BackupManifestVersion = 1

// BackupManifest is the JSON document embedded as manifest.json inside every
// backup tar.gz.
type BackupManifest struct {
	Version      int        `json:"version"`
	CreatedAt    time.Time  `json:"created_at"`
	RaftIndex    uint64     `json:"raft_index"`
	RaftTerm     uint64     `json:"raft_term"`
	SourceNodeID pki.NodeID `json:"source_node_id"`
	DBSHA256     string     `json:"db_sha256,omitempty"`
}

func (db *Database) Backup(ctx context.Context, dst io.Writer) error {
	ctx, span := tracer.Start(ctx, "db/backup", trace.WithSpanKind(trace.SpanKindClient))
	defer span.End()

	tmpDir, err := os.MkdirTemp(db.dataDir, "backup-*")
	if err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to create temp dir for backup: %w", err)
	}

	defer func() { _ = os.RemoveAll(tmpDir) }()

	dbTmp := filepath.Join(tmpDir, DBFilename)

	if _, err := db.writer().ExecContext(ctx, "VACUUM INTO ?", dbTmp); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to VACUUM INTO backup file: %w", err)
	}

	if err := forgetBackupUpgrades(ctx, dbTmp); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to prepare backup file: %w", err)
	}

	dbSum, err := sha256File(dbTmp)
	if err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to hash backup file: %w", err)
	}

	manifest := BackupManifest{
		Version:      BackupManifestVersion,
		CreatedAt:    time.Now().UTC(),
		SourceNodeID: pki.NodeID(db.RaftID()),
		DBSHA256:     dbSum,
	}

	if db.raftManager != nil {
		manifest.RaftIndex = db.raftManager.AppliedIndex()

		stats := db.raftManager.Stats()
		if v, ok := stats["term"]; ok {
			_, _ = fmt.Sscanf(v, "%d", &manifest.RaftTerm)
		}
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to encode manifest: %w", err)
	}

	gzWriter := gzip.NewWriter(dst)
	tarWriter := tar.NewWriter(gzWriter)

	if err := writeTarFile(tarWriter, "manifest.json", manifestBytes, manifest.CreatedAt); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to write manifest: %w", err)
	}

	if err := writeTarFromDisk(tarWriter, dbTmp, DBFilename); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to write %s: %w", DBFilename, err)
	}

	// The archive carries the cluster secrets inside ella.db, encrypted
	// under the cluster's data keys, but never the cluster key.
	fmt.Fprintln(os.Stderr, "warning: backup archive contains the cluster secrets, encrypted under the cluster key; store and transfer it securely, apart from the cluster key")

	if err := tarWriter.Close(); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to close tar writer: %w", err)
	}

	if err := gzWriter.Close(); err != nil {
		recordSpanError(span, err)

		return fmt.Errorf("failed to close gzip writer: %w", err)
	}

	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path) // #nosec: G304 — path is the staged backup under the data directory
	if err != nil {
		return "", err
	}

	defer func() { _ = f.Close() }()

	h := sha256.New()

	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeTarFile(tw *tar.Writer, name string, data []byte, modTime time.Time) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    0o600,
		Size:    int64(len(data)),
		ModTime: modTime,
	}

	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}

	_, err := tw.Write(data)

	return err
}

func writeTarFromDisk(tw *tar.Writer, srcPath, archiveName string) error {
	info, err := os.Stat(srcPath)
	if err != nil {
		return err
	}

	hdr := &tar.Header{
		Name:    archiveName,
		Mode:    0o600,
		Size:    info.Size(),
		ModTime: info.ModTime(),
	}

	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}

	f, err := os.Open(srcPath) // #nosec: G304 — local temp file we just created
	if err != nil {
		return err
	}

	defer func() { _ = f.Close() }()

	_, err = io.Copy(tw, f)

	return err
}
