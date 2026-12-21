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
	prev := ue.eventSupiLocked()
	ue.claimed = supi
	ue.identityPending = false
	ue.mu.Unlock()

	if prev.IsIMSI() && prev != supi {
		ue.Conn().identityChanged()
	}
}

func (ue *UeContext) KeepEventIdentity() {
	ue.mu.Lock()
	ue.identityPending = false
	ue.mu.Unlock()
}

func (ue *UeContext) eventSupiLocked() etsi.SUPI {
	if ue.identityPending {
		return etsi.SUPI{}
	}

	if ue.claimed.IsIMSI() {
		return ue.claimed
	}

	return ue.supi
}

func (ue *UeContext) eventIMSI() string {
	if ue == nil {
		return ""
	}

	ue.mu.Lock()
	supi := ue.eventSupiLocked()
	ue.mu.Unlock()

	if supi.IsIMSI() {
		return supi.IMSI()
	}

	return ""
}

func (ueConn *UeConn) identityChanged() {
	if ueConn == nil {
		return
	}

	if at := ueConn.lastEventAt.Load(); at > 0 {
		ueConn.identitySince.Store(at)
	}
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

		if stored := ueConn.RanUeNgapID(); ids.ranID != nil && stored != models.RanUeNgapIDUnspecified && stored != models.RanUeNgapID(*ids.ranID) {
			return ev
		}
	}

	ue := ueConn.UeContext()
	imsi := ue.eventIMSI()

	if ids.fromSource {
		ev.IMSI = imsi

		return ev
	}

	ranUeID := int64(ueConn.RanUeNgapID())
	ueConn.lastEventAt.Store(dbwriter.EpochMillis(at))

	if imsi == "" && ue == nil {
		if tagged := ueConn.taggedIMSI.Load(); tagged != nil {
			imsi = *tagged
		}
	}

	ev.IMSI = imsi
	ev.Attributions = ueConn.attributions(radioRef, ranUeID, imsi)

	return ev
}

func (ueConn *UeConn) attributions(radioRef string, ranUeID int64, imsi string) []*dbwriter.RadioEventAttribution {
	var out []*dbwriter.RadioEventAttribution

	if since := ueConn.identitySince.Swap(0); since > 0 {
		ueConn.eventSince.Store(since)

		if prev := ueConn.taggedIMSI.Swap(nil); prev != nil {
			out = append(out, &dbwriter.RadioEventAttribution{RadioRef: radioRef, RanUeID: ranUeID, Since: since, Previous: *prev})
		}
	}

	if prev := ueConn.taggedIMSI.Load(); imsi != "" && (prev == nil || *prev != imsi) {
		if ueConn.taggedIMSI.CompareAndSwap(prev, &imsi) {
			if since := ueConn.eventSince.Load(); since > 0 {
				out = append(out, &dbwriter.RadioEventAttribution{RadioRef: radioRef, RanUeID: ranUeID, Since: since, IMSI: imsi})
			}
		}
	}

	return out
}
