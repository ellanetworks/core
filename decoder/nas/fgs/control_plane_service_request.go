// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package fgs

import (
	"github.com/ellanetworks/core/decoder/utils"
	"github.com/ellanetworks/core/nas/fgs"
)

type CIoTSmallDataContainer struct {
	DataType              *utils.EnumField `json:"data_type,omitempty"`
	DDX                   *utils.EnumField `json:"ddx,omitempty"`
	PDUSessionID          *uint8           `json:"pdu_session_id,omitempty"`
	AdditionalInformation *utils.RawOctets `json:"additional_information,omitempty"`
	Data                  *utils.RawOctets `json:"data,omitempty"`
	Ciphered              *utils.RawOctets `json:"ciphered,omitempty"`

	value []byte
}

func ciotSmallDataContainer(c *fgs.CIoTSmallDataContainer) *CIoTSmallDataContainer {
	if c == nil {
		return nil
	}

	dataType := utils.NamedEnum(uint8(c.DataType), c.DataType.Name())
	value, _ := c.MarshalBinary()

	out := &CIoTSmallDataContainer{
		DataType:              &dataType,
		AdditionalInformation: utils.NewRawOctets(c.AdditionalInformation),
		Data:                  utils.NewRawOctets(c.Data),
		value:                 value,
	}

	switch c.DataType {
	case fgs.CIoTSmallDataTypeControlPlaneUserData:
		out.DDX = downlinkDataExpected(&c.DDX)
		out.PDUSessionID = sessionIDPtr(&c.PDUSessionID)
	case fgs.CIoTSmallDataTypeLocationServices:
		out.DDX = downlinkDataExpected(&c.DDX)
	}

	return out
}

func hideCipheredContainers(m *ControlPlaneServiceRequest) {
	if c := m.CIoTSmallDataContainer; c != nil {
		m.CIoTSmallDataContainer = &CIoTSmallDataContainer{Ciphered: utils.NewRawOctets(c.value)}
	}

	if m.NASMessageContainer != nil {
		m.NASMessageContainer.Decoded = nil
	}
}

func downlinkDataExpected(d *fgs.DownlinkDataExpected) *utils.EnumField {
	if d == nil {
		return nil
	}

	v := utils.NamedEnum(uint8(*d), d.Name())

	return &v
}

type ControlPlaneServiceRequest struct {
	ControlPlaneServiceType     utils.EnumField           `json:"control_plane_service_type"`
	NgKSI                       utils.KeySetIdentifier    `json:"ngksi"`
	CIoTSmallDataContainer      *CIoTSmallDataContainer   `json:"ciot_small_data_container,omitempty"`
	PayloadContainerType        *utils.EnumField          `json:"payload_container_type,omitempty"`
	PayloadContainer            *PayloadContainer         `json:"payload_container,omitempty"`
	PDUSessionID                *uint8                    `json:"pdu_session_id,omitempty"`
	PDUSessionStatus            []PDUSessionStatusPDU     `json:"pdu_session_status,omitempty"`
	ReleaseAssistanceIndication *utils.EnumField          `json:"release_assistance_indication,omitempty"`
	UplinkDataStatus            []UplinkDataStatusPDU     `json:"uplink_data_status,omitempty"`
	NASMessageContainer         *NASMessageContainer      `json:"nas_message_container,omitempty"`
	AdditionalInformation       *utils.RawOctets          `json:"additional_information,omitempty"`
	AllowedPDUSessionStatus     []AllowedPDUSessionStatus `json:"allowed_pdu_session_status,omitempty"`
	UERequestType               *utils.RawOctets          `json:"ue_request_type,omitempty"`
	PagingRestriction           *utils.RawOctets          `json:"paging_restriction,omitempty"`

	UnrecognizedIEs []utils.RawIE `json:"unrecognized_ies,omitempty"`
}

func buildControlPlaneServiceRequest(msg *fgs.ControlPlaneServiceRequest) *ControlPlaneServiceRequest {
	out := &ControlPlaneServiceRequest{
		ControlPlaneServiceType:     utils.NamedEnum(uint8(msg.ControlPlaneServiceType), msg.ControlPlaneServiceType.Name()),
		NgKSI:                       utils.NewKeySetIdentifier(msg.NgKSI),
		CIoTSmallDataContainer:      ciotSmallDataContainer(msg.CIoTSmallDataContainer),
		PDUSessionID:                sessionIDPtr(msg.PDUSessionID),
		PDUSessionStatus:            decodePDUSessionStatus(msg.PDUSessionStatus),
		ReleaseAssistanceIndication: downlinkDataExpected(msg.ReleaseAssistanceIndication),
		NASMessageContainer:         nasMessageContainer(msg.NASMessageContainer),
		AdditionalInformation:       utils.NewRawOctets(msg.AdditionalInformation),
		UERequestType:               utils.NewRawOctets(msg.UERequestType),
		PagingRestriction:           utils.NewRawOctets(msg.PagingRestriction),
		UnrecognizedIEs:             utils.RawIEs(msg.Unrecognized),
	}

	if msg.PayloadContainerType != nil {
		pct := utils.NamedEnum(uint8(*msg.PayloadContainerType), msg.PayloadContainerType.Name())
		out.PayloadContainerType = &pct
	}

	if msg.PayloadContainer != nil {
		var pct fgs.PayloadContainerType
		if msg.PayloadContainerType != nil {
			pct = *msg.PayloadContainerType
		}

		pc := buildULPayloadContainer(pct, msg.PayloadContainer)
		out.PayloadContainer = &pc
	}

	if msg.UplinkDataStatus != nil {
		for i := 1; i < 16; i++ {
			out.UplinkDataStatus = append(out.UplinkDataStatus, UplinkDataStatusPDU{PDUSessionID: i, Active: msg.UplinkDataStatus.PSI[i]})
		}
	}

	if msg.AllowedPDUSessionStatus != nil {
		for i := 1; i < 16; i++ {
			out.AllowedPDUSessionStatus = append(out.AllowedPDUSessionStatus, AllowedPDUSessionStatus{PDUSessionID: i, Active: msg.AllowedPDUSessionStatus.PSI[i]})
		}
	}

	return out
}
