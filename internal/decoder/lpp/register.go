// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package lpp

import nasie "github.com/ellanetworks/core/decoder/nas"

func init() {
	nasie.LPPDecoder = func(raw []byte) any { return Decode(raw) }
}
