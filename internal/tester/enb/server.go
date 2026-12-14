// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package enb

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/ellanetworks/core/internal/tester/air"
	"github.com/ellanetworks/core/internal/tester/gnb"
	"github.com/ellanetworks/core/internal/tester/logger"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"github.com/ellanetworks/core/sctp"
	"go.uber.org/zap"
)

// n2DialTimeout bounds the handshake so a core that never answers the INIT
// fails start-up instead of hanging.
const n2DialTimeout = 2 * time.Second

type NgeNB struct {
	*gnb.GnodeB
	EnbID   string
	CEModeB bool
	LTEM    bool
}

func Start(
	EnbID string,
	MCC string,
	MNC string,
	SST int32,
	SD string,
	DNN string,
	TAC string,
	Name string,
	coreN2Address string,
	enbN2Address string,
	enbN3Address string,
) (*NgeNB, error) {
	return start(EnbID, MCC, MNC, SST, SD, DNN, TAC, Name, coreN2Address, enbN2Address, enbN3Address, false)
}

func StartNBIoT(
	EnbID string,
	MCC string,
	MNC string,
	SST int32,
	SD string,
	DNN string,
	TAC string,
	Name string,
	coreN2Address string,
	enbN2Address string,
	enbN3Address string,
) (*NgeNB, error) {
	return start(EnbID, MCC, MNC, SST, SD, DNN, TAC, Name, coreN2Address, enbN2Address, enbN3Address, true)
}

func start(
	EnbID string,
	MCC string,
	MNC string,
	SST int32,
	SD string,
	DNN string,
	TAC string,
	Name string,
	coreN2Address string,
	enbN2Address string,
	enbN3Address string,
	nbIoT bool,
) (*NgeNB, error) {
	rem, err := sctp.ResolveSCTPAddr("sctp", coreN2Address)
	if err != nil {
		return nil, fmt.Errorf("could not resolve Ella Core SCTP address: %w", err)
	}

	localAddr := &sctp.SCTPAddr{
		IPAddrs: []net.IPAddr{
			{IP: net.ParseIP(enbN2Address)},
		},
	}

	dialCtx, cancel := context.WithTimeout(context.Background(), n2DialTimeout)
	defer cancel()

	n2Conn, err := sctp.Dial(
		dialCtx,
		"sctp",
		localAddr,
		rem,
		sctp.InitMsg{NumOstreams: 2, MaxInstreams: 2})
	if err != nil {
		return nil, fmt.Errorf("could not dial SCTP: %w", err)
	}

	var (
		n3Conn         *net.UDPConn
		enbN3IPAddress netip.Addr
	)

	if enbN3Address != "" {
		laddr := &net.UDPAddr{
			IP:   net.ParseIP(enbN3Address),
			Port: 2152,
		}

		n3Conn, err = net.ListenUDP("udp", laddr)
		if err != nil {
			return nil, fmt.Errorf("could not listen on GTP-U UDP address %s: %v", enbN3Address, err)
		}

		if err := n3Conn.SetReadBuffer(gnb.N3ReadBufferBytes); err != nil {
			return nil, fmt.Errorf("could not size the GTP-U receive buffer: %v", err)
		}

		enbN3IPAddress, err = netip.ParseAddr(enbN3Address)
		if err != nil {
			return nil, fmt.Errorf("could not parse eNB N3 IP address: %v", err)
		}
	}

	gnodeB := gnb.NewGnodeB(
		EnbID,
		MCC,
		MNC,
		SST,
		SD,
		DNN,
		TAC,
		Name,
		n2Conn,
		n3Conn,
		enbN3IPAddress,
	)

	if n3Conn != nil {
		go gnodeB.GTPReader()
	}

	ngeNB := &NgeNB{
		GnodeB: gnodeB,
		EnbID:  EnbID,
	}

	opts := &NGSetupRequestOpts{
		EnbID: ngeNB.EnbID,
		Mcc:   ngeNB.MCC,
		Mnc:   ngeNB.MNC,
		Sst:   ngeNB.SST,
		Tac:   ngeNB.TAC,
		Name:  ngeNB.Name,
		NBIoT: nbIoT,
	}

	pdu, err := BuildNGSetupRequest(opts)
	if err != nil {
		return nil, fmt.Errorf("couldn't build NGSetupRequest: %v", err)
	}

	err = ngeNB.SendMessage(pdu, gnb.NGAPProcedureNGSetupRequest)
	if err != nil {
		return nil, fmt.Errorf("could not send NGSetupRequest: %v", err)
	}

	logger.GnbLogger.Debug(
		"Sent NGSetupRequest",
		zap.String("MCC", opts.Mcc),
		zap.String("MNC", opts.Mnc),
		zap.Int32("SST", opts.Sst),
		zap.String("TAC", opts.Tac),
		zap.String("Name", opts.Name),
	)

	return ngeNB, nil
}

func (n *NgeNB) RAT() air.RAT {
	return air.RATEUTRA
}

func (n *NgeNB) SendInitialUEMessage(nasPDU []byte, ranUENGAPID int64, guti5G []byte, cause ngap.RRCEstablishmentCause) error {
	selMcc, selMnc := n.SelectedPLMN(ranUENGAPID)

	opts := &InitialUEMessageOpts{
		SelectedMcc:           selMcc,
		SelectedMnc:           selMnc,
		Mcc:                   n.MCC,
		Mnc:                   n.MNC,
		EnbID:                 n.EnbID,
		Tac:                   n.TAC,
		RanUENGAPID:           ranUENGAPID,
		NasPDU:                nasPDU,
		Guti5g:                guti5G,
		RRCEstablishmentCause: cause,
		CEModeB:               n.CEModeB,
		LTEM:                  n.LTEM,
		NoUEContextRequest:    isControlPlaneServiceRequest(nasPDU),
	}

	pkt, err := BuildInitialUEMessage(opts)
	if err != nil {
		return fmt.Errorf("couldn't build InitialUEMessage: %v", err)
	}

	if u, err := n.LoadUE(ranUENGAPID); err == nil {
		if k, ok := u.(air.ASKeyHolder); ok {
			k.NoteInitialNAS(nasPDU)
		}
	}

	err = n.SendToRan(pkt, gnb.NGAPProcedureInitialUEMessage)
	if err != nil {
		return fmt.Errorf("could not send InitialUEMessage: %v", err)
	}

	logger.GnbLogger.Debug(
		"Sent Initial UE Message",
		zap.String("ENB ID", n.EnbID),
		zap.Int64("RAN UE NGAP ID", ranUENGAPID),
		zap.String("MCC", n.MCC),
		zap.String("MNC", n.MNC),
		zap.String("TAC", n.TAC),
	)

	return nil
}

func (n *NgeNB) SendUplinkNAS(nasPDU []byte, amfUENGAPID int64, ranUENGAPID int64) error {
	selMcc, selMnc := n.SelectedPLMN(ranUENGAPID)

	err := n.sendUplinkNASTransport(&UplinkNasTransportOpts{
		SelectedMcc: selMcc,
		SelectedMnc: selMnc,
		AMFUeNgapID: amfUENGAPID,
		RANUeNgapID: ranUENGAPID,
		Mcc:         n.MCC,
		Mnc:         n.MNC,
		EnbID:       n.EnbID,
		Tac:         n.TAC,
		NasPDU:      nasPDU,
	})
	if err != nil {
		return fmt.Errorf("could not send UplinkNASTransport: %v", err)
	}

	logger.GnbLogger.Debug(
		"Sent Uplink NAS Transport",
		zap.Int64("AMF UE NGAP ID", amfUENGAPID),
		zap.Int64("RAN UE NGAP ID", ranUENGAPID),
		zap.String("ENB ID", n.EnbID),
	)

	return nil
}

func (n *NgeNB) sendUplinkNASTransport(opts *UplinkNasTransportOpts) error {
	pdu, err := BuildUplinkNasTransport(opts)
	if err != nil {
		return fmt.Errorf("couldn't build UplinkNasTransport: %v", err)
	}

	return n.SendMessage(pdu, gnb.NGAPProcedureUplinkNASTransport)
}

func isControlPlaneServiceRequest(nasPDU []byte) bool {
	plain := nasPDU

	if sht, err := fgs.PeekSecurityHeaderType(nasPDU); err == nil && sht != fgs.SHTPlain {
		spm, err := fgs.ParseSecurityProtectedMessage(nasPDU)
		if err != nil {
			return false
		}

		plain = spm.UnverifiedPayload
	}

	mt, err := fgs.PeekMessageType(plain)

	return err == nil && mt == fgs.MsgControlPlaneServiceRequest
}
