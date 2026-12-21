// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"time"

	"github.com/ellanetworks/core/internal/dbwriter"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/s1ap"
)

type connOpenedAtKey struct{}

type pagedUEKey struct{}

func WithConnOpenedAt(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, connOpenedAtKey{}, at)
}

func withPagedUE(ctx context.Context, ue *UeContext) context.Context {
	return context.WithValue(ctx, pagedUEKey{}, ue)
}

func pagedUEOf(ctx context.Context) *UeContext {
	ue, _ := ctx.Value(pagedUEKey{}).(*UeContext)

	return ue
}

func (c *UeConn) OpenedBy(ctx context.Context) {
	if c == nil {
		return
	}

	if at, ok := ctx.Value(connOpenedAtKey{}).(time.Time); ok {
		c.eventSince.Store(dbwriter.EpochMillis(at))
	}
}

func (ue *UeContext) MarkSubscriberKnown() {
	if ue == nil {
		return
	}

	ue.mu.Lock()
	ue.eventKnown = ue.supi.IsIMSI()
	ue.mu.Unlock()
}

func (ue *UeContext) eventIMSI() string {
	if ue == nil {
		return ""
	}

	ue.mu.Lock()
	defer ue.mu.Unlock()

	if !ue.eventKnown || !ue.supi.IsIMSI() {
		return ""
	}

	return ue.supi.IMSI()
}

type s1apUEIDs struct {
	mmeID      *s1ap.MMEUES1APID
	enbID      *s1ap.ENBUES1APID
	fromSource bool
}

func peekS1APUEIDs(raw []byte) s1apUEIDs {
	var ids s1apUEIDs

	pdu, err := s1ap.ParseRawPDU(raw)
	if err != nil {
		return ids
	}

	if v, ok, err := pdu.MMEUES1APID(); ok && err == nil {
		ids.mmeID = &v
	} else if v, ok, err := pdu.SourceMMEUES1APID(); ok && err == nil {
		ids.mmeID = &v
		ids.fromSource = true
	}

	if v, ok, err := pdu.ENBUES1APID(); ok && err == nil {
		ids.enbID = &v
	}

	if ids.mmeID == nil {
		if v, ok, err := pdu.UES1APIDs(); ok && err == nil {
			switch {
			case v.UES1APIDPair != nil:
				ids.mmeID = &v.UES1APIDPair.MMEUES1APID
				ids.enbID = &v.UES1APIDPair.ENBUES1APID
			case v.MMEUES1APID != nil:
				ids.mmeID = v.MMEUES1APID
			}
		}
	}

	return ids
}

func (m *MME) lookupConn(id s1ap.MMEUES1APID) *UeConn {
	m.mu.RLock()
	defer m.mu.RUnlock()

	return m.conns[uint32(id)]
}

func (m *MME) radioEventUE(ctx context.Context, conn S1APWriter, radioRef string, raw []byte, at time.Time) logger.UEEvent {
	ev := logger.UEEvent{At: at}

	if !logger.RadioEventsStored() {
		return ev
	}

	ids := peekS1APUEIDs(raw)

	if ids.enbID != nil {
		v := int64(*ids.enbID)
		ev.RanUeID = &v
	}

	if ids.mmeID == nil {
		if ids.enbID == nil {
			ev.IMSI = pagedUEOf(ctx).eventIMSI()
		}

		return ev
	}

	c := m.lookupConn(*ids.mmeID)
	if c == nil {
		return ev
	}

	if !ids.fromSource {
		if c.Conn() != conn {
			return ev
		}

		if ids.enbID != nil && c.ENBUES1APID() != *ids.enbID {
			return ev
		}
	}

	imsi := c.ue.Load().eventIMSI()
	if imsi == "" {
		if tagged := c.taggedIMSI.Load(); tagged != nil {
			imsi = *tagged
		}
	}

	if imsi == "" {
		return ev
	}

	ev.IMSI = imsi

	if ids.fromSource || !c.taggedIMSI.CompareAndSwap(nil, &imsi) {
		return ev
	}

	if since := c.eventSince.Load(); since > 0 {
		ev.Attribution = &dbwriter.RadioEventAttribution{
			RadioRef: radioRef,
			RanUeID:  int64(c.ENBUES1APID()),
			Since:    since,
			IMSI:     imsi,
		}
	}

	return ev
}
