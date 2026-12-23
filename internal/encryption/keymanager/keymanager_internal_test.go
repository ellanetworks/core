// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/encryption/softhsmtest"
	ellaraft "github.com/ellanetworks/core/internal/raft"
)

const nodeID = "node-1"

var secretLocation = encryption.Location{Table: "secrets", Column: "value"}

func TestMain(m *testing.M) {
	code := m.Run()

	softhsmtest.Remove()
	os.Exit(code)
}

type fakeStore struct {
	KeyStore
	mu               sync.Mutex
	keys             db.EncryptionKeys
	members          map[string]string
	leader           bool
	transfers        int
	transferErr      error
	discoveryPending bool
	leaderRequest    func(ctx context.Context, method, path string) (*ellaraft.LeaderResponse, error)
	leaderRequests   int
}

func newStore(keys db.EncryptionKeys) *fakeStore {
	return &fakeStore{keys: keys, members: map[string]string{nodeID: ""}}
}

func (s *fakeStore) RaftID() string { return nodeID }

func (s *fakeStore) ReencryptLocalSecrets(context.Context) (int, int, error) { return 0, 0, nil }

func (s *fakeStore) LocalSecretsTerm(context.Context) (uint32, bool, error) { return 0, false, nil }

func (s *fakeStore) IsLeader() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.leader
}

func (s *fakeStore) LeadershipTransfer() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.transfers++

	if s.transferErr != nil {
		return s.transferErr
	}

	s.leader = false

	return nil
}

func (s *fakeStore) EncryptionKeys(context.Context) (db.EncryptionKeys, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.keys, nil
}

func (s *fakeStore) setKeys(k db.EncryptionKeys) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.keys = k
}

func (s *fakeStore) ClusterMemberEncryptionKeys(context.Context) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make(map[string]string, len(s.members))
	for k, v := range s.members {
		out[k] = v
	}

	return out, nil
}

func (s *fakeStore) SetClusterMemberEncryptionKey(_ context.Context, id string, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.members[id]; !ok {
		return db.ErrNotFound
	}

	s.members[id] = key

	return nil
}

func (s *fakeStore) DiscoveryPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.discoveryPending
}

func (s *fakeStore) DoLeaderRequest(ctx context.Context, method, path string, _ []byte, _ string) (*ellaraft.LeaderResponse, error) {
	s.mu.Lock()
	s.leaderRequests++
	request := s.leaderRequest
	s.mu.Unlock()

	if request == nil {
		return nil, errors.New("no leader")
	}

	return request(ctx, method, path)
}

func (s *fakeStore) member() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.members[nodeID]
}

func (s *fakeStore) transferCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.transfers
}

type keyKind struct {
	name string
	key  func(t *testing.T, label string) config.EncryptionKey
}

var keyKinds = []keyKind{
	{name: "file", key: fileKey},
	{name: "pkcs11", key: hsmKey},
}

func fileKey(t *testing.T, label string) config.EncryptionKey {
	t.Helper()

	path := filepath.Join(t.TempDir(), label+".key")
	if _, err := encryption.GenerateFileKey(path); err != nil {
		t.Fatal(err)
	}

	return config.EncryptionKey{Type: config.KeyTypeFile, FilePath: path}
}

func hsmKey(t *testing.T, label string) config.EncryptionKey {
	t.Helper()

	tok := softhsmtest.Open(t)
	tok.AES(t, label, encryption.KeySize)

	return config.EncryptionKey{Type: config.KeyTypePKCS11, PKCS11: &encryption.PKCS11Config{
		Library: tok.Library, TokenLabel: tok.Label, PINFile: tok.PINFile, KeyLabel: label,
		Mechanism: encryption.MechanismAESGCM,
	}}
}

func fingerprint(t *testing.T, k config.EncryptionKey) string {
	t.Helper()

	ck, err := load(k)
	if err != nil {
		t.Fatal(err)
	}

	defer ck.Zeroize()

	return ck.Fingerprint()
}

func initialized(t *testing.T, k config.EncryptionKey) db.EncryptionKeys {
	t.Helper()

	ck, err := load(k)
	if err != nil {
		t.Fatal(err)
	}

	sealed, keyring, err := encryption.Initialize(ck)
	ck.Zeroize()

	if err != nil {
		t.Fatal(err)
	}

	keyring.Zeroize()

	return db.EncryptionKeys{
		ActiveTerm: 1, KeyringID: sealed.KeyringID, Wraps: []encryption.RootWrap{sealed.Wrap}, Keyring: sealed.Keyring,
		Terms: []uint32{1}, Upgrades: map[uint32][]byte{},
	}
}

func newManager(t *testing.T, store Store, cfg config.Encryption) *Manager {
	t.Helper()

	m := New(cfg, t.TempDir())
	m.Attach(store, nil)

	return m
}

func eventually(t *testing.T, what string, check func() error) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for {
		err := check()
		if err == nil {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func assertLocked(t *testing.T, m *Manager) {
	t.Helper()

	if s := m.Status(); !s.Locked || !s.Initialized || s.Detail == "" {
		t.Fatalf("status = %+v, want locked", s)
	}

	if _, err := m.Keys().Encrypt([]byte("x"), secretLocation); !errors.Is(err, encryption.ErrLocked) {
		t.Fatalf("encrypt while locked: %v", err)
	}

	if got := m.UnlockedWith(); got != "" {
		t.Fatalf("a locked node is unlocked with %q", got)
	}
}

func TestNotInitializedIsUnlocked(t *testing.T) {
	store := newStore(db.EncryptionKeys{})
	m := newManager(t, store, config.Encryption{Key: config.EncryptionKey{Type: config.KeyTypeFile, FilePath: filepath.Join(t.TempDir(), "absent.key")}})

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	if s := m.Status(); s != (Status{}) {
		t.Fatalf("status = %+v, want none", s)
	}

	if err := m.record(t.Context()); err != nil || store.member() != "" {
		t.Fatalf("record = %v, member key %q", err, store.member())
	}
}

func TestTheConfiguredKeyUnlocks(t *testing.T) {
	for _, kind := range keyKinds {
		t.Run(kind.name, func(t *testing.T) {
			key := kind.key(t, "unlock-"+kind.name)
			store := newStore(initialized(t, key))
			m := newManager(t, store, config.Encryption{Key: key})

			if err := m.Unlock(t.Context()); err != nil {
				t.Fatal(err)
			}

			want := fingerprint(t, key)
			if s := m.Status(); s.Locked || !s.Initialized || s.Fingerprint != want || s.ActiveTerm != 1 {
				t.Fatalf("status = %+v", s)
			}

			value, err := m.Keys().Encrypt([]byte("secret"), secretLocation)
			if err != nil {
				t.Fatal(err)
			}

			if got, err := m.Keys().Decrypt(value, secretLocation); err != nil || string(got) != "secret" {
				t.Fatalf("decrypt = %q, %v", got, err)
			}

			if err := m.record(t.Context()); err != nil || store.member() != want {
				t.Fatalf("record = %v, member key %q, want %q", err, store.member(), want)
			}

			raw, err := os.ReadFile(m.highWaterPath())
			if err != nil {
				t.Fatal(err)
			}

			var hw highWater
			if err := json.Unmarshal(raw, &hw); err != nil || hw.ActiveTerm != 1 {
				t.Fatalf("high water = %s, %v", raw, err)
			}
		})
	}
}

func TestWrongKeyLocks(t *testing.T) {
	for _, kind := range keyKinds {
		t.Run(kind.name, func(t *testing.T) {
			store := newStore(initialized(t, kind.key(t, "cluster-"+kind.name)))
			store.members[nodeID] = "stale"
			m := newManager(t, store, config.Encryption{Key: kind.key(t, "wrong-"+kind.name)})

			if err := m.Unlock(t.Context()); !errors.Is(err, encryption.ErrNoMatchingWrap) {
				t.Fatalf("unlock = %v, want ErrNoMatchingWrap", err)
			}

			assertLocked(t, m)

			if err := m.record(t.Context()); err != nil || store.member() != "" {
				t.Fatalf("record = %v, member key %q, want none", err, store.member())
			}
		})
	}
}

func TestMissingKeyFileLocks(t *testing.T) {
	store := newStore(initialized(t, fileKey(t, "cluster")))
	m := newManager(t, store, config.Encryption{Key: config.EncryptionKey{Type: config.KeyTypeFile, FilePath: filepath.Join(t.TempDir(), "absent.key")}})

	if err := m.Unlock(t.Context()); !errors.Is(err, errNoKeyFile) {
		t.Fatalf("unlock = %v, want errNoKeyFile", err)
	}

	assertLocked(t, m)
}

func TestPreviousKeyUnlocks(t *testing.T) {
	for _, kind := range keyKinds {
		t.Run(kind.name, func(t *testing.T) {
			previous := kind.key(t, "previous-"+kind.name)
			current := kind.key(t, "current-"+kind.name)
			store := newStore(initialized(t, previous))

			m := newManager(t, store, config.Encryption{Key: current, PreviousKey: &previous})

			if err := m.Unlock(t.Context()); err != nil {
				t.Fatal(err)
			}

			if got, want := m.UnlockedWith(), fingerprint(t, previous); got != want {
				t.Fatalf("unlocked with %q, want the previous key %q", got, want)
			}

			if err := m.probeKey(); err != nil {
				t.Fatalf("probe during a key change: %v", err)
			}

			without := newManager(t, store, config.Encryption{Key: current})

			if err := without.Unlock(t.Context()); !errors.Is(err, encryption.ErrNoMatchingWrap) {
				t.Fatalf("unlock without the previous key = %v", err)
			}

			assertLocked(t, without)
		})
	}
}

func TestRolledBackKeysLock(t *testing.T) {
	key := fileKey(t, "cluster")
	st := initialized(t, key)
	m := newManager(t, newStore(st), config.Encryption{Key: key})

	data, err := json.Marshal(highWater{KeyringID: st.KeyringID, ActiveTerm: 2})
	if err != nil {
		t.Fatal(err)
	}

	if err := writeFile(m.highWaterPath(), data); err != nil {
		t.Fatal(err)
	}

	if err := m.Unlock(t.Context()); !errors.Is(err, ErrKeysRolledBack) {
		t.Fatalf("unlock = %v, want ErrKeysRolledBack", err)
	}

	assertLocked(t, m)

	if s := m.Status(); !strings.Contains(s.Detail, ErrKeysRolledBack.Error()) {
		t.Fatalf("detail = %q", s.Detail)
	}
}

func TestAnotherKeyringIgnoresTheHighWater(t *testing.T) {
	key := fileKey(t, "cluster")
	m := newManager(t, newStore(initialized(t, key)), config.Encryption{Key: key})

	data, err := json.Marshal(highWater{KeyringID: make([]byte, encryption.KeyringIDSize), ActiveTerm: 9})
	if err != nil {
		t.Fatal(err)
	}

	if err := writeFile(m.highWaterPath(), data); err != nil {
		t.Fatal(err)
	}

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestFailedReloadKeepsTheKeyring(t *testing.T) {
	key := fileKey(t, "cluster")
	st := initialized(t, key)
	store := newStore(st)
	m := newManager(t, store, config.Encryption{Key: key})

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(key.FilePath); err != nil {
		t.Fatal(err)
	}

	changed := st
	changed.Keyring = append(bytes.Clone(st.Keyring), 0)
	changed.Terms = []uint32{1, 2}
	store.setKeys(changed)

	if err := m.Unlock(t.Context()); !errors.Is(err, errNoKeyFile) {
		t.Fatalf("reload = %v, want errNoKeyFile", err)
	}

	if s := m.Status(); s.Locked || s.Detail == "" || !m.Keys().Unlocked() {
		t.Fatalf("status = %+v, unlocked %v: want the current keyring kept", s, m.Keys().Unlocked())
	}

	other := initialized(t, fileKey(t, "other"))
	store.setKeys(other)

	if err := m.Unlock(t.Context()); !errors.Is(err, encryption.ErrNoMatchingWrap) && !errors.Is(err, errNoKeyFile) {
		t.Fatalf("unlock another keyring = %v", err)
	}

	assertLocked(t, m)
}

func TestARejectedPINLatches(t *testing.T) {
	tok := softhsmtest.Open(t)
	key := hsmKey(t, "pin")
	store := newStore(initialized(t, key))

	wrong := key
	wrongPKCS11 := *key.PKCS11
	wrongPKCS11.PINFile = tok.WrongPINFile(t)
	wrong.PKCS11 = &wrongPKCS11

	m := newManager(t, store, config.Encryption{Key: wrong})

	if err := m.Unlock(t.Context()); !errors.Is(err, encryption.ErrPINRejected) {
		t.Fatalf("unlock = %v, want ErrPINRejected", err)
	}

	assertLocked(t, m)

	m.cfg.Key = key

	if err := m.Unlock(t.Context()); !errors.Is(err, encryption.ErrPINRejected) {
		t.Fatalf("unlock after fixing the PIN without a restart = %v, want ErrPINRejected", err)
	}

	if err := m.probeKey(); !errors.Is(err, encryption.ErrPINRejected) {
		t.Fatalf("probe = %v, want ErrPINRejected", err)
	}

	assertLocked(t, m)
}

func TestRunUnlocksWhenTheKeyArrives(t *testing.T) {
	cluster := fileKey(t, "cluster")
	store := newStore(initialized(t, cluster))
	path := filepath.Join(t.TempDir(), "encryption.key")
	m := newManager(t, store, config.Encryption{Key: config.EncryptionKey{Type: config.KeyTypeFile, FilePath: path}})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		m.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	eventually(t, "a locked node", func() error {
		if !m.Status().Locked {
			return errors.New("not locked")
		}

		return nil
	})

	contents, err := os.ReadFile(cluster.FilePath)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := encryption.CreateFileKey(path, contents); err != nil {
		t.Fatal(err)
	}

	m.Poke()

	want := fingerprint(t, cluster)

	eventually(t, "the member's recorded key", func() error {
		if got := store.member(); got != want {
			return errors.New("recorded " + got)
		}

		return nil
	})
}

func TestALockedLeaderHandsOverTheLeadership(t *testing.T) {
	store := newStore(initialized(t, fileKey(t, "cluster")))
	store.leader = true
	m := newManager(t, store, config.Encryption{Key: fileKey(t, "wrong")})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		m.Lead(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	eventually(t, "a leadership transfer", func() error {
		if store.IsLeader() {
			return errors.New("still leads")
		}

		return nil
	})

	assertLocked(t, m)
}

func TestAnUnlockedLeaderKeepsTheLeadership(t *testing.T) {
	key := fileKey(t, "cluster")
	store := newStore(initialized(t, key))
	store.leader = true
	m := newManager(t, store, config.Encryption{Key: key})

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	m.Lead(ctx)

	if n := store.transferCount(); n != 0 || !store.IsLeader() {
		t.Fatalf("transfers = %d, leader = %v", n, store.IsLeader())
	}

	if !m.Keys().Unlocked() {
		t.Fatal("the leader did not unlock")
	}
}

func TestALeaderThatLocksHandsOverTheLeadership(t *testing.T) {
	key := fileKey(t, "cluster")
	st := initialized(t, key)
	store := newStore(st)
	store.leader = true
	m := newManager(t, store, config.Encryption{Key: key})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		m.Lead(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	eventually(t, "an unlocked leader", func() error {
		if !m.Keys().Unlocked() {
			return errors.New("locked")
		}

		return nil
	})

	if err := os.Remove(key.FilePath); err != nil {
		t.Fatal(err)
	}

	store.setKeys(initialized(t, fileKey(t, "other")))

	if err := m.Unlock(t.Context()); err == nil {
		t.Fatal("unlocked another cluster's keyring")
	}

	eventually(t, "a leadership transfer", func() error {
		if store.IsLeader() {
			return errors.New("still leads")
		}

		return nil
	})
}

func TestASoleLockedNodeKeepsTheLeadership(t *testing.T) {
	store := newStore(initialized(t, fileKey(t, "cluster")))
	store.leader = true
	store.transferErr = db.ErrNoTransferTarget
	m := newManager(t, store, config.Encryption{Key: fileKey(t, "wrong")})

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	m.Lead(ctx)

	if n := store.transferCount(); n == 0 || !store.IsLeader() {
		t.Fatalf("transfers = %d, leader = %v: want a refused transfer and the leadership kept", n, store.IsLeader())
	}

	assertLocked(t, m)
}

func TestProbeWarnsWhenTheConfiguredKeyIsNotTheOneInUse(t *testing.T) {
	key := fileKey(t, "cluster")
	m := newManager(t, newStore(initialized(t, key)), config.Encryption{Key: key})

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := m.probeKey(); err != nil {
		t.Fatalf("probe = %v", err)
	}

	if err := os.Remove(key.FilePath); err != nil {
		t.Fatal(err)
	}

	if err := m.probeKey(); err == nil {
		t.Fatal("probe passed without the key file")
	}

	if _, err := encryption.GenerateFileKey(key.FilePath); err != nil {
		t.Fatal(err)
	}

	if err := m.probeKey(); err == nil || !strings.Contains(err.Error(), "locks at its next restart") {
		t.Fatalf("probe with another key = %v", err)
	}
}

func TestKeyChangesAreAnnounced(t *testing.T) {
	key := fileKey(t, "announce")
	store := newStore(initialized(t, key))
	m := newManager(t, store, config.Encryption{Key: key})

	var changes atomic.Int32

	m.OnKeysChanged(func() { changes.Add(1) })

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got := changes.Load(); got != 1 {
		t.Fatalf("unlocking announced %d changes, want 1", got)
	}

	if err := m.Unlock(t.Context()); err != nil || changes.Load() != 1 {
		t.Fatalf("an unchanged reload announced a change: %v, %d", err, changes.Load())
	}

	store.setKeys(initialized(t, fileKey(t, "other")))

	if err := m.Unlock(t.Context()); err == nil {
		t.Fatal("another cluster's keys unlocked")
	}

	if got := changes.Load(); got != 2 {
		t.Fatalf("locking announced %d changes in all, want 2", got)
	}

	if err := m.Unlock(t.Context()); err == nil || changes.Load() != 2 {
		t.Fatalf("staying locked announced a change: %v, %d", err, changes.Load())
	}
}

func TestUnlockWithoutADatabaseFails(t *testing.T) {
	if err := New(config.Encryption{}, t.TempDir()).Unlock(t.Context()); !errors.Is(err, errNotAttached) {
		t.Fatalf("unlock = %v, want %v", err, errNotAttached)
	}
}
