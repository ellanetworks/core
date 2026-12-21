// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"
	"time"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/dbwriter"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/ngap"
)

type connOpenedAtKey struct{}

type pagedUEKey struct{}

func WithConnOpenedAt(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, connOpenedAtKey{}, at)
}

func connOpenedAt(ctx context.Context) (time.Time, bool) {
	at, ok := ctx.Value(connOpenedAtKey{}).(time.Time)

	return at, ok
}

func withPagedUE(ctx context.Context, ue *UeContext) context.Context {
	return context.WithValue(ctx, pagedUEKey{}, ue)
}

func pagedUEOf(ctx context.Context) *UeContext {
	ue, _ := ctx.Value(pagedUEKey{}).(*UeContext)

	return ue
}

func (ueConn *UeConn) OpenedBy(ctx context.Context) {
	if at, ok := connOpenedAt(ctx); ok {
		ueConn.eventSince.Store(dbwriter.EpochMillis(at))
	}
}

func (ue *UeContext) setClaimedSupi(supi etsi.SUPI) {
	if ue == nil || !supi.IsIMSI() {
		return
	}

	ue.mu.Lock()
	ue.claimed = supi
	ue.mu.Unlock()
}

func (ue *UeContext) eventIMSI() string {
	if ue == nil {
		return ""
	}

	ue.mu.Lock()
	supi, claimed := ue.supi, ue.claimed
	ue.mu.Unlock()

	if supi.IsIMSI() {
		return supi.IMSI()
	}

	if claimed.IsIMSI() {
		return claimed.IMSI()
	}

	return ""
}

type ngapUEIDs struct {
	amfID      *ngap.AMFUENGAPID
	ranID      *ngap.RANUENGAPID
	fromSource bool
}

func peekNGAPUEIDs(raw []byte) ngapUEIDs {
	var ids ngapUEIDs

	pdu, err := ngap.ParseRawPDU(raw)
	if err != nil {
		return ids
	}

	if v, ok, err := pdu.AMFUENGAPID(); ok && err == nil {
		ids.amfID = &v
	} else if v, ok, err := pdu.SourceAMFUENGAPID(); ok && err == nil {
		ids.amfID = &v
		ids.fromSource = true
	}

	if v, ok, err := pdu.RANUENGAPID(); ok && err == nil {
		ids.ranID = &v
	}

	if ids.amfID == nil {
		if v, ok, err := pdu.UENGAPIDs(); ok && err == nil {
			switch {
			case v.UENGAPIDPair != nil:
				ids.amfID = &v.UENGAPIDPair.AMFUENGAPID
				ids.ranID = &v.UENGAPIDPair.RANUENGAPID
			case v.AMFUENGAPID != nil:
				ids.amfID = v.AMFUENGAPID
			}
		}
	}

	return ids
}

func (a *AMF) radioEventUE(ctx context.Context, conn NGAPWriter, radioRef string, raw []byte, at time.Time) logger.UEEvent {
	ev := logger.UEEvent{At: at}

	if !logger.RadioEventsStored() {
		return ev
	}

	ids := peekNGAPUEIDs(raw)

	if ids.ranID != nil {
		v := int64(*ids.ranID)
		ev.RanUeID = &v
	}

	if ids.amfID == nil {
		if ids.ranID == nil {
			ev.IMSI = pagedUEOf(ctx).eventIMSI()
		}

		return ev
	}

	ueConn := a.LookupUeConn(models.AmfUeNgapID(*ids.amfID))
	if ueConn == nil {
		return ev
	}

	if !ids.fromSource {
		if ueConn.Conn() != conn {
			return ev
		}

		if ids.ranID != nil && ueConn.RanUeNgapID() != models.RanUeNgapID(*ids.ranID) {
			return ev
		}
	}

	imsi := ueConn.UeContext().eventIMSI()
	if imsi == "" {
		if tagged := ueConn.taggedIMSI.Load(); tagged != nil {
			imsi = *tagged
		}
	}

	if imsi == "" {
		return ev
	}

	ev.IMSI = imsi

	if ids.fromSource || !ueConn.taggedIMSI.CompareAndSwap(nil, &imsi) {
		return ev
	}

	if since := ueConn.eventSince.Load(); since > 0 {
		ev.Attribution = &dbwriter.RadioEventAttribution{
			RadioRef: radioRef,
			RanUeID:  int64(ueConn.RanUeNgapID()),
			Since:    since,
			IMSI:     imsi,
		}
	}

	return ev
}
