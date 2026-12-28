// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pws

import "slices"

const (
	etwsEarthquake         uint16 = 4352
	etwsTsunami            uint16 = 4353
	etwsEarthquakeTsunami  uint16 = 4354
	etwsTest               uint16 = 4355
	etwsOther              uint16 = 4356
	firstLocalLanguagePWS  uint16 = 4370
	lastLocalLanguagePWS   uint16 = 4382
	publicSafetyLocal      uint16 = 4396
	stateLocalWEATestLocal uint16 = 4398
)

func IsETWS(messageIdentifier uint16) bool {
	return messageIdentifier >= etwsEarthquake && messageIdentifier <= etwsOther
}

func ValidMessageIdentifier(messageIdentifier uint16) bool {
	if IsETWS(messageIdentifier) {
		return true
	}

	if messageIdentifier >= firstLocalLanguagePWS && messageIdentifier <= lastLocalLanguagePWS {
		return true
	}

	return slices.Contains([]uint16{publicSafetyLocal, stateLocalWEATestLocal}, messageIdentifier)
}

func etwsWarningTypeValue(messageIdentifier uint16) uint8 {
	switch messageIdentifier {
	case etwsEarthquake:
		return 0
	case etwsTsunami:
		return 1
	case etwsEarthquakeTsunami:
		return 2
	case etwsTest:
		return 3
	default:
		return 4
	}
}
