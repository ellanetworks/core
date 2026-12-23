// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/netip"
	"os"

	"github.com/cilium/ebpf/ringbuf"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/upf/engine"
	"go.uber.org/zap"
)

const (
	gtpuFlagsGPDU          = 0x30
	gtpuFlagsGPDUExtension = 0x34
	gtpuExtPDUSession      = 0x85
	gtpuPDUTypeUplink      = 0x10
)

var errNoN3Address = errors.New("no N3 address to inject from")

func (u *UPF) listenForControlPlaneDelivery() {
	var record ringbuf.Record

	for {
		err := u.cpDeliveryReader.ReadInto(&record)
		if errors.Is(err, os.ErrClosed) {
			return
		}

		if err != nil {
			logger.UpfLog.Warn("control plane delivery ring buffer read error", zap.Error(err))
			continue
		}

		hdr, packet, ok := parseDlBufferRecord(record.RawSample)
		if !ok {
			logger.UpfLog.Warn("malformed control plane delivery record")
			continue
		}

		session := u.se.GetSession(hdr.LocalSEID)
		if session == nil {
			logger.UpfLog.Debug("control plane delivery for an unknown session", logger.SEID(hdr.LocalSEID))
			continue
		}

		u.smf.HandleControlPlaneDownlink(u.ctx, session.SEID, bytes.Clone(packet))
	}
}

func (u *UPF) InjectUplink(teid uint32, qfi uint8, s1u bool, packet []byte) error {
	if u.fragResponder == nil {
		return errors.New("uplink injection is unavailable")
	}

	n3IPv4, n3IPv6 := u.se.N3Addresses()

	local := n3IPv4
	if !local.IsValid() {
		local = n3IPv6
	}

	if !local.IsValid() {
		return errNoN3Address
	}

	endpoint := netip.AddrPortFrom(local, gtpuPort)

	return u.fragResponder.inject(engine.GTPUDatagram{
		Local:   endpoint,
		Peer:    endpoint,
		Payload: uplinkGPDU(teid, qfi, s1u, packet),
	})
}

func uplinkGPDU(teid uint32, qfi uint8, s1u bool, packet []byte) []byte {
	if s1u {
		pdu := make([]byte, gtpuMinHeader+len(packet))
		pdu[0] = gtpuFlagsGPDU
		pdu[1] = gtpuMsgGPDU
		binary.BigEndian.PutUint16(pdu[2:4], uint16(len(packet)))
		binary.BigEndian.PutUint32(pdu[4:8], teid)
		copy(pdu[gtpuMinHeader:], packet)

		return pdu
	}

	const extended = gtpuMinHeader + 4 + 4

	pdu := make([]byte, extended+len(packet))
	pdu[0] = gtpuFlagsGPDUExtension
	pdu[1] = gtpuMsgGPDU
	binary.BigEndian.PutUint16(pdu[2:4], uint16(8+len(packet)))
	binary.BigEndian.PutUint32(pdu[4:8], teid)
	pdu[11] = gtpuExtPDUSession
	pdu[12] = 1
	pdu[13] = gtpuPDUTypeUplink
	pdu[14] = qfi & 0x3f
	copy(pdu[extended:], packet)

	return pdu
}
