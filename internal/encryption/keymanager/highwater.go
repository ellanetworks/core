// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ellanetworks/core/internal/db"
)

const highWaterFile = "encryption.term"

var ErrKeysRolledBack = errors.New("the encryption keys were rolled back")

type highWater struct {
	KeyringID  []byte `json:"keyring_id"`
	ActiveTerm uint32 `json:"active_term"`
}

func (m *Manager) highWaterPath() string {
	return filepath.Join(m.dir, highWaterFile)
}

func (m *Manager) checkHighWater(st db.EncryptionKeys) error {
	raw, err := os.ReadFile(m.highWaterPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	var hw highWater
	if err := json.Unmarshal(raw, &hw); err != nil {
		return fmt.Errorf("read %s: %w", m.highWaterPath(), err)
	}

	if bytes.Equal(hw.KeyringID, st.KeyringID) && st.ActiveTerm < hw.ActiveTerm {
		return fmt.Errorf("%w: the active term is %d, and this node has seen %d", ErrKeysRolledBack, st.ActiveTerm,
			hw.ActiveTerm)
	}

	return nil
}

func (m *Manager) raiseHighWater(st db.EncryptionKeys) error {
	raw, err := os.ReadFile(m.highWaterPath())
	if err == nil {
		var hw highWater
		if json.Unmarshal(raw, &hw) == nil && bytes.Equal(hw.KeyringID, st.KeyringID) && hw.ActiveTerm >= st.ActiveTerm {
			return nil
		}
	}

	data, err := json.Marshal(highWater{KeyringID: st.KeyringID, ActiveTerm: st.ActiveTerm})
	if err != nil {
		return err
	}

	return writeFile(m.highWaterPath(), data)
}

func writeFile(path string, data []byte) error {
	tmp := path + ".tmp"

	f, err := os.OpenFile(filepath.Clean(tmp), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}

	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}

	if err := os.Rename(tmp, path); err != nil {
		return err
	}

	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}

	defer func() { _ = dir.Close() }()

	return dir.Sync()
}
