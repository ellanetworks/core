// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import "fmt"

const MaxPasswordBytes = 80

func ValidatePassword(password string) error {
	if len(password) > MaxPasswordBytes {
		return fmt.Errorf("password must not exceed %d bytes", MaxPasswordBytes)
	}

	return nil
}

func validatePeerPasswords(peers []BGPPeer) error {
	for _, peer := range peers {
		if err := ValidatePassword(peer.Password); err != nil {
			return fmt.Errorf("BGP peer %s: %w", peer.Address, err)
		}
	}

	return nil
}
