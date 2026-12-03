// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package raft

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/osutil"
	"github.com/hashicorp/raft"
	raftboltdb "github.com/hashicorp/raft-boltdb/v2"
	"go.etcd.io/bbolt"
	"go.uber.org/zap"
)

const compactingSuffix = ".compact"

type compactingStore struct {
	mu    sync.RWMutex
	path  string
	store *raftboltdb.BoltStore
}

var (
	_ raft.LogStore    = (*compactingStore)(nil)
	_ raft.StableStore = (*compactingStore)(nil)
)

func openCompactingStore(path string) (*compactingStore, error) {
	store, err := openBoltStore(path)
	if err != nil {
		return nil, err
	}

	return &compactingStore{path: path, store: store}, nil
}

func openBoltStore(path string) (*raftboltdb.BoltStore, error) {
	return raftboltdb.New(raftboltdb.Options{
		Path:        path,
		BoltOptions: &bbolt.Options{Timeout: boltOpenTimeout},
	})
}

func (s *compactingStore) FirstIndex() (uint64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.FirstIndex()
}

func (s *compactingStore) LastIndex() (uint64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.LastIndex()
}

func (s *compactingStore) GetLog(index uint64, log *raft.Log) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.GetLog(index, log)
}

func (s *compactingStore) StoreLog(log *raft.Log) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.StoreLog(log)
}

func (s *compactingStore) StoreLogs(logs []*raft.Log) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.StoreLogs(logs)
}

func (s *compactingStore) DeleteRange(lowest, highest uint64) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.DeleteRange(lowest, highest)
}

func (s *compactingStore) Set(key []byte, value []byte) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.Set(key, value)
}

func (s *compactingStore) Get(key []byte) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.Get(key)
}

func (s *compactingStore) SetUint64(key []byte, value uint64) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.SetUint64(key, value)
}

func (s *compactingStore) GetUint64(key []byte) (uint64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.store.GetUint64(key)
}

func (s *compactingStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.store.Close()
}

func (s *compactingStore) compact() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.store.Close(); err != nil {
		return fmt.Errorf("close the raft store: %w", err)
	}

	compacted := s.path + compactingSuffix

	err := compactBolt(s.path, compacted)
	if err == nil {
		err = replaceFile(compacted, s.path)
	}

	if err != nil {
		_ = os.Remove(compacted)
	}

	store, openErr := openBoltStore(s.path)
	if openErr != nil {
		return errors.Join(err, fmt.Errorf("reopen the raft store %s: %w", s.path, openErr))
	}

	s.store = store

	return err
}

func compactBolt(source, target string) error {
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove a leftover compacted raft store: %w", err)
	}

	from, err := bbolt.Open(source, 0o600, &bbolt.Options{ReadOnly: true, Timeout: boltOpenTimeout})
	if err != nil {
		return fmt.Errorf("open the raft store to compact it: %w", err)
	}

	defer func() { _ = from.Close() }()

	var to *bbolt.DB

	if err := osutil.WithTightUmask(func() error {
		var openErr error

		to, openErr = bbolt.Open(target, 0o600, &bbolt.Options{Timeout: boltOpenTimeout})

		return openErr
	}); err != nil {
		return fmt.Errorf("create the compacted raft store: %w", err)
	}

	if err := bbolt.Compact(to, from, 0); err != nil {
		_ = to.Close()
		return fmt.Errorf("compact the raft store: %w", err)
	}

	if err := to.Sync(); err != nil {
		_ = to.Close()
		return fmt.Errorf("sync the compacted raft store: %w", err)
	}

	return to.Close()
}

func replaceFile(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return fmt.Errorf("replace %s: %w", to, err)
	}

	dir, err := os.Open(filepath.Dir(to))
	if err != nil {
		return err
	}

	defer func() { _ = dir.Close() }()

	return dir.Sync()
}

func (m *Manager) PurgeHistory(ctx context.Context) error {
	if err := m.truncateLog(ctx); err != nil {
		return err
	}

	if store, ok := m.logStore.(*compactingStore); ok {
		if err := store.compact(); err != nil {
			return err
		}
	}

	return m.removeSnapshotCopies()
}

func (m *Manager) truncateLog(ctx context.Context) error {
	trailing := m.raft.ReloadableConfig().TrailingLogs

	if err := m.setTrailingLogs(0); err != nil {
		return fmt.Errorf("drop the trailing raft logs: %w", err)
	}

	snapErr := awaitFuture(ctx, m.raft.Snapshot())

	if err := m.setTrailingLogs(trailing); err != nil {
		return errors.Join(snapErr, fmt.Errorf("restore the trailing raft logs: %w", err))
	}

	if snapErr != nil && !errors.Is(snapErr, raft.ErrNothingNewToSnapshot) {
		return fmt.Errorf("take a raft snapshot: %w", snapErr)
	}

	last, err := strconv.ParseUint(m.raft.Stats()["last_snapshot_index"], 10, 64)
	if err != nil {
		return fmt.Errorf("read the last raft snapshot index: %w", err)
	}

	first, err := m.logStore.FirstIndex()
	if err != nil {
		return fmt.Errorf("read the first raft log index: %w", err)
	}

	if first == 0 || first > last {
		return nil
	}

	if err := m.logStore.DeleteRange(first, last); err != nil {
		return fmt.Errorf("delete the raft logs %d to %d: %w", first, last, err)
	}

	return nil
}

func (m *Manager) setTrailingLogs(n uint64) error {
	cfg := m.raft.ReloadableConfig()
	cfg.TrailingLogs = n

	return m.raft.ReloadConfig(cfg)
}

func (m *Manager) removeSnapshotCopies() error {
	raftDir := filepath.Join(m.dataDir, "raft")

	var errs []error

	for _, dir := range []string{snapshotStagingDir(m.dataDir), filepath.Join(raftDir, legacySnapshotsDir)} {
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", dir, err))
		}
	}

	installs := filepath.Join(raftDir, snapshotInstallsDir)

	entries, err := os.ReadDir(installs)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, fmt.Errorf("read %s: %w", installs, err))
	}

	for _, entry := range entries {
		path := filepath.Join(installs, entry.Name())

		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", path, err))
		}
	}

	if len(errs) == 0 {
		logger.RaftLog.Info("Raft: removed the snapshot copies", zap.String("path", raftDir))
	}

	return errors.Join(errs...)
}
