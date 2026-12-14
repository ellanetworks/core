// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"testing"

	naslib "github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
)

func TestExtendedDRXRendering(t *testing.T) {
	got := ExtendedDRX(&naslib.ExtendedDRXParameters{Value: 1, PagingTimeWindow: 0})

	if got.WBS1Cycle != "10.24s" || got.WBS1PagingTimeWindow != "1.28s" {
		t.Errorf("got %+v, want a 10.24s cycle and a 1.28s window", got)
	}

	if ExtendedDRX(nil) != nil {
		t.Error("absent eDRX rendered")
	}
}

func TestUsageSettingRendering(t *testing.T) {
	v := fgs.UsageSettingDataCentric

	if got := UsageSetting(&v); got.Label != "data centric" || got.Unknown {
		t.Errorf("got %+v, want a known \"data centric\"", got)
	}

	if UsageSetting[fgs.UsageSetting](nil) != nil {
		t.Error("absent usage setting rendered")
	}
}
