// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"

	"github.com/ellanetworks/core/diameter/cx"
)

const IMSInitialFilterCriteriaTableName = "ims_initial_filter_criteria"

const (
	listServiceProfileIMSIFCsSQL   = "SELECT serviceProfileID, position, applicationServerID, triggerPoint, profilePart, defaultHandling, serviceInfo, includeRegisterRequest, includeRegisterResponse FROM " + IMSInitialFilterCriteriaTableName + " WHERE serviceProfileID==? ORDER BY position"
	listAllIMSIFCsSQL              = "SELECT serviceProfileID, position, applicationServerID, triggerPoint, profilePart, defaultHandling, serviceInfo, includeRegisterRequest, includeRegisterResponse FROM " + IMSInitialFilterCriteriaTableName + " ORDER BY serviceProfileID, position"
	insertIMSIFCSQL                = "INSERT INTO " + IMSInitialFilterCriteriaTableName + " (serviceProfileID, position, applicationServerID, triggerPoint, profilePart, defaultHandling, serviceInfo, includeRegisterRequest, includeRegisterResponse) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)"
	deleteServiceProfileIMSIFCsSQL = "DELETE FROM " + IMSInitialFilterCriteriaTableName + " WHERE serviceProfileID==?"
	listProfilesOfIMSASSQL         = "SELECT DISTINCT x.profileID FROM " + IMSServiceProfileAssignmentsTableName + " AS x JOIN " + IMSInitialFilterCriteriaTableName + " AS f ON f.serviceProfileID = x.serviceProfileID WHERE f.applicationServerID==?"
	listIMSRegisteredOfProfilesSQL = "SELECT DISTINCT s.imsi FROM " + SubscribersTableName + " AS s JOIN " + IMSRegistrationSetsTableName + " AS r ON r.imsi = s.imsi WHERE r.state != ? AND s.profileID IN (SELECT value FROM json_each(?)) ORDER BY s.imsi"
	listSubscriberIMSIFCsSQL       = "SELECT f.serviceProfileID, f.position, f.applicationServerID, f.triggerPoint, f.profilePart, f.defaultHandling, f.serviceInfo, f.includeRegisterRequest, f.includeRegisterResponse, a.serverName FROM " + IMSInitialFilterCriteriaTableName + " AS f JOIN " + IMSServiceProfileAssignmentsTableName + " AS x ON x.serviceProfileID = f.serviceProfileID JOIN " + SubscribersTableName + " AS s ON s.profileID = x.profileID JOIN " + IMSApplicationServersTableName + " AS a ON a.id = f.applicationServerID WHERE s.imsi = ? AND x.registrationSet = ? ORDER BY f.position"
)

type IMSProfilePart string

const (
	IMSProfilePartRegistered   IMSProfilePart = "REGISTERED"
	IMSProfilePartUnregistered IMSProfilePart = "UNREGISTERED"
)

type IMSDefaultHandling string

const (
	IMSDefaultHandlingSessionContinued  IMSDefaultHandling = "SESSION_CONTINUED"
	IMSDefaultHandlingSessionTerminated IMSDefaultHandling = "SESSION_TERMINATED"
)

type IMSSessionCase string

const (
	IMSSessionCaseOriginatingRegistered   IMSSessionCase = "ORIGINATING_REGISTERED"
	IMSSessionCaseTerminatingRegistered   IMSSessionCase = "TERMINATING_REGISTERED"
	IMSSessionCaseTerminatingUnregistered IMSSessionCase = "TERMINATING_UNREGISTERED"
	IMSSessionCaseOriginatingUnregistered IMSSessionCase = "ORIGINATING_UNREGISTERED"
	IMSSessionCaseOriginatingCDIV         IMSSessionCase = "ORIGINATING_CDIV"
)

type IMSRegistrationType string

const (
	IMSRegistrationTypeInitial        IMSRegistrationType = "INITIAL_REGISTRATION"
	IMSRegistrationTypeReRegistration IMSRegistrationType = "RE-REGISTRATION"
	IMSRegistrationTypeDeregistration IMSRegistrationType = "DE-REGISTRATION"
)

type IMSConditionsMatch string

const (
	IMSConditionsMatchAll IMSConditionsMatch = "all"
	IMSConditionsMatchAny IMSConditionsMatch = "any"
)

type IMSInitialFilterCriterion struct {
	ApplicationServerID     string              `json:"application_server_id"`
	Trigger                 *IMSTrigger         `json:"trigger,omitempty"`
	ProfilePart             *IMSProfilePart     `json:"profile_part,omitempty"`
	DefaultHandling         *IMSDefaultHandling `json:"default_handling,omitempty"`
	ServiceInfo             *string             `json:"service_info,omitempty"`
	IncludeRegisterRequest  bool                `json:"include_register_request,omitempty"`
	IncludeRegisterResponse bool                `json:"include_register_response,omitempty"`
}

type IMSTrigger struct {
	ConditionsMatch IMSConditionsMatch  `json:"conditions_match"`
	Groups          []IMSConditionGroup `json:"groups"`
}

type IMSConditionGroup struct {
	Conditions []IMSCondition `json:"conditions"`
}

type IMSCondition struct {
	Negated            bool                   `json:"negated,omitempty"`
	RequestURI         *string                `json:"request_uri,omitempty"`
	Method             *string                `json:"method,omitempty"`
	RegistrationTypes  []IMSRegistrationType  `json:"registration_types,omitempty"`
	SIPHeader          *IMSHeaderMatch        `json:"sip_header,omitempty"`
	SessionCase        *IMSSessionCase        `json:"session_case,omitempty"`
	SessionDescription *IMSSessionDescription `json:"session_description,omitempty"`
}

type IMSHeaderMatch struct {
	Header  string  `json:"header"`
	Content *string `json:"content,omitempty"`
}

type IMSSessionDescription struct {
	Line    string  `json:"line"`
	Content *string `json:"content,omitempty"`
}

type imsIFCRow struct {
	ServiceProfileID        string
	Position                int
	ApplicationServerID     string
	TriggerPoint            *string
	ProfilePart             *string
	DefaultHandling         *string
	ServiceInfo             *string
	IncludeRegisterRequest  bool
	IncludeRegisterResponse bool
}

func (c IMSInitialFilterCriterion) Validate() error {
	if c.ApplicationServerID == "" {
		return errors.New("application server is required")
	}

	if c.DefaultHandling != nil && *c.DefaultHandling != IMSDefaultHandlingSessionContinued && *c.DefaultHandling != IMSDefaultHandlingSessionTerminated {
		return fmt.Errorf("unknown default handling %q", *c.DefaultHandling)
	}

	if c.ProfilePart != nil && *c.ProfilePart != IMSProfilePartRegistered && *c.ProfilePart != IMSProfilePartUnregistered {
		return fmt.Errorf("unknown profile part %q", *c.ProfilePart)
	}

	if c.Trigger != nil {
		if err := c.Trigger.Validate(); err != nil {
			return err
		}
	}

	return c.CX(0, "sip:validation.invalid").Validate()
}

func (t IMSTrigger) Validate() error {
	if t.ConditionsMatch != IMSConditionsMatchAll && t.ConditionsMatch != IMSConditionsMatchAny {
		return fmt.Errorf("conditions match must be %q or %q, got %q", IMSConditionsMatchAll, IMSConditionsMatchAny, t.ConditionsMatch)
	}

	if len(t.Groups) == 0 {
		return errors.New("trigger needs at least one group")
	}

	for i, g := range t.Groups {
		if len(g.Conditions) == 0 {
			return fmt.Errorf("group %d needs at least one condition", i+1)
		}

		for j, c := range g.Conditions {
			if err := c.Validate(); err != nil {
				return fmt.Errorf("group %d condition %d: %w", i+1, j+1, err)
			}
		}
	}

	return nil
}

func (spt IMSCondition) Validate() error {
	conditions := 0

	for _, set := range []bool{spt.RequestURI != nil, spt.Method != nil, spt.SIPHeader != nil, spt.SessionCase != nil, spt.SessionDescription != nil} {
		if set {
			conditions++
		}
	}

	if conditions != 1 {
		return fmt.Errorf("exactly one of request URI, method, SIP header, session case and session description is required, got %d", conditions)
	}

	switch {
	case spt.Method != nil && *spt.Method == "":
		return errors.New("method must not be empty")
	case spt.SessionCase != nil && !slices.Contains(imsSessionCases, *spt.SessionCase):
		return fmt.Errorf("unknown session case %q", *spt.SessionCase)
	case len(spt.RegistrationTypes) > 0 && (spt.Method == nil || *spt.Method != "REGISTER"):
		return errors.New("registration types only apply to the REGISTER method")
	}

	for i, rt := range spt.RegistrationTypes {
		if !slices.Contains(imsRegistrationTypes, rt) {
			return fmt.Errorf("unknown registration type %q", rt)
		}

		if slices.Contains(spt.RegistrationTypes[:i], rt) {
			return fmt.Errorf("registration type %s is listed twice", rt)
		}
	}

	if err := spt.validateExpressions(); err != nil {
		return err
	}

	return spt.CX(0).Validate()
}

func (spt IMSCondition) validateExpressions() error {
	type expression struct {
		name     string
		value    *string
		required bool
	}

	expressions := []expression{{name: "request URI", value: spt.RequestURI, required: true}}

	if h := spt.SIPHeader; h != nil {
		expressions = append(expressions, expression{name: "SIP header name", value: &h.Header, required: true}, expression{name: "SIP header content", value: h.Content})
	}

	if d := spt.SessionDescription; d != nil {
		expressions = append(expressions, expression{name: "session description line", value: &d.Line, required: true}, expression{name: "session description content", value: d.Content})
	}

	for _, e := range expressions {
		if e.value == nil {
			continue
		}

		if e.required && *e.value == "" {
			return fmt.Errorf("%s must not be empty", e.name)
		}

		if _, err := regexp.CompilePOSIX(*e.value); err != nil {
			return fmt.Errorf("%s %q is not an extended regular expression: %w", e.name, *e.value, err)
		}
	}

	return nil
}

var imsSessionCases = []IMSSessionCase{
	IMSSessionCaseOriginatingRegistered,
	IMSSessionCaseTerminatingRegistered,
	IMSSessionCaseTerminatingUnregistered,
	IMSSessionCaseOriginatingUnregistered,
	IMSSessionCaseOriginatingCDIV,
}

var imsRegistrationTypes = []IMSRegistrationType{
	IMSRegistrationTypeInitial,
	IMSRegistrationTypeReRegistration,
	IMSRegistrationTypeDeregistration,
}

func (t IMSTrigger) CX() *cx.TriggerPoint {
	trigger := &cx.TriggerPoint{ConjunctiveNormalForm: t.ConditionsMatch == IMSConditionsMatchAny}

	for i, g := range t.Groups {
		for _, c := range g.Conditions {
			trigger.ServicePointTriggers = append(trigger.ServicePointTriggers, c.CX(int32(i)))
		}
	}

	return trigger
}

func (spt IMSCondition) CX(group int32) cx.ServicePointTrigger {
	out := cx.ServicePointTrigger{
		Negated:    spt.Negated,
		Groups:     []int32{group},
		RequestURI: spt.RequestURI,
		Method:     spt.Method,
	}

	if h := spt.SIPHeader; h != nil {
		out.SIPHeader = &cx.HeaderMatch{Header: h.Header, Content: h.Content}
	}

	if d := spt.SessionDescription; d != nil {
		out.SessionDescription = &cx.SessionDescriptionMatch{Line: d.Line, Content: d.Content}
	}

	if spt.SessionCase != nil {
		c := cx.SessionCase(slices.Index(imsSessionCases, *spt.SessionCase))
		out.SessionCase = &c
	}

	for _, rt := range spt.RegistrationTypes {
		out.RegistrationTypes = append(out.RegistrationTypes, cx.RegistrationType(slices.Index(imsRegistrationTypes, rt)))
	}

	return out
}

func (c IMSInitialFilterCriterion) CX(priority int32, serverName string) cx.InitialFilterCriteria {
	out := cx.InitialFilterCriteria{
		Priority: priority,
		ApplicationServer: cx.ApplicationServer{
			ServerName:              serverName,
			ServiceInfo:             c.ServiceInfo,
			IncludeRegisterRequest:  c.IncludeRegisterRequest,
			IncludeRegisterResponse: c.IncludeRegisterResponse,
		},
	}

	if c.Trigger != nil {
		out.Trigger = c.Trigger.CX()
	}

	if c.DefaultHandling != nil {
		handling := cx.DefaultHandlingSessionContinued
		if *c.DefaultHandling == IMSDefaultHandlingSessionTerminated {
			handling = cx.DefaultHandlingSessionTerminated
		}

		out.ApplicationServer.DefaultHandling = &handling
	}

	if c.ProfilePart != nil {
		part := cx.ProfilePartRegistered
		if *c.ProfilePart == IMSProfilePartUnregistered {
			part = cx.ProfilePartUnregistered
		}

		out.ProfilePart = &part
	}

	return out
}

func IMSInitialFilterCriterionOfCX(c cx.InitialFilterCriteria, applicationServerID string) (IMSInitialFilterCriterion, error) {
	out := IMSInitialFilterCriterion{
		ApplicationServerID:     applicationServerID,
		ServiceInfo:             c.ApplicationServer.ServiceInfo,
		IncludeRegisterRequest:  c.ApplicationServer.IncludeRegisterRequest,
		IncludeRegisterResponse: c.ApplicationServer.IncludeRegisterResponse,
	}

	if h := c.ApplicationServer.DefaultHandling; h != nil {
		handling := IMSDefaultHandlingSessionContinued
		if *h == cx.DefaultHandlingSessionTerminated {
			handling = IMSDefaultHandlingSessionTerminated
		}

		out.DefaultHandling = &handling
	}

	if p := c.ProfilePart; p != nil {
		part := IMSProfilePartRegistered
		if *p == cx.ProfilePartUnregistered {
			part = IMSProfilePartUnregistered
		}

		out.ProfilePart = &part
	}

	if c.Trigger == nil {
		return out, nil
	}

	trigger := &IMSTrigger{ConditionsMatch: IMSConditionsMatchAll}
	if c.Trigger.ConjunctiveNormalForm {
		trigger.ConditionsMatch = IMSConditionsMatchAny
	}

	var groups []int32

	for _, spt := range c.Trigger.ServicePointTriggers {
		for _, g := range spt.Groups {
			if !slices.Contains(groups, g) {
				groups = append(groups, g)
			}
		}
	}

	slices.Sort(groups)

	for _, g := range groups {
		var group IMSConditionGroup

		for _, spt := range c.Trigger.ServicePointTriggers {
			if !slices.Contains(spt.Groups, g) {
				continue
			}

			condition, err := imsConditionOfCX(spt)
			if err != nil {
				return IMSInitialFilterCriterion{}, err
			}

			group.Conditions = append(group.Conditions, condition)
		}

		trigger.Groups = append(trigger.Groups, group)
	}

	out.Trigger = trigger

	return out, nil
}

func imsConditionOfCX(spt cx.ServicePointTrigger) (IMSCondition, error) {
	out := IMSCondition{Negated: spt.Negated, RequestURI: spt.RequestURI, Method: spt.Method}

	if h := spt.SIPHeader; h != nil {
		out.SIPHeader = &IMSHeaderMatch{Header: h.Header, Content: h.Content}
	}

	if d := spt.SessionDescription; d != nil {
		out.SessionDescription = &IMSSessionDescription{Line: d.Line, Content: d.Content}
	}

	if sc := spt.SessionCase; sc != nil {
		if int(*sc) >= len(imsSessionCases) {
			return IMSCondition{}, fmt.Errorf("unknown session case %d", *sc)
		}

		out.SessionCase = &imsSessionCases[*sc]
	}

	for _, rt := range spt.RegistrationTypes {
		if int(rt) >= len(imsRegistrationTypes) {
			return IMSCondition{}, fmt.Errorf("unknown registration type %d", rt)
		}

		out.RegistrationTypes = append(out.RegistrationTypes, imsRegistrationTypes[rt])
	}

	return out, nil
}

func ValidateIMSFilterCriteria(ifcs []IMSInitialFilterCriterion) error {
	if len(ifcs) > math.MaxInt32 {
		return fmt.Errorf("at most %d initial filter criteria", math.MaxInt32)
	}

	criteria := make([]cx.InitialFilterCriteria, 0, len(ifcs))

	for i, ifc := range ifcs {
		if err := ifc.Validate(); err != nil {
			return fmt.Errorf("criterion %d: %w", i+1, err)
		}

		criteria = append(criteria, ifc.CX(int32(i), "sip:validation.invalid"))
	}

	userData, err := cx.MarshalUserData(cx.IMSSubscription{
		PrivateIdentity: "validation@validation.invalid",
		ServiceProfiles: []cx.ServiceProfile{{
			PublicIdentities:      []cx.ProfileIdentity{{Identity: "sip:validation@validation.invalid"}},
			InitialFilterCriteria: criteria,
		}},
	})
	if err != nil {
		return err
	}

	if _, err := cx.ParseUserData(userData); err != nil {
		return err
	}

	return nil
}

func (db *Database) ListSubscriberIMSFilterCriteria(ctx context.Context, imsi string, set IMSRegistrationSet) (_ []cx.InitialFilterCriteria, err error) {
	ctx, finish := startDBQuery(ctx, IMSInitialFilterCriteriaTableName, "SELECT")
	defer func() { finish(err) }()

	rows, err := queryAll(ctx, db.reader(), listSubscriberIMSIFCsSQL, scanSubscriberIMSIFC, imsi, string(set))
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	if len(rows) > math.MaxInt32 {
		return nil, fmt.Errorf("subscriber %s has too many initial filter criteria in registration set %s", imsi, set)
	}

	ifcs := make([]cx.InitialFilterCriteria, 0, len(rows))

	for i, r := range rows {
		ifc, err := imsIFCOf(r.imsIFCRow)
		if err != nil {
			return nil, err
		}

		ifcs = append(ifcs, ifc.CX(int32(i), r.serverName))
	}

	return ifcs, nil
}

func imsIFCOf(r imsIFCRow) (IMSInitialFilterCriterion, error) {
	ifc := IMSInitialFilterCriterion{
		ApplicationServerID:     r.ApplicationServerID,
		ServiceInfo:             r.ServiceInfo,
		IncludeRegisterRequest:  r.IncludeRegisterRequest,
		IncludeRegisterResponse: r.IncludeRegisterResponse,
	}

	if r.DefaultHandling != nil {
		ifc.DefaultHandling = new(IMSDefaultHandling(*r.DefaultHandling))
	}

	if r.ProfilePart != nil {
		ifc.ProfilePart = new(IMSProfilePart(*r.ProfilePart))
	}

	if r.TriggerPoint != nil {
		ifc.Trigger = new(IMSTrigger)

		if err := json.Unmarshal([]byte(*r.TriggerPoint), ifc.Trigger); err != nil {
			return IMSInitialFilterCriterion{}, fmt.Errorf("decode the trigger point of initial filter criterion %d of service profile %s: %w", r.Position, r.ServiceProfileID, err)
		}
	}

	return ifc, nil
}

func imsIFCRowOf(serviceProfileID string, position int, ifc IMSInitialFilterCriterion) (imsIFCRow, error) {
	row := imsIFCRow{
		ServiceProfileID:        serviceProfileID,
		Position:                position,
		ApplicationServerID:     ifc.ApplicationServerID,
		ServiceInfo:             ifc.ServiceInfo,
		IncludeRegisterRequest:  ifc.IncludeRegisterRequest,
		IncludeRegisterResponse: ifc.IncludeRegisterResponse,
	}

	if ifc.Trigger != nil {
		trigger, err := json.Marshal(ifc.Trigger)
		if err != nil {
			return imsIFCRow{}, fmt.Errorf("encode trigger point: %w", err)
		}

		row.TriggerPoint = new(string(trigger))
	}

	if ifc.DefaultHandling != nil {
		row.DefaultHandling = new(string(*ifc.DefaultHandling))
	}

	if ifc.ProfilePart != nil {
		row.ProfilePart = new(string(*ifc.ProfilePart))
	}

	return row, nil
}

func (db *Database) ProfilesUsingIMSApplicationServer(ctx context.Context, applicationServerID string) (_ []string, err error) {
	ctx, finish := startDBQuery(ctx, IMSInitialFilterCriteriaTableName, "SELECT")
	defer func() { finish(err) }()

	profileIDs, err := queryAll(ctx, db.reader(), listProfilesOfIMSASSQL, scanValue[string], applicationServerID)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	if profileIDs == nil {
		return []string{}, nil
	}

	return profileIDs, nil
}

func (db *Database) IMSRegisteredSubscribersOfProfiles(ctx context.Context, profileIDs []string) (_ []string, err error) {
	ctx, finish := startDBQuery(ctx, IMSRegistrationSetsTableName, "SELECT")
	defer func() { finish(err) }()

	if len(profileIDs) == 0 {
		return nil, nil
	}

	imsis, err := queryAll(ctx, db.reader(), listIMSRegisteredOfProfilesSQL, scanValue[string], int(IMSNotRegistered), jsonArray(profileIDs))
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	if imsis == nil {
		return []string{}, nil
	}

	return imsis, nil
}

func scanIMSIFCRow(row scanner) (imsIFCRow, error) {
	var v imsIFCRow

	if err := row.Scan(&v.ServiceProfileID, &v.Position, &v.ApplicationServerID, &v.TriggerPoint, &v.ProfilePart, &v.DefaultHandling, &v.ServiceInfo, &v.IncludeRegisterRequest, &v.IncludeRegisterResponse); err != nil {
		return imsIFCRow{}, err
	}

	return v, nil
}

type subscriberIMSIFCRow struct {
	imsIFCRow
	serverName string
}

func scanSubscriberIMSIFC(row scanner) (subscriberIMSIFCRow, error) {
	var r subscriberIMSIFCRow

	if err := row.Scan(&r.ServiceProfileID, &r.Position, &r.ApplicationServerID, &r.TriggerPoint, &r.ProfilePart, &r.DefaultHandling, &r.ServiceInfo, &r.IncludeRegisterRequest, &r.IncludeRegisterResponse, &r.serverName); err != nil {
		return subscriberIMSIFCRow{}, err
	}

	return r, nil
}
