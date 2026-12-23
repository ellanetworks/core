// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package config

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ellanetworks/core/internal/encryption"
	"gopkg.in/yaml.v2"
)

func writeKeyFile(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()

	secret := make([]byte, 32)
	_, _ = rand.Read(secret)

	f, err := os.CreateTemp(dir, "key-*")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(secret) + "\n"); err != nil {
		t.Fatal(err)
	}

	if err := f.Chmod(mode); err != nil {
		t.Fatal(err)
	}

	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	return f.Name()
}

func parseEncryption(t *testing.T, text string) EncryptionYaml {
	t.Helper()

	var c ConfigYAML
	if err := yaml.UnmarshalStrict([]byte(text), &c); err != nil {
		t.Fatal(err)
	}

	return c.Encryption
}

func TestEncryptionDefaultsToAKeyFileNextToTheDatabase(t *testing.T) {
	dir := t.TempDir()

	got, err := validateEncryption(EncryptionYaml{}, filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}

	want := Encryption{Key: EncryptionKey{Type: KeyTypeFile, FilePath: filepath.Join(dir, "encryption.key")}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("encryption = %+v, want %+v", got, want)
	}
}

func TestEncryptionFileKeys(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "core.db")
	key, previous := writeKeyFile(t, dir, 0o600), writeKeyFile(t, dir, 0o400)

	got, err := validateEncryption(parseEncryption(t, "encryption:\n  key:\n    file:\n      path: "+key+
		"\n  previous-key:\n    file:\n      path: "+previous+"\n"), db)
	if err != nil {
		t.Fatal(err)
	}

	want := Encryption{
		Key:         EncryptionKey{Type: KeyTypeFile, FilePath: key},
		PreviousKey: &EncryptionKey{Type: KeyTypeFile, FilePath: previous},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("encryption = %+v, want %+v", got, want)
	}

	missing := filepath.Join(dir, "missing.key")
	if _, err := validateEncryption(parseEncryption(t, "encryption:\n  key:\n    file:\n      path: "+missing+"\n"), db); err != nil {
		t.Fatalf("a missing key file is created later: %v", err)
	}

	invalid := filepath.Join(dir, "invalid.key")
	if err := os.WriteFile(invalid, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, text := range map[string]string{
		"unsupported type":     "encryption:\n  key:\n    type: kms\n",
		"open to others":       "encryption:\n  key:\n    file:\n      path: " + writeKeyFile(t, dir, 0o644) + "\n",
		"not a key":            "encryption:\n  key:\n    file:\n      path: " + invalid + "\n",
		"missing previous key": "encryption:\n  previous-key:\n    file:\n      path: " + missing + "\n",
		"previous key no path": "encryption:\n  previous-key:\n    type: file\n",
		"previous is current": "encryption:\n  key:\n    file:\n      path: " + key +
			"\n  previous-key:\n    file:\n      path: " + key + "\n",
	} {
		if _, err := validateEncryption(parseEncryption(t, text), db); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func TestEncryptionPKCS11Key(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "core.db")

	library := filepath.Join(dir, "libtoken.so")
	if err := os.WriteFile(library, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	pin := filepath.Join(dir, "pin")
	if err := os.WriteFile(pin, []byte("1234\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	openPIN := filepath.Join(dir, "open-pin")
	if err := os.WriteFile(openPIN, []byte("1234\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	block := func(fields string) string {
		return "encryption:\n  key:\n    type: pkcs11\n    pkcs11:\n" + fields
	}

	valid := "      library: " + library + "\n      token-label: ella\n      pin-file: " + pin +
		"\n      key-label: ella-core\n      mechanism: rsa-oaep\n"

	got, err := validateEncryption(parseEncryption(t, block(valid)), db)
	if err != nil {
		t.Fatal(err)
	}

	want := EncryptionKey{Type: KeyTypePKCS11, PKCS11: &encryption.PKCS11Config{
		Library: library, TokenLabel: "ella", PINFile: pin, KeyLabel: "ella-core", Mechanism: encryption.MechanismRSAOAEP,
	}}
	if !reflect.DeepEqual(got.Key, want) {
		t.Fatalf("encryption.key = %+v, want %+v", got.Key, want)
	}

	for name, text := range map[string]string{
		"no block":         "encryption:\n  key:\n    type: pkcs11\n",
		"relative library": block("      library: libtoken.so\n      token-label: ella\n      pin-file: " + pin + "\n      key-label: k\n      mechanism: aes-gcm\n"),
		"missing library":  block("      library: " + filepath.Join(dir, "none.so") + "\n      token-label: ella\n      pin-file: " + pin + "\n      key-label: k\n      mechanism: aes-gcm\n"),
		"no token":         block("      library: " + library + "\n      pin-file: " + pin + "\n      key-label: k\n      mechanism: aes-gcm\n"),
		"token and slot":   block("      library: " + library + "\n      token-label: ella\n      slot: 1\n      pin-file: " + pin + "\n      key-label: k\n      mechanism: aes-gcm\n"),
		"no key label":     block("      library: " + library + "\n      token-label: ella\n      pin-file: " + pin + "\n      mechanism: aes-gcm\n"),
		"bad mechanism":    block("      library: " + library + "\n      token-label: ella\n      pin-file: " + pin + "\n      key-label: k\n      mechanism: des\n"),
		"no PIN file":      block("      library: " + library + "\n      token-label: ella\n      key-label: k\n      mechanism: aes-gcm\n"),
		"open PIN file":    block("      library: " + library + "\n      token-label: ella\n      pin-file: " + openPIN + "\n      key-label: k\n      mechanism: aes-gcm\n"),
		"file and pkcs11":  "encryption:\n  key:\n    type: pkcs11\n    file:\n      path: /x\n    pkcs11:\n" + valid,
		"pkcs11 on a file": "encryption:\n  key:\n    type: file\n    pkcs11:\n" + valid,
	} {
		if _, err := validateEncryption(parseEncryption(t, text), db); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}
