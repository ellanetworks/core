// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	ellaraft "github.com/ellanetworks/core/internal/raft"
	"go.uber.org/zap"
)

const (
	unlockMinBackoff   = 5 * time.Second
	unlockMaxBackoff   = time.Minute
	probeInterval      = time.Minute
	probeRetryInterval = 10 * time.Second
	transferRetry      = 5 * time.Second
)

var (
	errNoKeyFile   = errors.New("no encryption key file")
	errNotAttached = errors.New("the key manager has no database")
)

type Store interface {
	RaftID() string
	IsLeader() bool
	LeadershipTransfer() error
	EncryptionKeys(ctx context.Context) (db.EncryptionKeys, error)
	ClusterMemberEncryptionKeys(ctx context.Context) (map[string]string, error)
	SetClusterMemberEncryptionKey(ctx context.Context, nodeID string, key string) error
	DiscoveryPending() bool
	DoLeaderRequest(ctx context.Context, method, path string, body []byte, contentType string) (*ellaraft.LeaderResponse, error)
	KeyStore
}

type Status struct {
	Initialized bool
	Locked      bool
	Fingerprint string
	ActiveTerm  uint32
	Detail      string
}

type Manager struct {
	store   Store
	cfg     config.Encryption
	dir     string
	keys    encryption.Keys
	wakeup  <-chan struct{}
	wake    chan struct{}
	changed chan struct{}

	unlockMu  sync.Mutex
	changeMu  sync.Mutex
	installed [sha256.Size]byte
	tidying   chan struct{}
	migration migration

	mu         sync.Mutex
	status     Status
	configured bool
	rejected   error
	onChange   func()

	available atomic.Bool
}

func New(cfg config.Encryption, dir string) *Manager {
	return &Manager{cfg: cfg, dir: dir, wake: make(chan struct{}, 1), changed: make(chan struct{}, 1), tidying: make(chan struct{}, 1)}
}

func (m *Manager) Attach(store Store, wakeup <-chan struct{}) {
	m.store = store
	m.wakeup = wakeup
}

func (m *Manager) Keys() *encryption.Keys {
	return &m.keys
}

func (m *Manager) OnKeysChanged(f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.onChange = f
}

func (m *Manager) keysChanged() {
	m.mu.Lock()
	f := m.onChange
	m.mu.Unlock()

	if f != nil {
		f()
	}
}

func (m *Manager) lockKeys() {
	unlocked := m.keys.Unlocked()
	m.keys.Lock()

	if unlocked {
		m.keysChanged()
	}
}

func (m *Manager) installKeys(k *encryption.Keyring) {
	m.keys.Install(k)
	m.keysChanged()
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.status
}

func (m *Manager) UnlockedWith() string {
	if !m.keys.Unlocked() {
		return ""
	}

	return m.Status().Fingerprint
}

func (m *Manager) Poke() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) Unlock(ctx context.Context) error {
	if m.store == nil {
		return errNotAttached
	}

	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()

	return m.unlockLocked(ctx)
}

func (m *Manager) Run(ctx context.Context) {
	var backoff time.Duration

	for {
		var retry <-chan time.Time

		unlockErr := m.Unlock(ctx)

		var changeErr error
		if unlockErr == nil {
			changeErr = m.advanceKeyChange(ctx)
		}

		recordErr := m.record(ctx)

		m.reencryptLocal(ctx)

		switch {
		case ctx.Err() != nil:
		case recordErr == nil && changeErr == nil && (unlockErr == nil || m.rejectedErr() != nil):
			backoff = 0
		default:
			if recordErr != nil {
				logger.EllaLog.Warn("Failed to record the encryption key of this member", zap.Error(recordErr))
			}

			backoff = min(max(2*backoff, unlockMinBackoff), unlockMaxBackoff)
			retry = time.After(backoff)
		}

		select {
		case <-ctx.Done():
			m.keys.Lock()
			return
		case <-m.wake:
		case <-m.wakeup:
		case <-retry:
		}
	}
}

func (m *Manager) record(ctx context.Context) error {
	id := m.store.RaftID()
	if id == "" {
		return nil
	}

	keys, err := m.store.ClusterMemberEncryptionKeys(ctx)
	if err != nil {
		return err
	}

	have, ok := keys[id]
	want := m.UnlockedWith()

	if !ok || have == want {
		return nil
	}

	err = m.store.SetClusterMemberEncryptionKey(ctx, id, want)
	if errors.Is(err, db.ErrNotFound) {
		return nil
	}

	return err
}

func (m *Manager) unlockLocked(ctx context.Context) error {
	st, err := m.store.EncryptionKeys(ctx)
	if err != nil {
		m.setDetail(err)
		return err
	}

	rejected := m.rejectedErr()

	if !st.Initialized() {
		m.lockKeys()
		m.installed = [sha256.Size]byte{}
		m.set(Status{}, nil)

		return rejected
	}

	digest := digestOf(st)
	if m.keys.Unlocked() && digest == m.installed {
		return rejected
	}

	if err := m.checkHighWater(st); err != nil {
		m.lock(st, "", err)
		return err
	}

	advanced := m.advance(st)
	if advanced {
		if err := m.raiseHighWater(st); err != nil {
			return m.fail(st, m.Status().Fingerprint, fmt.Errorf("record the active term: %w", err))
		}

		m.installed = digest
		m.set(Status{Initialized: true, Fingerprint: m.Status().Fingerprint, ActiveTerm: st.ActiveTerm}, nil)

		if m.isConfigured() {
			return nil
		}
	}

	switch {
	case rejected != nil && advanced:
		return rejected
	case rejected != nil:
		return m.fail(st, "", rejected)
	}

	err = m.unlockWithKey(ctx, st, digest)
	if err != nil && advanced {
		return nil
	}

	return err
}

func (m *Manager) advance(st db.EncryptionKeys) bool {
	if !m.keys.Unlocked() {
		return false
	}

	if err := m.keys.Advance(st.KeyringID, st.ActiveTerm, st.Terms, st.Upgrades); err != nil {
		return false
	}

	m.keysChanged()

	return true
}

func (m *Manager) unlockWithKey(ctx context.Context, st db.EncryptionKeys, digest [sha256.Size]byte) error {
	ck, source, err := m.matchingKey(st)
	if errors.Is(err, errNoKeyFile) {
		ck, source, err = m.fetchAndMatch(ctx, st, err)
	}

	if err != nil {
		return m.fail(st, "", err)
	}

	fingerprint := ck.Fingerprint()

	keyring, err := encryption.Unlock(ck, st.Wraps, st.Keyring, st.KeyringID)
	ck.Zeroize()

	if err != nil {
		return m.fail(st, fingerprint, err)
	}

	if keyring.ActiveTerm() != st.ActiveTerm || !slices.Equal(keyring.Terms(), st.Terms) {
		err := fmt.Errorf("the keyring's terms %v (active %d) are not the cluster's %v (active %d)",
			keyring.Terms(), keyring.ActiveTerm(), st.Terms, st.ActiveTerm)

		keyring.Zeroize()

		return m.fail(st, fingerprint, err)
	}

	if err := m.raiseHighWater(st); err != nil {
		keyring.Zeroize()

		return m.fail(st, fingerprint, fmt.Errorf("record the active term: %w", err))
	}

	wasLocked := !m.keys.Unlocked()

	m.installKeys(keyring)
	m.installed = digest
	m.setConfigured(source == 0)
	m.set(Status{Initialized: true, Fingerprint: fingerprint, ActiveTerm: st.ActiveTerm}, nil)

	if wasLocked {
		logger.EllaLog.Info("Encryption keys unlocked", zap.String("key", fingerprint), zap.Uint32("term", st.ActiveTerm))
	}

	return nil
}

func (m *Manager) fail(st db.EncryptionKeys, fingerprint string, err error) error {
	if errors.Is(err, encryption.ErrPINRejected) {
		m.mu.Lock()
		if m.rejected == nil {
			m.rejected = fmt.Errorf("%w: fix the PIN and restart Ella Core", err)
		}
		m.mu.Unlock()
	}

	held, termErr := m.keys.ActiveTerm()
	if termErr == nil && held < st.ActiveTerm {
		err = fmt.Errorf("this node holds the data keys up to term %d, but the cluster encrypts under term %d: %w", held, st.ActiveTerm, err)
	}

	id, idErr := m.keys.KeyringID()
	if idErr == nil && bytes.Equal(id, st.KeyringID) && termErr == nil && held >= st.ActiveTerm {
		s := m.Status()
		if s.Detail != err.Error() {
			logger.EllaLog.Warn("Cannot reload the encryption keys: this node keeps its current keys", zap.Error(err))
		}

		s.Detail = err.Error()
		m.set(s, nil)

		return err
	}

	m.lock(st, fingerprint, err)

	return err
}

func (m *Manager) lock(st db.EncryptionKeys, fingerprint string, err error) {
	m.lockKeys()
	m.installed = [sha256.Size]byte{}
	m.set(Status{
		Initialized: st.Initialized(), Locked: true, Fingerprint: fingerprint, ActiveTerm: st.ActiveTerm,
		Detail: err.Error(),
	}, err)
}

func (m *Manager) set(s Status, err error) {
	m.mu.Lock()
	previous := m.status
	m.status = s
	m.mu.Unlock()

	if previous.Locked != s.Locked {
		select {
		case m.changed <- struct{}{}:
		default:
		}
	}

	if err != nil && (!previous.Locked || previous.Detail != s.Detail) {
		logger.EllaLog.Error("Encryption keys locked: this node cannot read or write secrets until it unlocks", zap.Error(err))
	}
}

func (m *Manager) setDetail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.status.Detail = err.Error()
}

func (m *Manager) rejectedErr() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.rejected
}

func (m *Manager) isConfigured() bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.configured
}

func (m *Manager) setConfigured(configured bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.configured = configured
}

func (m *Manager) sources() []config.EncryptionKey {
	sources := []config.EncryptionKey{m.cfg.Key}
	if m.cfg.PreviousKey != nil {
		sources = append(sources, *m.cfg.PreviousKey)
	}

	return sources
}

func (m *Manager) matchingKey(st db.EncryptionKeys) (encryption.ClusterKey, int, error) {
	var (
		loaded []string
		errs   []error
	)

	for i, source := range m.sources() {
		k, err := load(source)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", describe(source), err))
			continue
		}

		if hasWrap(st, k) {
			return k, i, nil
		}

		loaded = append(loaded, k.Fingerprint())
		k.Zeroize()
	}

	switch {
	case len(errs) > 0:
		return nil, 0, errors.Join(errs...)
	case len(loaded) == 0:
		return nil, 0, fmt.Errorf("%w at %s", errNoKeyFile, describe(m.cfg.Key))
	}

	return nil, 0, fmt.Errorf("%w: the key %v matches none of the cluster's keys %v: configure this node with the "+
		"cluster's key, or, for a file key that protects no other data, delete the file so that this node fetches the "+
		"cluster's from the leader", encryption.ErrNoMatchingWrap, loaded, fingerprints(st))
}

func load(k config.EncryptionKey) (encryption.ClusterKey, error) {
	if k.Type == config.KeyTypePKCS11 {
		if k.PKCS11 == nil {
			return nil, errors.New("the pkcs11 cluster key has no configuration")
		}

		key, err := encryption.LoadPKCS11Key(*k.PKCS11)
		if err != nil {
			return nil, err
		}

		return key, nil
	}

	key, err := encryption.LoadFileKey(k.FilePath)
	if err != nil {
		return nil, err
	}

	return key, nil
}

func describe(k config.EncryptionKey) string {
	if k.Type == config.KeyTypePKCS11 && k.PKCS11 != nil {
		return "the pkcs11 key " + k.PKCS11.KeyLabel
	}

	return k.FilePath
}

func hasWrap(st db.EncryptionKeys, ck encryption.ClusterKey) bool {
	return slices.ContainsFunc(st.Wraps, func(w encryption.RootWrap) bool {
		return w.Fingerprint == ck.Fingerprint() && w.Type == ck.Type() && w.Mechanism == ck.Mechanism()
	})
}

func fingerprints(st db.EncryptionKeys) []string {
	out := make([]string, 0, len(st.Wraps))
	for _, w := range st.Wraps {
		out = append(out, w.Fingerprint)
	}

	return out
}

func digestOf(st db.EncryptionKeys) [sha256.Size]byte {
	h := sha256.New()
	_ = binary.Write(h, binary.BigEndian, st.ActiveTerm)

	fields := [][]byte{st.Keyring}
	for _, w := range st.Wraps {
		fields = append(fields, []byte(w.Fingerprint), []byte(w.Type), []byte(w.Mechanism), w.Wrapped)
	}

	for _, b := range fields {
		_ = binary.Write(h, binary.BigEndian, uint32(len(b)))
		h.Write(b)
	}

	var out [sha256.Size]byte

	copy(out[:], h.Sum(nil))

	return out
}
