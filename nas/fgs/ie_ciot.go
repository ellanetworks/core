// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package fgs

import (
	"bytes"
	"fmt"
)

// DownlinkDataExpected is the DDX field of the Release assistance indication
// (TS 24.501 §9.11.3.46A, TS 24.301 §9.9.4.25) and of the CIoT small data
// container (TS 24.501 §9.11.3.18B).
type DownlinkDataExpected uint8

// Downlink data expected values (TS 24.301 table 9.9.4.25.1).
const (
	DDXNoInformation              DownlinkDataExpected = 0x00
	DDXNoFurtherData              DownlinkDataExpected = 0x01
	DDXSingleDownlinkTransmission DownlinkDataExpected = 0x02
	DDXReserved                   DownlinkDataExpected = 0x03
)

var downlinkDataExpectedNames = map[uint8]string{
	uint8(DDXNoInformation):              "No information regarding DDX is conveyed",
	uint8(DDXNoFurtherData):              "No further uplink and no further downlink data transmission subsequent to the uplink data transmission is expected",
	uint8(DDXSingleDownlinkTransmission): "Only a single downlink data transmission and no further uplink data transmission subsequent to the uplink data transmission is expected",
	uint8(DDXReserved):                   "Reserved",
}

// Name returns the value's spec description, or the empty string when the value
// is not one TS 24.301 assigns.
func (d DownlinkDataExpected) Name() string { return downlinkDataExpectedNames[uint8(d)] }

func (d DownlinkDataExpected) String() string {
	return enumString(uint8(d), downlinkDataExpectedNames)
}

// ControlPlaneServiceType is the control plane service type value of a CONTROL
// PLANE SERVICE REQUEST (TS 24.501 §9.11.3.18D).
type ControlPlaneServiceType uint8

// Control plane service type values (TS 24.501 table 9.11.3.18D.1).
const (
	ControlPlaneServiceTypeMobileOriginating         ControlPlaneServiceType = 0x00
	ControlPlaneServiceTypeMobileTerminating         ControlPlaneServiceType = 0x01
	ControlPlaneServiceTypeEmergencyServices         ControlPlaneServiceType = 0x02
	ControlPlaneServiceTypeEmergencyServicesFallback ControlPlaneServiceType = 0x03
)

var controlPlaneServiceTypeNames = map[uint8]string{
	uint8(ControlPlaneServiceTypeMobileOriginating):         "mobile originating request",
	uint8(ControlPlaneServiceTypeMobileTerminating):         "mobile terminating request",
	uint8(ControlPlaneServiceTypeEmergencyServices):         "emergency services",
	uint8(ControlPlaneServiceTypeEmergencyServicesFallback): "emergency services fallback",
}

// Name returns the value's spec description, or the empty string when the value
// is not one TS 24.501 assigns.
func (t ControlPlaneServiceType) Name() string { return controlPlaneServiceTypeNames[uint8(t)] }

func (t ControlPlaneServiceType) String() string {
	return enumString(uint8(t), controlPlaneServiceTypeNames)
}

// CIoTSmallDataType is the data type of a CIoT small data container
// (TS 24.501 §9.11.3.18B).
type CIoTSmallDataType uint8

// CIoT small data container data type values (TS 24.501 table 9.11.3.18B.1).
const (
	CIoTSmallDataTypeControlPlaneUserData CIoTSmallDataType = 0x00
	CIoTSmallDataTypeSMS                  CIoTSmallDataType = 0x01
	CIoTSmallDataTypeLocationServices     CIoTSmallDataType = 0x02
)

var ciotSmallDataTypeNames = map[uint8]string{
	uint8(CIoTSmallDataTypeControlPlaneUserData): "Control plane user data",
	uint8(CIoTSmallDataTypeSMS):                  "SMS",
	uint8(CIoTSmallDataTypeLocationServices):     "Location services message container",
}

// Name returns the value's spec description, or the empty string when the value
// is not one TS 24.501 assigns.
func (t CIoTSmallDataType) Name() string { return ciotSmallDataTypeNames[uint8(t)] }

func (t CIoTSmallDataType) String() string { return enumString(uint8(t), ciotSmallDataTypeNames) }

// CIoTSmallDataContainer is the CIoT small data container IE value
// (TS 24.501 §9.11.3.18B).
type CIoTSmallDataContainer struct {
	DataType              CIoTSmallDataType
	DDX                   DownlinkDataExpected
	PDUSessionID          PDUSessionID
	AdditionalInformation []byte
	Data                  []byte
}

const (
	minCIoTSmallDataContainerLen = 2
	maxCIoTSmallDataContainerLen = 255
)

// ParseCIoTSmallDataContainer decodes a CIoT small data container IE value.
func ParseCIoTSmallDataContainer(b []byte) (CIoTSmallDataContainer, error) {
	if len(b) < minCIoTSmallDataContainerLen || len(b) > maxCIoTSmallDataContainerLen {
		return CIoTSmallDataContainer{}, fmt.Errorf(
			"nas/fgs: CIoT small data container is %d octets, want %d to %d",
			len(b), minCIoTSmallDataContainerLen, maxCIoTSmallDataContainerLen)
	}

	out := CIoTSmallDataContainer{
		DataType:     CIoTSmallDataType(b[0] >> 5),
		DDX:          DownlinkDataExpected(b[0] >> 3 & 0x03),
		PDUSessionID: PDUSessionID(b[0] & 0x07),
	}

	rest := b[1:]

	if out.DataType == CIoTSmallDataTypeLocationServices {
		n := int(rest[0])
		if 1+n > len(rest) {
			return CIoTSmallDataContainer{}, fmt.Errorf(
				"nas/fgs: CIoT small data container additional information is %d octets, only %d remain", n, len(rest)-1)
		}

		out.AdditionalInformation = bytes.Clone(rest[1 : 1+n])
		rest = rest[1+n:]
	}

	out.Data = bytes.Clone(rest)

	return out, nil
}

// AppendBinary encodes the CIoT small data container IE value onto b.
func (c CIoTSmallDataContainer) AppendBinary(b []byte) ([]byte, error) {
	size := 1 + len(c.Data)

	if c.DataType == CIoTSmallDataTypeLocationServices {
		if len(c.AdditionalInformation) > 0xFF {
			return b, fmt.Errorf(
				"nas/fgs: CIoT small data container additional information is %d octets, want at most 255", len(c.AdditionalInformation))
		}

		size += 1 + len(c.AdditionalInformation)
	} else if len(c.AdditionalInformation) > 0 {
		return b, fmt.Errorf("nas/fgs: CIoT small data container: additional information requires the location services data type")
	}

	if size < minCIoTSmallDataContainerLen || size > maxCIoTSmallDataContainerLen {
		return b, fmt.Errorf(
			"nas/fgs: CIoT small data container is %d octets, want %d to %d",
			size, minCIoTSmallDataContainerLen, maxCIoTSmallDataContainerLen)
	}

	b = append(b, uint8(c.DataType)&0x07<<5|uint8(c.DDX)&0x03<<3|uint8(c.PDUSessionID)&0x07)

	if c.DataType == CIoTSmallDataTypeLocationServices {
		b = append(b, uint8(len(c.AdditionalInformation)))
		b = append(b, c.AdditionalInformation...)
	}

	return append(b, c.Data...), nil
}

// MarshalBinary encodes the CIoT small data container IE value.
func (c CIoTSmallDataContainer) MarshalBinary() ([]byte, error) { return c.AppendBinary(nil) }
