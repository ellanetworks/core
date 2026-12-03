// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package models

const (
	EmergencyDefault5QI = 5
	EmergencyVoice5QI   = 1
	EmergencyVideo5QI   = 2
)

var (
	EmergencyARP = Arp{PriorityLevel: 1, PreemptCap: PreemptionCapabilityMayPreempt, PreemptVuln: PreemptionVulnerabilityNotPreemptable}

	EmergencySessionAMBR = BitRateFromBps(1_000_000)
)

type EmergencyConfig struct {
	DataNetwork string
	Snssai      Snssai
	SIMRequired bool
}

const EmergencyPolicyID = "emergency"
