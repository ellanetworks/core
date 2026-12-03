// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ellanetworks/core/internal/encryption"
)

const (
	KeyTypeFile   = "file"
	KeyTypePKCS11 = "pkcs11"

	defaultKeyFile = "encryption.key"
)

type EncryptionYaml struct {
	Key         EncryptionKeyYaml  `yaml:"key"`
	PreviousKey *EncryptionKeyYaml `yaml:"previous-key"`
}

type EncryptionKeyYaml struct {
	Type   string         `yaml:"type"`
	File   FileKeyYaml    `yaml:"file"`
	PKCS11 *PKCS11KeyYaml `yaml:"pkcs11"`
}

type FileKeyYaml struct {
	Path string `yaml:"path"`
}

type PKCS11KeyYaml struct {
	Library    string `yaml:"library"`
	TokenLabel string `yaml:"token-label"`
	Slot       *uint  `yaml:"slot"`
	PINFile    string `yaml:"pin-file"`
	KeyLabel   string `yaml:"key-label"`
	Mechanism  string `yaml:"mechanism"`
}

type Encryption struct {
	Key         EncryptionKey
	PreviousKey *EncryptionKey
}

type EncryptionKey struct {
	Type     string
	FilePath string
	PKCS11   *encryption.PKCS11Config
}

func validateEncryption(e EncryptionYaml, dbPath string) (Encryption, error) {
	key, err := validateEncryptionKey(e.Key, "encryption.key", filepath.Join(filepath.Dir(dbPath), defaultKeyFile), true)
	if err != nil {
		return Encryption{}, err
	}

	out := Encryption{Key: key}

	if e.PreviousKey == nil {
		return out, nil
	}

	previous, err := validateEncryptionKey(*e.PreviousKey, "encryption.previous-key", "", false)
	if err != nil {
		return Encryption{}, err
	}

	if previous.same(key) {
		return Encryption{}, errors.New("encryption.previous-key must not be encryption.key")
	}

	out.PreviousKey = &previous

	return out, nil
}

func validateEncryptionKey(k EncryptionKeyYaml, name, defaultPath string, mayBeMissing bool) (EncryptionKey, error) {
	if k.Type == "" {
		k.Type = KeyTypeFile
	}

	switch k.Type {
	case KeyTypeFile:
		return validateFileKey(k, name, defaultPath, mayBeMissing)
	case KeyTypePKCS11:
		return validatePKCS11Key(k, name)
	default:
		return EncryptionKey{}, fmt.Errorf("%s.type %q is not supported: use %q or %q", name, k.Type, KeyTypeFile, KeyTypePKCS11)
	}
}

func validateFileKey(k EncryptionKeyYaml, name, defaultPath string, mayBeMissing bool) (EncryptionKey, error) {
	if k.PKCS11 != nil {
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11 is set but %s.type is %q", name, name, k.Type)
	}

	path := k.File.Path
	if path == "" {
		path = defaultPath
	}

	if path == "" {
		return EncryptionKey{}, fmt.Errorf("%s.file.path is required", name)
	}

	_, err := encryption.LoadFileKey(path)

	switch {
	case err == nil:
	case mayBeMissing && errors.Is(err, fs.ErrNotExist):
	default:
		return EncryptionKey{}, fmt.Errorf("%s.file.path: %w", name, err)
	}

	return EncryptionKey{Type: KeyTypeFile, FilePath: path}, nil
}

func validatePKCS11Key(k EncryptionKeyYaml, name string) (EncryptionKey, error) {
	p := k.PKCS11

	switch {
	case k.File.Path != "":
		return EncryptionKey{}, fmt.Errorf("%s.file is set but %s.type is %q", name, name, k.Type)
	case p == nil:
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11 is required", name)
	case p.Library == "":
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11.library is required", name)
	case !filepath.IsAbs(p.Library):
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11.library must be an absolute path", name)
	case (p.TokenLabel == "") == (p.Slot == nil):
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11 needs one of token-label or slot", name)
	case p.KeyLabel == "":
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11.key-label is required", name)
	case p.Mechanism != encryption.MechanismAESGCM && p.Mechanism != encryption.MechanismRSAOAEP:
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11.mechanism %q is not supported: use %q or %q", name, p.Mechanism,
			encryption.MechanismAESGCM, encryption.MechanismRSAOAEP)
	case p.PINFile == "":
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11.pin-file is required", name)
	}

	if _, err := os.Stat(p.Library); err != nil {
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11.library: %w", name, err)
	}

	pin, err := encryption.ReadPIN(p.PINFile)
	if err != nil {
		return EncryptionKey{}, fmt.Errorf("%s.pkcs11.pin-file: %w", name, err)
	}

	clear(pin)

	return EncryptionKey{
		Type: KeyTypePKCS11,
		PKCS11: &encryption.PKCS11Config{
			Library:    p.Library,
			TokenLabel: p.TokenLabel,
			Slot:       p.Slot,
			PINFile:    p.PINFile,
			KeyLabel:   p.KeyLabel,
			Mechanism:  p.Mechanism,
		},
	}, nil
}

func (k EncryptionKey) same(o EncryptionKey) bool {
	switch {
	case k.Type != o.Type:
		return false
	case k.Type == KeyTypeFile:
		return filepath.Clean(k.FilePath) == filepath.Clean(o.FilePath)
	default:
		return k.PKCS11.Library == o.PKCS11.Library && k.PKCS11.TokenLabel == o.PKCS11.TokenLabel &&
			equalSlots(k.PKCS11.Slot, o.PKCS11.Slot) && k.PKCS11.KeyLabel == o.PKCS11.KeyLabel
	}
}

func equalSlots(a, b *uint) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
