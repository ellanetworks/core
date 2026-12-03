// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/encryption/softhsmtest"
	ellaraft "github.com/ellanetworks/core/internal/raft"
)

func absentFileKey(t *testing.T) config.EncryptionKey {
	t.Helper()

	return config.EncryptionKey{Type: config.KeyTypeFile, FilePath: filepath.Join(t.TempDir(), "encryption.key")}
}

func storedKeys(sealed encryption.Sealed) db.EncryptionKeys {
	return db.EncryptionKeys{
		ActiveTerm: 1, KeyringID: sealed.KeyringID, Wraps: []encryption.RootWrap{sealed.Wrap}, Keyring: sealed.Keyring,
		Terms: []uint32{1}, Upgrades: map[uint32][]byte{},
	}
}

func unlockedLeader(t *testing.T, key config.EncryptionKey) (*Manager, *fakeStore) {
	t.Helper()

	store := newStore(initialized(t, key))
	store.leader = true
	m := newManager(t, store, config.Encryption{Key: key})

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	return m, store
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func TestCreateKeysGeneratesTheKeyFile(t *testing.T) {
	key := absentFileKey(t)
	store := newStore(db.EncryptionKeys{})
	m := newManager(t, store, config.Encryption{Key: key})

	sealed, keyring, err := m.CreateKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(key.FilePath)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %v, want 0600", info.Mode().Perm())
	}

	if want := fingerprint(t, key); sealed.Wrap.Fingerprint != want || sealed.Wrap.Type != encryption.TypeFile {
		t.Fatalf("wrap = %+v, want the generated key %s", sealed.Wrap, want)
	}

	store.setKeys(storedKeys(sealed))
	m.KeysCreated(t.Context(), sealed, keyring)

	if s := m.Status(); s.Locked || !s.Initialized || s.Fingerprint != sealed.Wrap.Fingerprint || s.ActiveTerm != 1 {
		t.Fatalf("status = %+v", s)
	}

	value, err := m.Keys().Encrypt([]byte("secret"), secretLocation)
	if err != nil {
		t.Fatal(err)
	}

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got, err := m.Keys().Decrypt(value, secretLocation); err != nil || string(got) != "secret" {
		t.Fatalf("decrypt after the unlock = %q, %v", got, err)
	}

	if _, err := os.Stat(m.highWaterPath()); err != nil {
		t.Fatalf("high water after the unlock: %v", err)
	}
}

func TestCreateKeysUsesTheConfiguredKey(t *testing.T) {
	for _, kind := range keyKinds {
		t.Run(kind.name, func(t *testing.T) {
			key := kind.key(t, "configured-"+kind.name)
			m := newManager(t, newStore(db.EncryptionKeys{}), config.Encryption{Key: key})

			var before []byte
			if key.Type == config.KeyTypeFile {
				before = readFile(t, key.FilePath)
			}

			sealed, keyring, err := m.CreateKeys(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			keyring.Zeroize()

			if want := fingerprint(t, key); sealed.Wrap.Fingerprint != want || sealed.Wrap.Type != key.Type {
				t.Fatalf("wrap = %+v, want the configured key %s", sealed.Wrap, want)
			}

			if key.Type == config.KeyTypeFile && !bytes.Equal(readFile(t, key.FilePath), before) {
				t.Fatal("the configured key file was rewritten")
			}
		})
	}
}

func TestCreateKeysNeverGeneratesAnHSMKey(t *testing.T) {
	tok := softhsmtest.Open(t)
	key := config.EncryptionKey{Type: config.KeyTypePKCS11, PKCS11: &encryption.PKCS11Config{
		Library: tok.Library, TokenLabel: tok.Label, PINFile: tok.PINFile, KeyLabel: "absent",
		Mechanism: encryption.MechanismAESGCM,
	}}
	m := newManager(t, newStore(db.EncryptionKeys{}), config.Encryption{Key: key})

	if _, _, err := m.CreateKeys(t.Context()); err == nil {
		t.Fatal("CreateKeys created keys without the configured HSM key")
	}

	if _, err := encryption.LoadPKCS11Key(*key.PKCS11); err == nil {
		t.Fatal("CreateKeys created an HSM key")
	}
}

func TestALockedNodeDoesNotCreateKeys(t *testing.T) {
	store := newStore(initialized(t, fileKey(t, "cluster")))
	key := fileKey(t, "other")
	m := newManager(t, store, config.Encryption{Key: key})

	if err := m.Unlock(t.Context()); err == nil {
		t.Fatal("unlocked with another key")
	}

	if _, _, err := m.CreateKeys(t.Context()); err == nil {
		t.Fatal("a locked node created encryption keys")
	}
}

func join(t *testing.T, leader, joiner *Manager) (*JoinOffer, *JoinReply, error) {
	t.Helper()

	offer, err := joiner.JoinOffer(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	wire, err := json.Marshal(offer)
	if err != nil {
		t.Fatal(err)
	}

	var received JoinOffer
	if err := json.Unmarshal(wire, &received); err != nil {
		t.Fatal(err)
	}

	reply, err := leader.JoinReply(t.Context(), &received)
	if err != nil {
		return offer, nil, err
	}

	return offer, reply, joiner.TakeJoinReply(t.Context(), offer, reply)
}

func TestJoinKeepsAMatchingKey(t *testing.T) {
	for _, kind := range keyKinds {
		t.Run(kind.name, func(t *testing.T) {
			key := kind.key(t, "match-"+kind.name)
			leader, leaderStore := unlockedLeader(t, key)

			joinerKey := key
			if key.Type == config.KeyTypeFile {
				joinerKey = absentFileKey(t)
				if _, err := encryption.CreateFileKey(joinerKey.FilePath, readFile(t, key.FilePath)); err != nil {
					t.Fatal(err)
				}
			}

			joinerStore := newStore(db.EncryptionKeys{})
			joinerStore.discoveryPending = true
			joiner := newManager(t, joinerStore, config.Encryption{Key: joinerKey})

			_, reply, err := join(t, leader, joiner)
			if err != nil {
				t.Fatal(err)
			}

			if !reply.KeyMatches || len(reply.KeyFile) != 0 {
				t.Fatalf("reply = %+v, want a match and no key file", reply)
			}

			joinerStore.setKeys(leaderStore.keys)

			if err := joiner.Unlock(t.Context()); err != nil {
				t.Fatalf("the joiner does not unlock: %v", err)
			}
		})
	}
}

func TestJoinSendsTheKeyFileToANodeWithout(t *testing.T) {
	key := fileKey(t, "cluster")
	leader, leaderStore := unlockedLeader(t, key)

	joinerKey := absentFileKey(t)
	joinerStore := newStore(db.EncryptionKeys{})
	joinerStore.discoveryPending = true
	joiner := newManager(t, joinerStore, config.Encryption{Key: joinerKey})

	_, reply, err := join(t, leader, joiner)
	if err != nil {
		t.Fatal(err)
	}

	if len(reply.Keys) != 1 || reply.KeyMatches {
		t.Fatalf("reply = %+v", reply)
	}

	if !bytes.Equal(readFile(t, joinerKey.FilePath), readFile(t, key.FilePath)) {
		t.Fatal("the joiner did not install the cluster's key file")
	}

	if info, err := os.Stat(joinerKey.FilePath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("installed key file: %v, %v", info, err)
	}

	joinerStore.setKeys(leaderStore.keys)

	if err := joiner.Unlock(t.Context()); err != nil {
		t.Fatalf("the joiner does not unlock with the received key: %v", err)
	}
}

func TestJoinReplacesADiscardableKey(t *testing.T) {
	key := fileKey(t, "cluster")
	leader, leaderStore := unlockedLeader(t, key)

	own := fileKey(t, "own")
	ownBytes := readFile(t, own.FilePath)
	joinerStore := newStore(initialized(t, own))
	joinerStore.discoveryPending = true
	joiner := newManager(t, joinerStore, config.Encryption{Key: own})

	if err := joiner.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}

	offer, _, err := join(t, leader, joiner)
	if err != nil {
		t.Fatal(err)
	}

	if offer.Key == nil || !offer.Key.Discardable {
		t.Fatalf("offer = %+v, want a discardable key", offer.Key)
	}

	if !bytes.Equal(readFile(t, own.FilePath), readFile(t, key.FilePath)) {
		t.Fatal("the joiner did not install the cluster's key file")
	}

	kept, err := filepath.Glob(own.FilePath + ".replaced-*")
	if err != nil || len(kept) != 1 {
		t.Fatalf("replaced key files = %v, %v", kept, err)
	}

	if !bytes.Equal(readFile(t, kept[0]), ownBytes) {
		t.Fatal("the moved key file is not the node's own key")
	}

	joinerStore.setKeys(leaderStore.keys)

	if err := joiner.Unlock(t.Context()); err != nil {
		t.Fatalf("the joiner does not unlock with the received key: %v", err)
	}
}

func TestJoinRefusesAKeyThatIsNotDiscardable(t *testing.T) {
	for _, tc := range []struct {
		name             string
		local            bool
		discoveryPending bool
	}{
		{name: "no local data", discoveryPending: true},
		{name: "local data kept", local: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leader, _ := unlockedLeader(t, fileKey(t, "cluster"))

			other := fileKey(t, "other")
			otherBytes := readFile(t, other.FilePath)

			joinerStore := newStore(db.EncryptionKeys{})
			if tc.local {
				joinerStore.setKeys(initialized(t, other))
			}

			joinerStore.discoveryPending = tc.discoveryPending
			joiner := newManager(t, joinerStore, config.Encryption{Key: other})

			if _, _, err := join(t, leader, joiner); !errors.Is(err, ErrKeyRefused) {
				t.Fatalf("join = %v, want ErrKeyRefused", err)
			}

			if !bytes.Equal(readFile(t, other.FilePath), otherBytes) {
				t.Fatal("a refused join changed the node's key file")
			}
		})
	}
}

func TestJoinRefusesAnotherHSMKey(t *testing.T) {
	leader, _ := unlockedLeader(t, hsmKey(t, "cluster-hsm"))
	joiner := newManager(t, newStore(db.EncryptionKeys{}), config.Encryption{Key: hsmKey(t, "other-hsm")})

	if _, _, err := join(t, leader, joiner); !errors.Is(err, ErrKeyRefused) {
		t.Fatalf("join = %v, want ErrKeyRefused", err)
	}
}

func TestJoinNeverSendsAnHSMKey(t *testing.T) {
	leader, _ := unlockedLeader(t, hsmKey(t, "cluster-hsm"))

	joinerStore := newStore(db.EncryptionKeys{})
	joinerStore.discoveryPending = true
	joiner := newManager(t, joinerStore, config.Encryption{Key: absentFileKey(t)})

	if _, _, err := join(t, leader, joiner); !errors.Is(err, ErrKeyRefused) {
		t.Fatalf("join = %v, want ErrKeyRefused", err)
	}
}

func TestJoinWaitsForAnUnlockedLeaderWithTheKeyInUse(t *testing.T) {
	t.Run("locked", func(t *testing.T) {
		key := fileKey(t, "cluster")
		store := newStore(initialized(t, key))
		leader := newManager(t, store, config.Encryption{Key: key})

		if _, err := leader.JoinReply(t.Context(), &JoinOffer{}); !errors.Is(err, ErrKeyUnavailable) {
			t.Fatalf("reply = %v, want ErrKeyUnavailable", err)
		}
	})

	t.Run("another key file", func(t *testing.T) {
		key := fileKey(t, "cluster")
		leader, _ := unlockedLeader(t, key)

		if err := os.Remove(key.FilePath); err != nil {
			t.Fatal(err)
		}

		if _, err := encryption.GenerateFileKey(key.FilePath); err != nil {
			t.Fatal(err)
		}

		if _, err := leader.JoinReply(t.Context(), &JoinOffer{}); !errors.Is(err, ErrKeyUnavailable) {
			t.Fatalf("reply = %v, want ErrKeyUnavailable", err)
		}
	})
}

func TestJoinWithoutEncryption(t *testing.T) {
	t.Run("a joiner that predates key distribution", func(t *testing.T) {
		leader, _ := unlockedLeader(t, fileKey(t, "cluster"))

		reply, err := leader.JoinReply(t.Context(), nil)
		if err != nil || reply != nil {
			t.Fatalf("reply = %+v, %v, want none", reply, err)
		}
	})

	t.Run("an uninitialized cluster", func(t *testing.T) {
		leader := newManager(t, newStore(db.EncryptionKeys{}), config.Encryption{Key: absentFileKey(t)})

		own := fileKey(t, "own")
		ownBytes := readFile(t, own.FilePath)
		joiner := newManager(t, newStore(db.EncryptionKeys{}), config.Encryption{Key: own})

		_, reply, err := join(t, leader, joiner)
		if err != nil {
			t.Fatal(err)
		}

		if reply.KeyMatches || len(reply.KeyFile) != 0 || len(reply.Keys) != 0 {
			t.Fatalf("reply = %+v, want nothing", reply)
		}

		if !bytes.Equal(readFile(t, own.FilePath), ownBytes) {
			t.Fatal("the joiner changed its key file")
		}
	})
}

func TestTakeJoinReplyRejectsAKeyThatIsNotTheCluster(t *testing.T) {
	path := absentFileKey(t)
	joiner := newManager(t, newStore(db.EncryptionKeys{}), config.Encryption{Key: path})

	stray := fileKey(t, "stray")

	err := joiner.TakeJoinReply(t.Context(), &JoinOffer{}, &JoinReply{KeyFile: readFile(t, stray.FilePath), Keys: []string{"another"}})
	if err == nil {
		t.Fatal("took a key file that is none of the cluster's keys")
	}

	if _, err := os.Stat(path.FilePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("installed the stray key file: %v", err)
	}
}

func routeToLeader(leader *Manager) func(ctx context.Context, method, path string) (*ellaraft.LeaderResponse, error) {
	return func(ctx context.Context, method, path string) (*ellaraft.LeaderResponse, error) {
		if method != http.MethodPost || path != KeyFilePath {
			return &ellaraft.LeaderResponse{StatusCode: http.StatusNotFound}, nil
		}

		reply, err := leader.KeyFileFor(ctx)
		if err != nil {
			body, _ := json.Marshal(map[string]string{"error": err.Error()})
			return &ellaraft.LeaderResponse{StatusCode: http.StatusServiceUnavailable, Body: body}, nil
		}

		body, err := json.Marshal(reply)
		if err != nil {
			return nil, err
		}

		return &ellaraft.LeaderResponse{StatusCode: http.StatusOK, Body: body}, nil
	}
}

func TestAMemberFetchesTheKeyFileFromTheLeader(t *testing.T) {
	key := fileKey(t, "cluster")
	leader, leaderStore := unlockedLeader(t, key)

	memberKey := absentFileKey(t)
	store := newStore(leaderStore.keys)
	store.leaderRequest = routeToLeader(leader)
	m := newManager(t, store, config.Encryption{Key: memberKey})

	if err := m.Unlock(t.Context()); err != nil {
		t.Fatalf("unlock = %v", err)
	}

	if s := m.Status(); s.Locked || s.Fingerprint != fingerprint(t, key) {
		t.Fatalf("status = %+v", s)
	}

	if !bytes.Equal(readFile(t, memberKey.FilePath), readFile(t, key.FilePath)) {
		t.Fatal("the member did not install the leader's key file")
	}
}

func TestOnlyAFileKeyedMemberWithoutAKeyFetchesIt(t *testing.T) {
	key := fileKey(t, "cluster")
	leader, leaderStore := unlockedLeader(t, key)

	for _, tc := range []struct {
		name   string
		setup  func(s *fakeStore)
		member config.EncryptionKey
	}{
		{name: "not a member", setup: func(s *fakeStore) { delete(s.members, nodeID) }, member: absentFileKey(t)},
		{name: "the leader", setup: func(s *fakeStore) { s.leader = true }, member: absentFileKey(t)},
		{name: "a node with another key file", setup: func(*fakeStore) {}, member: fileKey(t, "other")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(leaderStore.keys)
			store.leaderRequest = routeToLeader(leader)
			tc.setup(store)

			m := newManager(t, store, config.Encryption{Key: tc.member})

			if err := m.Unlock(t.Context()); err == nil {
				t.Fatal("unlocked without the cluster's key")
			}

			if store.leaderRequests != 0 {
				t.Fatalf("fetched the key file %d times", store.leaderRequests)
			}
		})
	}
}

func TestAMemberRefusesAKeyFileThatIsNotTheCluster(t *testing.T) {
	stray := fileKey(t, "stray")
	strayLeader, _ := unlockedLeader(t, stray)

	memberKey := absentFileKey(t)
	store := newStore(initialized(t, fileKey(t, "cluster")))
	store.leaderRequest = routeToLeader(strayLeader)
	m := newManager(t, store, config.Encryption{Key: memberKey})

	if err := m.Unlock(t.Context()); !errors.Is(err, errNoKeyFile) {
		t.Fatalf("unlock = %v, want errNoKeyFile", err)
	}

	if _, err := os.Stat(memberKey.FilePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("installed the stray key file: %v", err)
	}
}
