// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"reflect"

	"github.com/ellanetworks/core/internal/db"
)

type imsServiceSelection struct {
	mcptt     string
	smsOverIP string
}

func imsThirdPartyRegistration(applicationServerID string) db.IMSInitialFilterCriterion {
	return db.IMSInitialFilterCriterion{
		ApplicationServerID: applicationServerID,
		Trigger: &db.IMSTrigger{
			ConditionsMatch: db.IMSConditionsMatchAll,
			Groups:          []db.IMSConditionGroup{{Conditions: []db.IMSCondition{{Method: new("REGISTER")}}}},
		},
		DefaultHandling:         new(db.IMSDefaultHandlingSessionContinued),
		IncludeRegisterRequest:  true,
		IncludeRegisterResponse: true,
	}
}

func imsMCPTTCriteria(applicationServerID string) []db.IMSInitialFilterCriterion {
	return []db.IMSInitialFilterCriterion{
		imsThirdPartyRegistration(applicationServerID),
		{
			ApplicationServerID: applicationServerID,
			Trigger: &db.IMSTrigger{
				ConditionsMatch: db.IMSConditionsMatchAll,
				Groups: []db.IMSConditionGroup{{Conditions: []db.IMSCondition{
					{SessionCase: new(db.IMSSessionCaseOriginatingRegistered)},
					{SIPHeader: &db.IMSHeaderMatch{Header: "^P-Asserted-Service$", Content: new(`^urn:urn-7:3gpp-service\.ims\.icsi\.mcptt$`)}},
				}}},
			},
			DefaultHandling: new(db.IMSDefaultHandlingSessionTerminated),
		},
	}
}

func imsSMSOverIPCriteria(applicationServerID string) []db.IMSInitialFilterCriterion {
	return []db.IMSInitialFilterCriterion{
		imsThirdPartyRegistration(applicationServerID),
		{
			ApplicationServerID: applicationServerID,
			Trigger: &db.IMSTrigger{
				ConditionsMatch: db.IMSConditionsMatchAll,
				Groups: []db.IMSConditionGroup{{Conditions: []db.IMSCondition{
					{Method: new("MESSAGE")},
					{SessionCase: new(db.IMSSessionCaseOriginatingRegistered)},
					{SIPHeader: &db.IMSHeaderMatch{Header: "^Content-Type$", Content: new(`^application/vnd\.3gpp\.sms$`)}},
				}}},
			},
			DefaultHandling: new(db.IMSDefaultHandlingSessionContinued),
		},
	}
}

func imsServicesOf(criteria []db.IMSInitialFilterCriterion) (imsServiceSelection, bool) {
	var selection imsServiceSelection

	rest := criteria

	if len(rest) >= 2 && reflect.DeepEqual(rest[:2], imsMCPTTCriteria(rest[0].ApplicationServerID)) {
		selection.mcptt = rest[0].ApplicationServerID
		rest = rest[2:]
	}

	if len(rest) >= 2 && reflect.DeepEqual(rest[:2], imsSMSOverIPCriteria(rest[0].ApplicationServerID)) {
		selection.smsOverIP = rest[0].ApplicationServerID
		rest = rest[2:]
	}

	return selection, len(rest) == 0
}
