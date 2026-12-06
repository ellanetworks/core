// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package runtime

import (
	"context"
	"strings"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/mme"
)

type emergencyIdentities struct {
	db  *db.Database
	amf *amf.AMF
	mme *mme.MME
}

func (e emergencyIdentities) Identities(ctx context.Context, supi etsi.SUPI) (string, string) {
	var msisdn string

	if sub, err := e.db.GetSubscriber(ctx, supi.IMSI()); err == nil {
		msisdn = strings.TrimPrefix(sub.Msisdn, "+")
	}

	return msisdn, e.imeisv(supi)
}

func (e emergencyIdentities) imeisv(supi etsi.SUPI) string {
	if ue, ok := e.amf.LookupUeBySupi(supi); ok {
		if v, ok := strings.CutPrefix(ue.Imei().String(), "imeisv-"); ok {
			return v
		}
	}

	if ue, ok := e.mme.LookupUeByIMSI(supi.IMSI()); ok {
		if v, ok := strings.CutPrefix(ue.Equipment().String(), "imeisv-"); ok {
			return v
		}
	}

	return ""
}
