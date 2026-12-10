// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package impl

import "errors"

var ErrPLMNIdentity = errors.New("ap: invalid PLMN identity")

const plmnFiller = 0x0F

func EncodePLMNIdentity(mcc, mnc string) ([3]byte, error) {
	if len(mcc) != 3 || (len(mnc) != 2 && len(mnc) != 3) {
		return [3]byte{}, ErrPLMNIdentity
	}

	digits := []byte(mcc + mnc)
	for i, c := range digits {
		if c < '0' || c > '9' {
			return [3]byte{}, ErrPLMNIdentity
		}

		digits[i] = c - '0'
	}

	if len(mnc) == 2 {
		digits = append(digits[:3], plmnFiller, digits[3], digits[4])
	}

	return [3]byte{
		digits[1]<<4 | digits[0],
		digits[3]<<4 | digits[2],
		digits[5]<<4 | digits[4],
	}, nil
}

func DecodePLMNIdentity(b [3]byte) (mcc, mnc string, err error) {
	digits := []byte{b[0] & 0x0F, b[0] >> 4, b[1] & 0x0F, b[1] >> 4, b[2] & 0x0F, b[2] >> 4}
	if digits[3] == plmnFiller {
		digits = append(digits[:3], digits[4:]...)
	}

	for i, d := range digits {
		if d > 9 {
			return "", "", ErrPLMNIdentity
		}

		digits[i] = '0' + d
	}

	return string(digits[:3]), string(digits[3:]), nil
}
