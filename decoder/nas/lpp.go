// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

var LPPDecoder func([]byte) any

func DecodeLPP(b []byte) any {
	if LPPDecoder == nil {
		return nil
	}

	return LPPDecoder(b)
}
