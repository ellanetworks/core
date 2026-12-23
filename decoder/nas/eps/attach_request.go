// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	nasie "github.com/ellanetworks/core/decoder/nas"
	"github.com/ellanetworks/core/decoder/utils"
	"github.com/ellanetworks/core/nas/eps"
)

type AttachRequest struct {
	NASKeySetIdentifier     utils.KeySetIdentifier     `json:"nas_key_set_identifier"`
	UENetworkCapability     *nasie.UENetworkCapability `json:"ue_network_capability,omitempty"`
	MSNetworkCapability     *MSNetworkCapability       `json:"ms_network_capability,omitempty"`
	AdditionalGUTI          *MobileIdentity            `json:"additional_guti,omitempty"`
	OldGUTIType             *utils.EnumField           `json:"old_guti_type,omitempty"`
	TMSIStatus              *bool                      `json:"tmsi_status,omitempty"`
	DeviceProperties        *bool                      `json:"device_properties,omitempty"`
	MSNetworkFeatureSupport *bool                      `json:"ms_network_feature_support,omitempty"`
	UEStatus                *UEStatus                  `json:"ue_status,omitempty"`
	AdditionalUpdateType    *AdditionalUpdateType      `json:"additional_update_type,omitempty"`
	AttachType              utils.EnumField            `json:"attach_type"`
	MobileIdentity          MobileIdentity             `json:"mobile_identity"`
	ESMContainer            *ESMMessage                `json:"esm_container,omitempty"`
	VoiceDomainPreference   *VoiceDomainPreference     `json:"voice_domain_preference,omitempty"`
	T3324Value              *nasie.GPRSTimer2Value     `json:"t3324_value,omitempty"`
	T3412ExtendedValue      *nasie.GPRSTimer3Value     `json:"t3412_extended_value,omitempty"`
	ExtendedDRX             *nasie.ExtendedDRXValue    `json:"extended_drx_parameters,omitempty"`
	NBS1DRX                 *utils.EnumField           `json:"drx_parameter_in_nb_s1_mode,omitempty"`

	UnrecognizedIEs []utils.RawIE `json:"unrecognized_ies,omitempty"`
}

func buildAttachRequest(msg *eps.AttachRequest) *AttachRequest {
	out := &AttachRequest{
		AttachType:     attachTypeToEnum(msg.EPSAttachType),
		MobileIdentity: mobileIdentity(msg.EPSMobileIdentity),
		ESMContainer:   decodeESMContainer(msg.ESMMessageContainer),
	}

	out.NASKeySetIdentifier = utils.NewKeySetIdentifier(msg.NASKeySetIdentifier)
	out.UENetworkCapability = nasie.UENetworkCapabilityFrom(msg.UENetworkCapability)
	out.MSNetworkCapability = msNetworkCapability(msg.MSNetworkCapability)
	out.TMSIStatus = msg.TMSIStatus
	out.DeviceProperties = msg.DeviceProperties
	out.MSNetworkFeatureSupport = msg.MSNetworkFeatureSupport
	out.UEStatus = ueStatus(msg.UEStatus)
	out.AdditionalUpdateType = additionalUpdateType(msg.AdditionalUpdateType)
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
