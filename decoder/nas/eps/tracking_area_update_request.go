// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	nasie "github.com/ellanetworks/core/decoder/nas"
	"github.com/ellanetworks/core/decoder/utils"
	"github.com/ellanetworks/core/nas/eps"
)

type TrackingAreaUpdateRequest struct {
	NASKeySetIdentifier     utils.KeySetIdentifier             `json:"nas_key_set_identifier"`
	OldGUTI                 *MobileIdentity                    `json:"old_guti,omitempty"`
	UENetworkCapability     *nasie.UENetworkCapability         `json:"ue_network_capability,omitempty"`
	MSNetworkCapability     *MSNetworkCapability               `json:"ms_network_capability,omitempty"`
	AdditionalGUTI          *MobileIdentity                    `json:"additional_guti,omitempty"`
	OldGUTIType             *utils.EnumField                   `json:"old_guti_type,omitempty"`
	UEStatus                *UEStatus                          `json:"ue_status,omitempty"`
	AdditionalUpdateType    *AdditionalUpdateType              `json:"additional_update_type,omitempty"`
	EPSBearerContextStatus  []nasie.EPSBearerContextStatusItem `json:"eps_bearer_context_status,omitempty"`
	UpdateType              utils.EnumField                    `json:"update_type"`
	ActiveFlag              bool                               `json:"active_flag"`
	MSNetworkFeatureSupport *bool                              `json:"ms_network_feature_support,omitempty"`
	VoiceDomainPreference   *VoiceDomainPreference             `json:"voice_domain_preference,omitempty"`
	T3324Value              *nasie.GPRSTimer2Value             `json:"t3324_value,omitempty"`
	T3412ExtendedValue      *nasie.GPRSTimer3Value             `json:"t3412_extended_value,omitempty"`
	ExtendedDRX             *nasie.ExtendedDRXValue            `json:"extended_drx_parameters,omitempty"`
	NBS1DRX                 *utils.EnumField                   `json:"drx_parameter_in_nb_s1_mode,omitempty"`

	UnrecognizedIEs []utils.RawIE `json:"unrecognized_ies,omitempty"`
}

func buildTrackingAreaUpdateRequest(msg *eps.TrackingAreaUpdateRequest) *TrackingAreaUpdateRequest {
	out := &TrackingAreaUpdateRequest{
		UpdateType: updateTypeToEnum(msg.EPSUpdateType),
		ActiveFlag: msg.ActiveFlag,
	}

	out.NASKeySetIdentifier = utils.NewKeySetIdentifier(msg.NASKeySetIdentifier)

	oldGUTI := mobileIdentity(msg.OldGUTI)
	out.OldGUTI = &oldGUTI
	out.UENetworkCapability = nil

	if msg.UENetworkCapability != nil {
		out.UENetworkCapability = nasie.UENetworkCapabilityFrom(*msg.UENetworkCapability)
	}

	out.MSNetworkCapability = msNetworkCapability(msg.MSNetworkCapability)
	out.UEStatus = ueStatus(msg.UEStatus)
	out.AdditionalUpdateType = additionalUpdateType(msg.AdditionalUpdateType)
	out.EPSBearerContextStatus = nasie.EPSBearerContextStatus(msg.EPSBearerContextStatus)
	out.MSNetworkFeatureSupport = msg.MSNetworkFeatureSupport
	out.VoiceDomainPreference = voiceDomainPreference(msg.VoiceDomainPreference)
	out.T3324Value = nasie.GPRSTimer2(msg.T3324)
	out.T3412ExtendedValue = nasie.GPRSTimer3(msg.T3412Extended)
	out.ExtendedDRX = nasie.ExtendedDRX(msg.ExtendedDRX)
	out.NBS1DRX = nasie.NBDRX(msg.NBS1DRX, "cell specific")

	if msg.AdditionalGUTI != nil {
		id := mobileIdentity(*msg.AdditionalGUTI)
		out.AdditionalGUTI = &id
	}

	if msg.OldGUTIType != nil {
		gt := utils.NamedEnum(uint8(*msg.OldGUTIType), msg.OldGUTIType.String())
		out.OldGUTIType = &gt
	}

	out.UnrecognizedIEs = utils.RawIEs(msg.Unrecognized)

	return out
}
