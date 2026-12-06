// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pcf

import (
	"context"

	"github.com/ellanetworks/core/diameter/rx"
	"github.com/ellanetworks/core/etsi"
)

type Identities interface {
	Identities(ctx context.Context, supi etsi.SUPI) (msisdn, imeisv string)
}

func (p *PCF) SetIdentities(i Identities) {
	p.mu.Lock()
	p.identities = i
	p.mu.Unlock()
}

func (p *PCF) identitiesOf(ctx context.Context, s *rxSession) ([]rx.SubscriptionID, *rx.UserEquipmentInfo) {
	p.mu.Lock()
	a, ok := p.associations[s.ref]
	source := p.identities
	p.mu.Unlock()

	if !ok {
		return nil, nil
	}

	supi := a.context.Supi

	var ids []rx.SubscriptionID

	if imsi := supi.IMSI(); imsi != "" {
		ids = append(ids, rx.SubscriptionID{Type: rx.SubscriptionIDIMSI, Data: imsi})
	}

	if source == nil {
		return ids, nil
	}

	msisdn, imeisv := source.Identities(ctx, supi)
	if msisdn != "" {
		ids = append(ids, rx.SubscriptionID{Type: rx.SubscriptionIDE164, Data: msisdn})
	}

	if imeisv == "" {
		return ids, nil
	}

	return ids, &rx.UserEquipmentInfo{Type: rx.UserEquipmentIMEISV, Value: []byte(imeisv)}
}
