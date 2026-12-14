// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	nasie "github.com/ellanetworks/core/decoder/nas"
	"github.com/ellanetworks/core/decoder/utils"
	"github.com/ellanetworks/core/nas/eps"
)

type ControlPlaneServiceRequest struct {
	ControlPlaneServiceType utils.EnumField                    `json:"control_plane_service_type"`
	Active                  bool                               `json:"active"`
	NASKeySetIdentifier     utils.KeySetIdentifier             `json:"nas_key_set_identifier"`
	ESMMessageContainer     *utils.RawOctets                   `json:"esm_message_container,omitempty"`
	ESMContainer            *ESMMessage                        `json:"esm_container,omitempty"`
	NASMessageContainer     *utils.RawOctets                   `json:"nas_message_container,omitempty"`
	EPSBearerContextStatus  []nasie.EPSBearerContextStatusItem `json:"eps_bearer_context_status,omitempty"`
	DeviceProperties        *bool                              `json:"device_properties,omitempty"`
	UERequestType           *utils.RawOctets                   `json:"ue_request_type,omitempty"`
	PagingRestriction       *utils.RawOctets                   `json:"paging_restriction,omitempty"`

	UnrecognizedIEs []utils.RawIE `json:"unrecognized_ies,omitempty"`
}

func buildControlPlaneServiceRequest(msg *eps.ControlPlaneServiceRequest) *ControlPlaneServiceRequest {
	return &ControlPlaneServiceRequest{
		ControlPlaneServiceType: utils.NamedEnum(uint8(msg.ControlPlaneServiceType), msg.ControlPlaneServiceType.Name()),
		Active:                  msg.Active,
		NASKeySetIdentifier:     utils.NewKeySetIdentifier(msg.NASKeySetIdentifier),
		ESMMessageContainer:     utils.NewRawOctets(msg.ESMMessageContainer),
		ESMContainer:            decodeESMContainer(msg.ESMMessageContainer),
		NASMessageContainer:     utils.NewRawOctets(msg.NASMessageContainer),
		EPSBearerContextStatus:  nasie.EPSBearerContextStatus(msg.EPSBearerContextStatus),
		DeviceProperties:        msg.DeviceProperties,
		UERequestType:           utils.NewRawOctets(msg.UERequestType),
		PagingRestriction:       utils.NewRawOctets(msg.PagingRestriction),
		UnrecognizedIEs:         utils.RawIEs(msg.Unrecognized),
	}
}

type ESMDataTransport struct {
	UserDataContainer           *utils.RawOctets `json:"user_data_container,omitempty"`
	ReleaseAssistanceIndication *utils.EnumField `json:"release_assistance_indication,omitempty"`

	UnrecognizedIEs []utils.RawIE `json:"unrecognized_ies,omitempty"`
}

func buildESMDataTransport(msg *eps.ESMDataTransport) *ESMDataTransport {
	out := &ESMDataTransport{
		UserDataContainer: utils.NewRawOctets(msg.UserDataContainer),
		UnrecognizedIEs:   utils.RawIEs(msg.Unrecognized),
	}

	if msg.ReleaseAssistanceIndication != nil {
		ddx := utils.NamedEnum(uint8(*msg.ReleaseAssistanceIndication), msg.ReleaseAssistanceIndication.Name())
		out.ReleaseAssistanceIndication = &ddx
	}

	return out
}
