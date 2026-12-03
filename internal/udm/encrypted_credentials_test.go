// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package udm

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
	"path/filepath"
	"testing"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
	"github.com/ellanetworks/core/internal/util/milenage"
)

const (
	encryptedIMSI = "001010000000001"
	encryptedKi   = "465b5ce8b199b49faa5f0a2ee238a6bc"
	encryptedOPc  = "cd63cb71954a9f4e48a5994e37a02baf"
)

type encryptedStore struct {
	db *db.Database
}

func (s encryptedStore) AdvanceSequenceNumber(ctx context.Context, imsi, resyncAuts, resyncRand string) (*AdvancedCredentials, error) {
	c, err := s.db.AdvanceSubscriberSQN(ctx, imsi, resyncAuts, resyncRand)
	if err != nil {
		return nil, err
	}

	return &AdvancedCredentials{PermanentKey: c.PermanentKey, Opc: c.Opc, SequenceNumber: c.SequenceNumber}, nil
}

func (s encryptedStore) AdvanceIMSSequenceNumber(ctx context.Context, imsi, resyncAuts, resyncRand string) (*AdvancedCredentials, error) {
	c, err := s.db.AdvanceSubscriberIMSSQN(ctx, imsi, resyncAuts, resyncRand)
	if err != nil {
		return nil, err
	}

	return &AdvancedCredentials{PermanentKey: c.PermanentKey, Opc: c.Opc, SequenceNumber: c.SequenceNumber}, nil
}

func (s encryptedStore) resolve(scheme string, keyID int) (string, error) {
	key, err := s.db.GetHomeNetworkKeyBySchemeAndIdentifier(context.Background(), scheme, keyID)
	if err != nil {
		return "", err
	}

	return key.PrivateKey, nil
}

func newEncryptedStore(t *testing.T) encryptedStore {
	t.Helper()

	dir := t.TempDir()
	keys := keymanager.New(config.Encryption{Key: config.EncryptionKey{Type: config.KeyTypeFile, FilePath: filepath.Join(dir, "encryption.key")}}, dir)

	database, err := db.NewDatabaseWithoutRaft(t.Context(), filepath.Join(dir, "ella.db"), db.WithClusterKeys(keys))
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	t.Cleanup(func() { _ = database.Close() })

	keys.Attach(database, nil)

	if st := keys.Status(); !st.Initialized || st.Locked || !keys.Keys().Unlocked() {
		t.Fatalf("the database is not encrypted: %+v", st)
	}

	profile, err := database.GetProfile(t.Context(), db.InitialProfileName)
	if err != nil {
		t.Fatal(err)
	}

	if err := database.CreateSubscriber(t.Context(), &db.Subscriber{Imsi: encryptedIMSI, SequenceNumber: "000000000020", PermanentKey: encryptedKi, Opc: encryptedOPc, ProfileID: profile.ID}); err != nil {
		t.Fatalf("create the subscriber: %v", err)
	}

	return encryptedStore{db: database}
}

func checkAUTN(t *testing.T, randBytes, autn []byte) []byte {
	t.Helper()

	k, opc := mustHex(t, encryptedKi), mustHex(t, encryptedOPc)
	res, ck, ik, ak := make([]byte, 8), make([]byte, 16), make([]byte, 16), make([]byte, 6)

	if err := F2345(opc, k, randBytes, res, ck, ik, ak, nil); err != nil {
		t.Fatal(err)
	}

	sqn := make([]byte, 6)
	for i := range sqn {
		sqn[i] = autn[i] ^ ak[i]
	}

	macA, macS := make([]byte, 8), make([]byte, 8)
	if err := F1(opc, k, randBytes, sqn, autn[6:8], macA, macS); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(macA, autn[8:16]) {
		t.Fatalf("the AUTN was not computed with the subscriber's K and OPc")
	}

	return sqn
}

func TestEncryptedCredentialsAuthenticate(t *testing.T) {
	store := newEncryptedStore(t)
	svc := New(store, store.resolve)
	ctx := t.Context()

	av, err := svc.Generate5GHEAV(ctx, "imsi-"+encryptedIMSI, "5G:mnc001.mcc001.3gppnetwork.org", "", "")
	if err != nil {
		t.Fatalf("5G AKA: %v", err)
	}

	checkAUTN(t, mustHex(t, av.RAND), mustHex(t, av.AUTN))

	eps, err := svc.GenerateEPSVector(ctx, encryptedIMSI, []byte{0x00, 0xf1, 0x10}, "", "")
	if err != nil {
		t.Fatalf("EPS AKA: %v", err)
	}

	checkAUTN(t, eps.RAND[:], eps.AUTN[:])

	ims, err := NewIMSCredentials(store).GenerateIMSVector(ctx, encryptedIMSI, nil)
	if err != nil {
		t.Fatalf("IMS AKA: %v", err)
	}

	checkAUTN(t, ims.RAND, ims.AUTN)

	sqnMS := mustHex(t, "00000000105e")
	resyncRand := make([]byte, 16)
	_, _ = rand.Read(resyncRand)

	auts, err := milenage.GenerateAUTS(mustHex(t, encryptedOPc), mustHex(t, encryptedKi), resyncRand, sqnMS)
	if err != nil {
		t.Fatal(err)
	}

	resynced, err := svc.Generate5GHEAV(ctx, "imsi-"+encryptedIMSI, "5G:mnc001.mcc001.3gppnetwork.org", hex.EncodeToString(auts), hex.EncodeToString(resyncRand))
	if err != nil {
		t.Fatalf("resynchronisation: %v", err)
	}

	if sqn := checkAUTN(t, mustHex(t, resynced.RAND), mustHex(t, resynced.AUTN)); bytes.Compare(sqn, sqnMS) <= 0 {
		t.Fatalf("the resynchronised SQN %x does not follow the UE's %x", sqn, sqnMS)
	}
}

func TestEncryptedHomeNetworkKeysDeconcealSUCIs(t *testing.T) {
	store := newEncryptedStore(t)
	ctx := t.Context()

	profileA, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	profileB, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	for i, key := range []db.HomeNetworkKey{
		{ID: "01890000-0000-7000-8000-0000000000a1", KeyIdentifier: 1, Scheme: "A", PrivateKey: hex.EncodeToString(profileA.Bytes())},
		{ID: "01890000-0000-7000-8000-0000000000a2", KeyIdentifier: 2, Scheme: "B", PrivateKey: hex.EncodeToString(profileB.Bytes())},
	} {
		if err := store.db.CreateHomeNetworkKey(ctx, &key); err != nil {
			t.Fatalf("create home network key %d: %v", i, err)
		}
	}

	outputA, err := buildProfileASchemeOutput("0000000001", hex.EncodeToString(profileA.PublicKey().Bytes()), "")
	if err != nil {
		t.Fatal(err)
	}

	pub := profileB.PublicKey().Bytes()
	compressed := elliptic.MarshalCompressed(elliptic.P256(), new(big.Int).SetBytes(pub[1:33]), new(big.Int).SetBytes(pub[33:65]))

	outputB, err := buildProfileBSchemeOutput("0000000001", hex.EncodeToString(compressed), true)
	if err != nil {
		t.Fatal(err)
	}

	svc := New(store, store.resolve)

	for name, suci := range map[string]string{
		"profile A": fmt.Sprintf("suci-0-001-01-0000-1-1-%s", outputA),
		"profile B": fmt.Sprintf("suci-0-001-01-0000-2-2-%s", outputB),
	} {
		av, err := svc.Generate5GHEAV(ctx, suci, "5G:mnc001.mcc001.3gppnetwork.org", "", "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if av.SUPI.IMSI() != encryptedIMSI {
			t.Fatalf("%s: SUPI %s, want %s", name, av.SUPI.IMSI(), encryptedIMSI)
		}
	}
}
