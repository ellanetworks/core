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
	"slices"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
)

const (
	testKi  = "465b5ce8b199b49faa5f0a2ee238a6bc"
	testOPc = "cd63cb71954a9f4e48a5994e37a02baf"
)

type leaderNode struct {
	m   *Manager
	db  *db.Database
	cfg config.Encryption
}

func newLeader(t *testing.T, key config.EncryptionKey) *leaderNode {
	t.Helper()

	cfg := config.Encryption{Key: key}
	m := New(cfg, t.TempDir())

	database, err := db.NewDatabaseWithoutRaft(t.Context(), filepath.Join(t.TempDir(), "ella.db"), db.WithClusterKeys(m))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = database.Close() })

	m.Attach(database, nil)

	if err := m.Unlock(t.Context()); err != nil || !m.Keys().Unlocked() {
		t.Fatalf("the leader does not unlock: %v", err)
	}

	return &leaderNode{m: m, db: database, cfg: cfg}
}

func (l *leaderNode) keys(t *testing.T) db.EncryptionKeys {
	t.Helper()

	st, err := l.db.EncryptionKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	return st
}

func (l *leaderNode) createSubscriber(t *testing.T, imsi string) {
	t.Helper()

	profile, err := l.db.GetProfile(t.Context(), db.InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	if err := l.db.CreateSubscriber(t.Context(), &db.Subscriber{
		Imsi: imsi, SequenceNumber: "000000000020", PermanentKey: testKi, Opc: testOPc, ProfileID: profile.ID,
	}); err != nil {
		t.Fatal(err)
	}
}

func (l *leaderNode) checkSubscriber(t *testing.T, imsi string) {
	t.Helper()

	creds, err := l.db.GetSubscriberCredentials(t.Context(), imsi)
	if err != nil || creds.PermanentKey != testKi || creds.Opc != testOPc {
		t.Fatalf("credentials of %s = %+v, %v", imsi, creds, err)
	}
}

func unavailable(k config.EncryptionKey) config.EncryptionKey {
	if k.Type == config.KeyTypePKCS11 {
		p := *k.PKCS11
		p.KeyLabel = "missing"
		k.PKCS11 = &p

		return k
	}

	k.FilePath += ".missing"

	return k
}

func readHighWater(t *testing.T, m *Manager) highWater {
	t.Helper()

	raw, err := os.ReadFile(m.highWaterPath())
	if err != nil {
		t.Fatal(err)
	}

	var hw highWater
	if err := json.Unmarshal(raw, &hw); err != nil {
		t.Fatal(err)
	}

	return hw
}

func TestRotationKeepsEverySecretAndPrunesTheOldTerm(t *testing.T) {
	for _, kind := range keyKinds {
		t.Run(kind.name, func(t *testing.T) {
			l := newLeader(t, kind.key(t, "rotation"))
			ctx := t.Context()

			l.createSubscriber(t, "001010000000001")

			jwt, err := l.db.GetJWTSecret(ctx)
			if err != nil {
				t.Fatal(err)
			}

			s, err := l.m.RotateKeys(ctx)
			if err != nil || s.ActiveTerm != 2 || s.Locked {
				t.Fatalf("rotate = %+v, %v", s, err)
			}

			if got, err := l.m.Keys().ActiveTerm(); err != nil || got != 2 {
				t.Fatalf("the leader's active term = %d, %v; want 2", got, err)
			}

			if st := l.keys(t); !slices.Equal(st.Terms, []uint32{1, 2}) || len(st.Upgrades) != 1 {
				t.Fatalf("terms %v and %d upgrades after the rotation", st.Terms, len(st.Upgrades))
			}

			l.createSubscriber(t, "001010000000002")
			l.checkSubscriber(t, "001010000000001")
			l.checkSubscriber(t, "001010000000002")

			if hw := readHighWater(t, l.m); hw.ActiveTerm != 2 {
				t.Fatalf("the high water is term %d, want 2", hw.ActiveTerm)
			}

			if _, err := l.m.RotateKeys(ctx); err != nil {
				t.Fatalf("a second rotation: %v", err)
			}

			if err := l.m.tidyKeys(ctx); err != nil {
				t.Fatalf("tidy: %v", err)
			}

			if st := l.keys(t); !slices.Equal(st.Terms, []uint32{3}) {
				t.Fatalf("terms after tidying = %v, want [3]", st.Terms)
			}

			if stale, err := l.db.StaleValues(ctx); err != nil || stale != 0 {
				t.Fatalf("values left to re-encrypt = %d, %v", stale, err)
			}

			if got, err := l.m.Keys().ActiveTerm(); err != nil || got != 3 {
				t.Fatalf("the leader's active term after pruning = %d, %v", got, err)
			}

			l.checkSubscriber(t, "001010000000001")
			l.checkSubscriber(t, "001010000000002")

			if after, err := l.db.GetJWTSecret(ctx); err != nil || !bytes.Equal(after, jwt) {
				t.Fatalf("the JWT secret changed with the rotation: %v", err)
			}

			restarted := New(l.cfg, t.TempDir())
			restarted.Attach(l.db, nil)

			if err := restarted.Unlock(ctx); err != nil || restarted.Status().ActiveTerm != 3 {
				t.Fatalf("a restart after pruning = %+v, %v", restarted.Status(), err)
			}
		})
	}
}

func TestAFollowerAdvancesWithoutItsKey(t *testing.T) {
	for _, kind := range keyKinds {
		t.Run(kind.name, func(t *testing.T) {
			key := kind.key(t, "follower")
			l := newLeader(t, key)
			ctx := t.Context()

			store := newStore(l.keys(t))
			follower := newManager(t, store, config.Encryption{Key: key})

			if err := follower.Unlock(ctx); err != nil {
				t.Fatal(err)
			}

			follower.cfg.Key = unavailable(key)

			if _, err := l.m.RotateKeys(ctx); err != nil {
				t.Fatal(err)
			}

			sealed, err := l.m.Keys().Encrypt([]byte("new-term secret"), secretLocation)
			if err != nil {
				t.Fatal(err)
			}

			if term, _ := encryption.Term(sealed); term != 2 {
				t.Fatalf("the leader encrypts under term %d", term)
			}

			store.setKeys(l.keys(t))

			if err := follower.Unlock(ctx); err != nil {
				t.Fatalf("the follower does not advance: %v", err)
			}

			if s := follower.Status(); s.Locked || s.ActiveTerm != 2 {
				t.Fatalf("follower status = %+v", s)
			}

			plain, err := follower.Keys().Decrypt(sealed, secretLocation)
			if err != nil || string(plain) != "new-term secret" {
				t.Fatalf("the follower reads %q, %v", plain, err)
			}

			if hw := readHighWater(t, follower); hw.ActiveTerm != 2 {
				t.Fatalf("the follower's high water is term %d, want 2", hw.ActiveTerm)
			}

			if err := l.db.ForgetUpgrades(ctx, time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}

			if err := l.m.tidyKeys(ctx); err != nil {
				t.Fatal(err)
			}

			store.setKeys(l.keys(t))

			if err := follower.Unlock(ctx); err != nil {
				t.Fatalf("the follower does not follow the pruning: %v", err)
			}

			if _, err := follower.Keys().Decrypt(sealed, secretLocation); err != nil {
				t.Fatalf("the follower cannot read term 2 after the pruning: %v", err)
			}
		})
	}
}

func TestAFollowerThatCannotOpenTheActiveTermLocksUntilItCan(t *testing.T) {
	for _, kind := range keyKinds {
		t.Run(kind.name, func(t *testing.T) {
			key := kind.key(t, "behind")
			l := newLeader(t, key)
			ctx := t.Context()

			store := newStore(l.keys(t))
			store.leader = true
			follower := newManager(t, store, config.Encryption{Key: key})

			if err := follower.Unlock(ctx); err != nil {
				t.Fatal(err)
			}

			leading, stop := context.WithCancel(ctx)
			done := make(chan struct{})

			go func() {
				defer close(done)

				follower.Lead(leading)
			}()

			t.Cleanup(func() {
				stop()
				<-done
			})

			follower.cfg.Key = unavailable(key)

			if _, err := l.m.RotateKeys(ctx); err != nil {
				t.Fatal(err)
			}

			if err := l.db.ForgetUpgrades(ctx, time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}

			sealed, err := l.m.Keys().Encrypt([]byte("new-term secret"), secretLocation)
			if err != nil {
				t.Fatal(err)
			}

			store.setKeys(l.keys(t))

			if err := follower.Unlock(ctx); err == nil {
				t.Fatal("the follower unlocks term 2 without its key or an upgrade entry")
			}

			assertLocked(t, follower)

			if s := follower.Status(); s.ActiveTerm != 2 {
				t.Fatalf("follower status = %+v, want locked on term 2", s)
			}

			eventually(t, "a leadership transfer", func() error {
				if store.IsLeader() {
					return errors.New("still leads")
				}

				return nil
			})

			follower.cfg.Key = key

			if err := follower.Unlock(ctx); err != nil {
				t.Fatalf("the follower does not unlock once its key works: %v", err)
			}

			if s := follower.Status(); s.Locked || s.ActiveTerm != 2 {
				t.Fatalf("follower status after the key works = %+v", s)
			}

			plain, err := follower.Keys().Decrypt(sealed, secretLocation)
			if err != nil || string(plain) != "new-term secret" {
				t.Fatalf("the follower reads %q, %v", plain, err)
			}
		})
	}
}

func TestRolledBackRotationLocks(t *testing.T) {
	l := newLeader(t, fileKey(t, "rollback"))
	ctx := t.Context()
	before := l.keys(t)

	if _, err := l.m.RotateKeys(ctx); err != nil {
		t.Fatal(err)
	}

	restarted := New(l.cfg, l.m.dir)
	restarted.Attach(newStore(before), nil)

	if err := restarted.Unlock(ctx); !errors.Is(err, ErrKeysRolledBack) {
		t.Fatalf("unlocking the keys from before the rotation = %v, want %v", err, ErrKeysRolledBack)
	}

	assertLocked(t, restarted)
}

func TestRotationRefusals(t *testing.T) {
	l := newLeader(t, fileKey(t, "refusals"))
	ctx := t.Context()

	l.m.changeMu.Lock()

	if _, err := l.m.RotateKeys(ctx); !errors.Is(err, ErrRotationInProgress) {
		t.Fatalf("a rotation during another = %v, want %v", err, ErrRotationInProgress)
	}

	l.m.changeMu.Unlock()

	store := newStore(l.keys(t))
	follower := newManager(t, store, l.cfg)

	if _, err := follower.RotateKeys(ctx); !errors.Is(err, ErrNotLeader) {
		t.Fatalf("a rotation on a follower = %v, want %v", err, ErrNotLeader)
	}

	locked := New(config.Encryption{Key: unavailable(l.cfg.Key)}, t.TempDir())
	locked.Attach(&leaderStore{Store: l.db}, nil)

	if _, err := locked.RotateKeys(ctx); !errors.Is(err, encryption.ErrLocked) {
		t.Fatalf("a rotation on a locked leader = %v, want %v", err, encryption.ErrLocked)
	}

	uninitialized := newStore(db.EncryptionKeys{})
	uninitialized.leader = true

	if _, err := newManager(t, uninitialized, l.cfg).RotateKeys(ctx); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("a rotation before initialization = %v, want %v", err, ErrNotInitialized)
	}
}

type leaderStore struct {
	Store
}

func (leaderStore) IsLeader() bool { return true }

func TestALockedLeaderSkipsKeyWork(t *testing.T) {
	l := newLeader(t, fileKey(t, "locked"))
	ctx := t.Context()

	if _, err := l.m.RotateKeys(ctx); err != nil {
		t.Fatal(err)
	}

	l.m.keys.Lock()

	done, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()

	l.m.Tidy()
	l.m.Maintain(done)

	if st := l.keys(t); !slices.Equal(st.Terms, []uint32{1, 2}) {
		t.Fatalf("a locked leader changed the terms to %v", st.Terms)
	}
}

func TestMaintainPrunesOnBecomingLeader(t *testing.T) {
	l := newLeader(t, fileKey(t, "maintain"))
	ctx := t.Context()

	l.createSubscriber(t, "001010000000001")

	if _, err := l.m.RotateKeys(ctx); err != nil {
		t.Fatal(err)
	}

	done, cancel := context.WithCancel(ctx)
	defer cancel()

	go l.m.Maintain(done)

	eventually(t, "the old term pruned", func() error {
		if st := l.keys(t); !slices.Equal(st.Terms, []uint32{2}) {
			return errors.New("not yet")
		}

		return nil
	})

	l.checkSubscriber(t, "001010000000001")
}

type memberStore struct {
	*db.Database
	id string
}

func (s memberStore) RaftID() string { return s.id }

func TestThePruneWaitsForEveryMember(t *testing.T) {
	l := newLeader(t, fileKey(t, "members"))
	ctx := t.Context()

	for _, id := range []string{"2", "3"} {
		if err := l.db.UpsertClusterMember(ctx, &db.ClusterMember{NodeID: id, APIAddress: "https://10.0.0." + id + ":5002"}); err != nil {
			t.Fatal(err)
		}
	}

	l.m.Attach(memberStore{Database: l.db, id: "2"}, nil)

	if err := l.db.CreateBGPPeer(ctx, &db.BGPPeer{Address: "192.0.2.1", RemoteAS: 65001, HoldTime: 90, Password: "bgp-secret"}); err != nil {
		t.Fatal(err)
	}

	if _, err := l.m.RotateKeys(ctx); err != nil {
		t.Fatal(err)
	}

	terms, err := l.db.ClusterMemberLocalTerms(ctx)
	if err != nil || terms["2"] != 2 || terms["3"] != 0 {
		t.Fatalf("member terms after the rotation = %v, %v; want 2 for this node and 0 for the silent one", terms, err)
	}

	if err := l.m.tidyKeys(ctx); err != nil {
		t.Fatal(err)
	}

	if st := l.keys(t); !slices.Equal(st.Terms, []uint32{1, 2}) {
		t.Fatalf("terms while member 3 never reported = %v, want [1 2]", st.Terms)
	}

	if err := l.db.DeleteClusterMember(ctx, "3"); err != nil {
		t.Fatal(err)
	}

	if err := l.m.tidyKeys(ctx); err != nil {
		t.Fatal(err)
	}

	if st := l.keys(t); !slices.Equal(st.Terms, []uint32{2}) {
		t.Fatalf("terms after removing member 3 = %v, want [2]", st.Terms)
	}

	peers, err := l.db.ListAllBGPPeers(ctx)
	if err != nil || len(peers) != 1 || peers[0].Password != "bgp-secret" || peers[0].PasswordUnavailable {
		t.Fatalf("BGP peers after the prune = %+v, %v", peers, err)
	}
}
