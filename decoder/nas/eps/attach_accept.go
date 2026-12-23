// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	nasie "github.com/ellanetworks/core/decoder/nas"
	"github.com/ellanetworks/core/decoder/utils"
	"github.com/ellanetworks/core/nas/eps"
)

type AttachAccept struct {
	TAIList                []TAI                       `json:"tai_list,omitempty"`
	NetworkFeatureSupport  *NetworkFeatureSupport      `json:"network_feature_support,omitempty"`
	AttachResult           utils.EnumField             `json:"attach_result"`
	T3412                  uint8                       `json:"t3412"`
	GUTI                   *MobileIdentity             `json:"guti,omitempty"`
	LAI                    *LocationAreaIdentification `json:"location_area_identification,omitempty"`
	MSIdentity             *string                     `json:"ms_identity,omitempty"`
	EMMCause               *uint8                      `json:"emm_cause,omitempty"`
	ESMContainer           *ESMMessage                 `json:"esm_container,omitempty"`
	AdditionalUpdateResult *utils.EnumField            `json:"additional_update_result,omitempty"`
	SMSServicesStatus      *utils.EnumField            `json:"sms_services_status,omitempty"`
	T3324Value             *nasie.GPRSTimer2Value      `json:"t3324_value,omitempty"`
	T3412ExtendedValue     *nasie.GPRSTimer3Value      `json:"t3412_extended_value,omitempty"`
	ExtendedDRX            *nasie.ExtendedDRXValue     `json:"extended_drx_parameters,omitempty"`
	NBS1DRX                *utils.EnumField            `json:"negotiated_drx_parameter_in_nb_s1_mode,omitempty"`

	UnrecognizedIEs []utils.RawIE `json:"unrecognized_ies,omitempty"`
}

func buildAttachAccept(msg *eps.AttachAccept) *AttachAccept {
	out := &AttachAccept{
		AttachResult: attachResultToEnum(msg.EPSAttachResult),
		T3412:        timerOctet(msg.T3412),
		EMMCause:     emmCauseValue(msg.Cause),
		ESMContainer: decodeESMContainer(msg.ESMMessageContainer),
	}
	if msg.GUTI != nil {
		id := mobileIdentity(*msg.GUTI)
		out.GUTI = &id
	}

	out.TAIList = taiList(msg.TAIList)
	out.NetworkFeatureSupport = networkFeatureSupport(msg.NetworkFeatureSupport)
	out.LAI = locationAreaIdentification(msg.LAI)
	out.MSIdentity = msIdentity(msg.MSIdentity)
	out.AdditionalUpdateResult = additionalUpdateResult(msg.AdditionalUpdateResult)
	out.SMSServicesStatus = smsServicesStatus(msg.SMSServicesStatus)
	out.T3324Value = nasie.GPRSTimer2(msg.T3324)
	out.T3412ExtendedValue = nasie.GPRSTimer3(msg.T3412Extended)
	out.ExtendedDRX = nasie.ExtendedDRX(msg.ExtendedDRX)
	out.NBS1DRX = nasie.NBDRX(msg.NBS1DRX, "cell specific")
	out.UnrecognizedIEs = utils.RawIEs(msg.Unrecognized)

	return out
}
