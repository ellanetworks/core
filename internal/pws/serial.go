// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pws

const (
	geographicalScopePLMNWide uint16 = 0b01
	messageCodeMask           uint16 = 0x3ff
	etwsCounterMask           uint16 = 0xff
	etwsEmergencyUserAlertBit uint16 = 1 << 9
	etwsPopupBit              uint16 = 1 << 8
)

func MessageCode(serialNumber uint16) uint16 {
	return (serialNumber >> 4) & messageCodeMask
}

func NextSerialNumber(messageIdentifier uint16, previous *uint16, emergencyUserAlert, popup bool) uint16 {
	counterMask := messageCodeMask
	if IsETWS(messageIdentifier) {
		counterMask = etwsCounterMask
	}

	var counter uint16
	if previous != nil {
		counter = (MessageCode(*previous) + 1) & counterMask
	}

	code := counter

	if IsETWS(messageIdentifier) {
		if emergencyUserAlert {
			code |= etwsEmergencyUserAlertBit
		}

		if popup {
			code |= etwsPopupBit
		}
	}

	return geographicalScopePLMNWide<<14 | code<<4
}
