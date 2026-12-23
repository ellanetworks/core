// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package cx

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const registerIFC = `<InitialFilterCriteria>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <Method>REGISTER</Method>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:as.example.org</ServerName>
    <DefaultHandling>0</DefaultHandling>
    <Extension>
      <IncludeRegisterRequest></IncludeRegisterRequest>
      <IncludeRegisterResponse></IncludeRegisterResponse>
    </Extension>
  </ApplicationServer>
</InitialFilterCriteria>
`

func TestInitialFilterCriteriaRoundTrip(t *testing.T) {
	criteria, err := ParseInitialFilterCriteria([]byte(registerIFC))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	continued := DefaultHandlingSessionContinued
	want := []InitialFilterCriteria{{
		Trigger: &TriggerPoint{ServicePointTriggers: []ServicePointTrigger{{Groups: []int32{0}, Method: new("REGISTER")}}},
		ApplicationServer: ApplicationServer{
			ServerName:              "sip:as.example.org",
			DefaultHandling:         &continued,
			IncludeRegisterRequest:  true,
			IncludeRegisterResponse: true,
		},
	}}

	if !reflect.DeepEqual(criteria, want) {
		t.Fatalf("parse = %+v, want %+v", criteria, want)
	}

	out, err := MarshalInitialFilterCriteria(criteria)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if string(out) != registerIFC {
		t.Fatalf("marshal =\n%s\nwant\n%s", out, registerIFC)
	}
}

func TestParseInitialFilterCriteriaAcceptsMinimalAndEmpty(t *testing.T) {
	for name, doc := range map[string]string{
		"empty":   "",
		"spaces":  " \n\t",
		"comment": "<!-- none -->",
	} {
		criteria, err := ParseInitialFilterCriteria([]byte(doc))
		if err != nil || len(criteria) != 0 {
			t.Errorf("%s: got %v, %v", name, criteria, err)
		}
	}

	minimal := `<InitialFilterCriteria><ApplicationServer><ServerName>sip:a.example.org</ServerName></ApplicationServer></InitialFilterCriteria>
<InitialFilterCriteria><TriggerPoint><ConditionTypeCNF>1</ConditionTypeCNF><SPT><Group>3</Group><Group>5</Group><Method>INVITE</Method></SPT></TriggerPoint><ApplicationServer><ServerName>sip:b.example.org</ServerName></ApplicationServer></InitialFilterCriteria>`

	criteria, err := ParseInitialFilterCriteria([]byte(minimal))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if len(criteria) != 2 || criteria[1].Priority != 1 || !criteria[1].Trigger.ConjunctiveNormalForm || !reflect.DeepEqual(criteria[1].Trigger.ServicePointTriggers[0].Groups, []int32{3, 5}) {
		t.Fatalf("parse = %+v", criteria)
	}
}

func TestParseInitialFilterCriteriaOrdersByPriority(t *testing.T) {
	doc := `<InitialFilterCriteria><Priority>20</Priority><ApplicationServer><ServerName>sip:b.example.org</ServerName></ApplicationServer></InitialFilterCriteria>
<InitialFilterCriteria><Priority>10</Priority><ApplicationServer><ServerName>sip:a.example.org</ServerName></ApplicationServer></InitialFilterCriteria>`

	criteria, err := ParseInitialFilterCriteria([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if criteria[0].ApplicationServer.ServerName != "sip:a.example.org" || criteria[0].Priority != 0 || criteria[1].Priority != 1 {
		t.Fatalf("parse = %+v", criteria)
	}
}

func TestParseInitialFilterCriteriaRejects(t *testing.T) {
	as := "<ApplicationServer><ServerName>sip:a.example.org</ServerName></ApplicationServer>"

	for name, tc := range map[string]struct {
		doc  string
		want string
	}{
		"misspelled":        {"<InitialFilterCriteria><ApplicationServer><ServerName>sip:a.example.org</ServerName><DefaultHandlng>1</DefaultHandlng></ApplicationServer></InitialFilterCriteria>", "ApplicationServer/DefaultHandlng"},
		"duplicate":         {"<InitialFilterCriteria><ApplicationServer><ServerName>sip:a.example.org</ServerName><DefaultHandling>0</DefaultHandling><DefaultHandling>1</DefaultHandling></ApplicationServer></InitialFilterCriteria>", "ApplicationServer/DefaultHandling"},
		"out of order":      {"<InitialFilterCriteria>" + as + "<TriggerPoint><ConditionTypeCNF>0</ConditionTypeCNF><SPT><Group>0</Group><Method>INVITE</Method></SPT></TriggerPoint></InitialFilterCriteria>", "TriggerPoint"},
		"no server name":    {"<InitialFilterCriteria><ApplicationServer></ApplicationServer></InitialFilterCriteria>", "ServerName"},
		"wrong root":        {"<IFC>" + as + "</IFC>", "<IFC>"},
		"text":              {"hello", "text outside"},
		"mixed priority":    {"<InitialFilterCriteria><Priority>1</Priority>" + as + "</InitialFilterCriteria><InitialFilterCriteria>" + as + "</InitialFilterCriteria>", "every criterion or on none"},
		"same priority":     {"<InitialFilterCriteria><Priority>1</Priority>" + as + "</InitialFilterCriteria><InitialFilterCriteria><Priority>1</Priority>" + as + "</InitialFilterCriteria>", "Priority 1"},
		"bad handling":      {"<InitialFilterCriteria><ApplicationServer><ServerName>sip:a.example.org</ServerName><DefaultHandling>7</DefaultHandling></ApplicationServer></InitialFilterCriteria>", "DefaultHandling"},
		"two conditions":    {"<InitialFilterCriteria><TriggerPoint><ConditionTypeCNF>0</ConditionTypeCNF><SPT><Group>0</Group><Method>INVITE</Method><SessionCase>0</SessionCase></SPT></TriggerPoint>" + as + "</InitialFilterCriteria>", "2 conditions"},
		"unclosed":          {"<InitialFilterCriteria>" + as, "XML syntax error"},
		"other namespace":   {"<InitialFilterCriteria>" + as + "<x:Extra xmlns:x=\"urn:x\"/></InitialFilterCriteria>", "Extra"},
		"empty extension":   {"<InitialFilterCriteria><ApplicationServer><ServerName>sip:a.example.org</ServerName><Extension></Extension></ApplicationServer></InitialFilterCriteria>", "ApplicationServer/Extension"},
		"negative priority": {"<InitialFilterCriteria><Priority>-1</Priority>" + as + "</InitialFilterCriteria>", "Priority"},
	} {
		_, err := ParseInitialFilterCriteria([]byte(tc.doc))
		if !errors.Is(err, ErrInvalidUserData) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tc.want)
		}
	}
}
