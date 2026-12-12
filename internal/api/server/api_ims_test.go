// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"context"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ellanetworks/core/internal/db"
)

type IMSApplicationServerItem struct {
	Name                    string   `json:"name"`
	ServerName              string   `json:"serverName"`
	PublicServiceIdentities []string `json:"publicServiceIdentities"`
}

type IMSApplicationServerResponse struct {
	Result IMSApplicationServerItem `json:"result"`
	Error  string                   `json:"error,omitempty"`
}

type ListIMSApplicationServersResponse struct {
	Result struct {
		Items []IMSApplicationServerItem `json:"items"`
	} `json:"result"`
	Error string `json:"error,omitempty"`
}

type IMSServicesBody struct {
	MCPTT     *string `json:"mcptt,omitempty"`
	SMSOverIP *string `json:"smsOverIP,omitempty"`
}

type IMSServiceProfileBody struct {
	Name                  string `json:"name,omitempty"`
	InitialFilterCriteria string `json:"initialFilterCriteria"`
}

type IMSServiceProfileItem struct {
	Name                  string           `json:"name"`
	InitialFilterCriteria string           `json:"initialFilterCriteria"`
	ApplicationServers    []string         `json:"applicationServers"`
	Services              *IMSServicesBody `json:"services"`
}

type IMSServiceProfileResponse struct {
	Result IMSServiceProfileItem `json:"result"`
	Error  string                `json:"error,omitempty"`
}

type ListIMSServiceProfilesResponse struct {
	Result struct {
		Items []IMSServiceProfileItem `json:"items"`
	} `json:"result"`
	Error string `json:"error,omitempty"`
}

type ProfileIMSServiceProfilesBody struct {
	MMTel *string `json:"mmtel"`
	MCPTT *string `json:"mcptt"`
}

type ProfileIMSServiceProfilesResponse struct {
	Result ProfileIMSServiceProfilesBody `json:"result"`
	Error  string                        `json:"error,omitempty"`
}

type IMSMessageResponse struct {
	Result struct {
		Message string `json:"message"`
	} `json:"result"`
	Error string `json:"error,omitempty"`
}

const (
	imsASPath = "/api/v1/integrations/ims/application-servers"
	imsSPPath = "/api/v1/integrations/ims/service-profiles"
)

type fakeIMSProfileNotifier struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeIMSProfileNotifier) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeIMSProfileNotifier) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	calls := f.calls
	f.calls = nil

	return calls
}

func (f *fakeIMSProfileNotifier) ApplicationServerChanged(_ context.Context, id string) {
	f.record("as:" + id)
}

func (f *fakeIMSProfileNotifier) ProfileChanged(_ context.Context, id string) {
	f.record("profile:" + id)
}

func (f *fakeIMSProfileNotifier) ServiceProfileChanged(_ context.Context, id string) {
	f.record("service-profile:" + id)
}

func (f *fakeIMSProfileNotifier) SubscriberChanged(_ context.Context, imsi string) {
	f.record("subscriber:" + imsi)
}

func (f *fakeIMSProfileNotifier) AllSubscribersChanged(_ context.Context) {
	f.record("all")
}

func newIMSServicesTestEnv(t *testing.T) (testEnv, *http.Client, string, *fakeIMSProfileNotifier) {
	t.Helper()

	testdb, err := db.NewDatabaseWithoutRaft(context.Background(), filepath.Join(t.TempDir(), "db.sqlite3"))
	if err != nil {
		t.Fatalf("couldn't create database: %s", err)
	}

	notifier := &fakeIMSProfileNotifier{}

	env, err := buildTestEnvWith(testdb, nil, notifier)
	if err != nil {
		t.Fatalf("couldn't create test server: %s", err)
	}

	t.Cleanup(env.Server.Close)

	client := newTestClient(env.Server)

	token, err := initializeAndRefresh(env.Server.URL, client)
	if err != nil {
		t.Fatalf("couldn't create first user and login: %s", err)
	}

	return env, client, token, notifier
}

func createIMSAS(url string, client *http.Client, token string, as IMSApplicationServerItem) (int, *IMSApplicationServerResponse, error) {
	return apiDo[IMSApplicationServerResponse](client, "POST", url+imsASPath, token, as)
}

func createIMSSP(url string, client *http.Client, token string, sp IMSServiceProfileBody) (int, *IMSServiceProfileResponse, error) {
	return apiDo[IMSServiceProfileResponse](client, "POST", url+imsSPPath, token, sp)
}

func mcpttFilterCriteria(serverName string) string {
	return `<InitialFilterCriteria>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <Method>REGISTER</Method>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>` + serverName + `</ServerName>
    <DefaultHandling>0</DefaultHandling>
    <Extension>
      <IncludeRegisterRequest></IncludeRegisterRequest>
      <IncludeRegisterResponse></IncludeRegisterResponse>
    </Extension>
  </ApplicationServer>
</InitialFilterCriteria>
<InitialFilterCriteria>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <SessionCase>0</SessionCase>
    </SPT>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <SIPHeader>
        <Header>^P-Asserted-Service$</Header>
        <Content>^urn:urn-7:3gpp-service\.ims\.icsi\.mcptt$</Content>
      </SIPHeader>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>` + serverName + `</ServerName>
    <DefaultHandling>1</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
`
}

func smsOverIPFilterCriteria(serverName string) string {
	return `<InitialFilterCriteria>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <Method>REGISTER</Method>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>` + serverName + `</ServerName>
    <DefaultHandling>0</DefaultHandling>
    <Extension>
      <IncludeRegisterRequest></IncludeRegisterRequest>
      <IncludeRegisterResponse></IncludeRegisterResponse>
    </Extension>
  </ApplicationServer>
</InitialFilterCriteria>
<InitialFilterCriteria>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <Method>MESSAGE</Method>
    </SPT>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <SessionCase>0</SessionCase>
    </SPT>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <SIPHeader>
        <Header>^Content-Type$</Header>
        <Content>^application/vnd\.3gpp\.sms$</Content>
      </SIPHeader>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>` + serverName + `</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
`
}

const conferenceFilterCriteria = `<InitialFilterCriteria>
  <TriggerPoint>
    <ConditionTypeCNF>1</ConditionTypeCNF>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <RequestURI>^sip:conference@.*$</RequestURI>
    </SPT>
    <SPT>
      <ConditionNegated>1</ConditionNegated>
      <Group>1</Group>
      <Method>INVITE</Method>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:conf.ims.example.org</ServerName>
    <DefaultHandling>1</DefaultHandling>
    <ServiceInfo>conference</ServiceInfo>
  </ApplicationServer>
  <ProfilePartIndicator>0</ProfilePartIndicator>
</InitialFilterCriteria>
`

func TestIMSApplicationServers(t *testing.T) {
	env, client, token, notifier := newIMSServicesTestEnv(t)
	url := env.Server.URL

	list := func(t *testing.T) []IMSApplicationServerItem {
		t.Helper()

		status, resp, err := apiDo[ListIMSApplicationServersResponse](client, "GET", url+imsASPath, token, nil)
		if err != nil || status != http.StatusOK {
			t.Fatalf("list: status %d, err %v", status, err)
		}

		return resp.Result.Items
	}

	if got := list(t); got == nil || len(got) != 0 {
		t.Fatalf("application servers = %+v, want an empty list", got)
	}

	status, resp, err := createIMSAS(url, client, token, IMSApplicationServerItem{Name: "mcptt", ServerName: "sip:mcptt.ims.example.org", PublicServiceIdentities: []string{"sip:!.*!@mcptt.ims.example.org"}})
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create mcptt: status %d, response %+v, err %v", status, resp, err)
	}

	if resp.Result.Name != "mcptt" || resp.Result.ServerName != "sip:mcptt.ims.example.org" || !slices.Equal(resp.Result.PublicServiceIdentities, []string{"sip:!.*!@mcptt.ims.example.org"}) {
		t.Fatalf("created = %+v", resp.Result)
	}

	status, resp, err = createIMSAS(url, client, token, IMSApplicationServerItem{Name: "conf", ServerName: "sip:conf.ims.example.org"})
	if err != nil || status != http.StatusCreated || resp.Result.PublicServiceIdentities == nil || len(resp.Result.PublicServiceIdentities) != 0 {
		t.Fatalf("create conf without PSIs: status %d, response %+v, err %v", status, resp, err)
	}

	if got := list(t); len(got) != 2 || got[0].Name != "conf" || got[1].Name != "mcptt" || got[0].PublicServiceIdentities == nil {
		t.Fatalf("application servers = %+v, want conf then mcptt", got)
	}

	status, resp, err = apiDo[IMSApplicationServerResponse](client, "GET", url+imsASPath+"/mcptt", token, nil)
	if err != nil || status != http.StatusOK || resp.Result.Name != "mcptt" {
		t.Fatalf("get mcptt: status %d, response %+v, err %v", status, resp, err)
	}

	status, resp, err = apiDo[IMSApplicationServerResponse](client, "GET", url+imsASPath+"/missing", token, nil)
	if err != nil || status != http.StatusNotFound || resp.Error != "Application server not found" {
		t.Fatalf("get missing: status %d, response %+v, err %v", status, resp, err)
	}

	for name, tc := range map[string]struct {
		as     IMSApplicationServerItem
		status int
		reason string
	}{
		"no name":         {IMSApplicationServerItem{ServerName: "sip:x.example.org"}, http.StatusBadRequest, "application server name is required"},
		"bad server name": {IMSApplicationServerItem{Name: "x", ServerName: "not a uri"}, http.StatusBadRequest, ""},
		"duplicate PSI":   {IMSApplicationServerItem{Name: "x", ServerName: "sip:x.example.org", PublicServiceIdentities: []string{"sip:a@example.org", "sip:a@example.org"}}, http.StatusBadRequest, ""},
		"existing name":   {IMSApplicationServerItem{Name: "conf", ServerName: "sip:conf2.ims.example.org"}, http.StatusConflict, "Application server already exists"},
		"PSI conflict":    {IMSApplicationServerItem{Name: "x", ServerName: "sip:x.example.org", PublicServiceIdentities: []string{"sip:!.*!@mcptt.ims.example.org"}}, http.StatusConflict, ""},
	} {
		status, resp, err := createIMSAS(url, client, token, tc.as)
		if err != nil || status != tc.status || resp.Error == "" || (tc.reason != "" && resp.Error != tc.reason) {
			t.Fatalf("%s: status %d, response %+v, err %v; want %d %q", name, status, resp, err, tc.status, tc.reason)
		}

		if name == "PSI conflict" && !strings.HasPrefix(resp.Error, "public service identity conflict: ") {
			t.Fatalf("PSI conflict reason = %q", resp.Error)
		}
	}

	update := UpdateIMSAS{ServerName: "sip:conf2.ims.example.org", PublicServiceIdentities: []string{"sip:conference@ims.example.org"}}

	upd, err := updateIMSAS(url, client, token, "conf", update)
	if err != nil || upd != http.StatusOK {
		t.Fatalf("update conf: status %d, err %v", upd, err)
	}

	conf, err := env.DB.GetIMSApplicationServer(context.Background(), "conf")
	if err != nil {
		t.Fatalf("get conf from db: %v", err)
	}

	if got := notifier.take(); !slices.Equal(got, []string{"as:" + conf.ID}) {
		t.Fatalf("notifications = %v, want the conf application server", got)
	}

	if conf.ServerName != "sip:conf2.ims.example.org" || !slices.Equal(conf.PublicServiceIdentities, []string{"sip:conference@ims.example.org"}) {
		t.Fatalf("conf = %+v", conf)
	}

	if status, err := updateIMSAS(url, client, token, "missing", update); err != nil || status != http.StatusNotFound {
		t.Fatalf("update missing: status %d, err %v", status, err)
	}

	if status, err := updateIMSAS(url, client, token, "conf", UpdateIMSAS{ServerName: "sip:conf2.ims.example.org", PublicServiceIdentities: []string{"sip:!.*!@mcptt.ims.example.org"}}); err != nil || status != http.StatusConflict {
		t.Fatalf("update with a PSI conflict: status %d, err %v", status, err)
	}

	if status, err := updateIMSAS(url, client, token, "conf", UpdateIMSAS{ServerName: "SIP:conf2.ims.example.org", PublicServiceIdentities: []string{"sip:conference@ims.example.org", "sip:conf-room@ims.example.org"}}); err != nil || status != http.StatusOK {
		t.Fatalf("update the PSIs only: status %d, err %v", status, err)
	}

	if got := notifier.take(); len(got) != 0 {
		t.Fatalf("failed updates and a PSI-only update notified %v", got)
	}

	if status, resp, err := createIMSSP(url, client, token, IMSServiceProfileBody{Name: "mcptt", InitialFilterCriteria: mcpttFilterCriteria("sip:mcptt.ims.example.org")}); err != nil || status != http.StatusCreated {
		t.Fatalf("create a service profile using mcptt: status %d, response %+v, err %v", status, resp, err)
	}

	status, del, err := apiDo[IMSMessageResponse](client, "DELETE", url+imsASPath+"/mcptt", token, nil)
	if err != nil || status != http.StatusConflict || del.Error != "Application server is used by a service profile" {
		t.Fatalf("delete an application server in use: status %d, response %+v, err %v", status, del, err)
	}

	status, del, err = apiDo[IMSMessageResponse](client, "DELETE", url+imsASPath+"/conf", token, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("delete conf: status %d, response %+v, err %v", status, del, err)
	}

	status, del, err = apiDo[IMSMessageResponse](client, "DELETE", url+imsASPath+"/conf", token, nil)
	if err != nil || status != http.StatusNotFound {
		t.Fatalf("delete conf again: status %d, response %+v, err %v", status, del, err)
	}
}

type UpdateIMSAS struct {
	ServerName              string   `json:"serverName"`
	PublicServiceIdentities []string `json:"publicServiceIdentities"`
}

func updateIMSAS(url string, client *http.Client, token, name string, as UpdateIMSAS) (int, error) {
	status, _, err := apiDo[IMSMessageResponse](client, "PUT", url+imsASPath+"/"+name, token, as)
	return status, err
}

func strPtr(s string) *string {
	return &s
}

func TestIMSServiceProfiles_TS29228_B2(t *testing.T) {
	env, client, token, notifier := newIMSServicesTestEnv(t)
	url := env.Server.URL
	path := url + imsSPPath + "/mc"

	for _, as := range []IMSApplicationServerItem{{Name: "mcptt", ServerName: "sip:mcptt.ims.example.org"}, {Name: "conf", ServerName: "sip:conf.ims.example.org"}, {Name: "ip-sm-gw", ServerName: "sip:ipsmgw.ims.example.org"}} {
		if status, resp, err := createIMSAS(url, client, token, as); err != nil || status != http.StatusCreated {
			t.Fatalf("create %s: status %d, response %+v, err %v", as.Name, status, resp, err)
		}
	}

	status, resp, err := apiDo[IMSServiceProfileResponse](client, "GET", path, token, nil)
	if err != nil || status != http.StatusNotFound {
		t.Fatalf("get a missing service profile: status %d, response %+v, err %v", status, resp, err)
	}

	if status, _, err := apiDo[IMSMessageResponse](client, "PUT", path, token, IMSServiceProfileBody{InitialFilterCriteria: mcpttFilterCriteria("sip:mcptt.ims.example.org")}); err != nil || status != http.StatusNotFound {
		t.Fatalf("update a missing service profile: status %d, err %v", status, err)
	}

	status, resp, err = createIMSSP(url, client, token, IMSServiceProfileBody{Name: "mc"})
	if err != nil || status != http.StatusCreated || !reflect.DeepEqual(resp.Result, IMSServiceProfileItem{Name: "mc", ApplicationServers: []string{}, Services: &IMSServicesBody{}}) {
		t.Fatalf("create: status %d, response %+v, err %v", status, resp, err)
	}

	for name, tc := range map[string]struct {
		sp     IMSServiceProfileBody
		status int
		reason string
	}{
		"no name":                    {IMSServiceProfileBody{}, http.StatusBadRequest, ""},
		"existing name":              {IMSServiceProfileBody{Name: "mc"}, http.StatusConflict, "Service profile already exists"},
		"unknown application server": {IMSServiceProfileBody{Name: "x", InitialFilterCriteria: mcpttFilterCriteria("sip:missing.ims.example.org")}, http.StatusBadRequest, "Invalid initial filter criteria: criterion 1: no application server has the Server Name sip:missing.ims.example.org"},
	} {
		status, resp, err := createIMSSP(url, client, token, tc.sp)
		if err != nil || status != tc.status || resp.Error == "" || (tc.reason != "" && resp.Error != tc.reason) {
			t.Fatalf("%s: status %d, response %+v, err %v; want %d %q", name, status, resp, err, tc.status, tc.reason)
		}
	}

	sp, err := env.DB.GetIMSServiceProfile(context.Background(), "mc")
	if err != nil {
		t.Fatalf("get service profile: %v", err)
	}

	get := func(t *testing.T) IMSServiceProfileItem {
		t.Helper()

		status, resp, err := apiDo[IMSServiceProfileResponse](client, "GET", path, token, nil)
		if err != nil || status != http.StatusOK || resp.Result.Name != "mc" {
			t.Fatalf("get: status %d, response %+v, err %v", status, resp, err)
		}

		return resp.Result
	}

	mcptt, sms := mcpttFilterCriteria("sip:mcptt.ims.example.org"), smsOverIPFilterCriteria("sip:ipsmgw.ims.example.org")

	for _, tc := range []struct {
		ifcs     string
		servers  []string
		services *IMSServicesBody
	}{
		{mcptt, []string{"mcptt"}, &IMSServicesBody{MCPTT: strPtr("mcptt")}},
		{sms, []string{"ip-sm-gw"}, &IMSServicesBody{SMSOverIP: strPtr("ip-sm-gw")}},
		{mcptt + sms, []string{"mcptt", "ip-sm-gw"}, &IMSServicesBody{MCPTT: strPtr("mcptt"), SMSOverIP: strPtr("ip-sm-gw")}},
		{sms + mcptt, []string{"ip-sm-gw", "mcptt"}, nil},
		{conferenceFilterCriteria + mcptt, []string{"conf", "mcptt"}, nil},
		{"", []string{}, &IMSServicesBody{}},
	} {
		status, resp, err := apiDo[IMSMessageResponse](client, "PUT", path, token, IMSServiceProfileBody{InitialFilterCriteria: tc.ifcs})
		if err != nil || status != http.StatusOK {
			t.Fatalf("set %q: status %d, response %+v, err %v", tc.ifcs, status, resp, err)
		}

		want := IMSServiceProfileItem{Name: "mc", InitialFilterCriteria: tc.ifcs, ApplicationServers: tc.servers, Services: tc.services}
		if got := get(t); !reflect.DeepEqual(got, want) {
			t.Fatalf("service profile = %+v, want %+v", got, want)
		}

		if got := notifier.take(); !slices.Equal(got, []string{"service-profile:" + sp.ID}) {
			t.Fatalf("notifications = %v, want the service profile", got)
		}
	}

	prioritized := `<InitialFilterCriteria><Priority>9</Priority><ApplicationServer><ServerName>SIP:conf.ims.example.org</ServerName></ApplicationServer></InitialFilterCriteria>
<InitialFilterCriteria><Priority>2</Priority><ApplicationServer><ServerName>sip:mcptt.ims.example.org</ServerName></ApplicationServer></InitialFilterCriteria>`

	if status, resp, err := apiDo[IMSMessageResponse](client, "PUT", path, token, IMSServiceProfileBody{InitialFilterCriteria: prioritized}); err != nil || status != http.StatusOK {
		t.Fatalf("set prioritized criteria: status %d, response %+v, err %v", status, resp, err)
	}

	if got := get(t); !slices.Equal(got.ApplicationServers, []string{"mcptt", "conf"}) || strings.Contains(got.InitialFilterCriteria, "Priority") {
		t.Fatalf("prioritized criteria read back as %+v", got)
	}

	notifier.take()

	for name, tc := range map[string]struct {
		ifcs   string
		reason string
	}{
		"unknown application server": {mcpttFilterCriteria("sip:missing.ims.example.org"), "criterion 1: no application server has the Server Name sip:missing.ims.example.org"},
		"misspelled element":         {"<InitialFilterCriteria><ApplicationServer><ServerName>sip:conf.ims.example.org</ServerName><DefaultHandlng>1</DefaultHandlng></ApplicationServer></InitialFilterCriteria>", "unexpected <ApplicationServer/DefaultHandlng>, or it is out of order or repeated"},
		"not a regular expression":   {"<InitialFilterCriteria><TriggerPoint><ConditionTypeCNF>0</ConditionTypeCNF><SPT><Group>0</Group><RequestURI>(</RequestURI></SPT></TriggerPoint><ApplicationServer><ServerName>sip:conf.ims.example.org</ServerName></ApplicationServer></InitialFilterCriteria>", ""},
		"registration type":          {"<InitialFilterCriteria><TriggerPoint><ConditionTypeCNF>0</ConditionTypeCNF><SPT><Group>0</Group><Method>INVITE</Method><Extension><RegistrationType>0</RegistrationType></Extension></SPT></TriggerPoint><ApplicationServer><ServerName>sip:conf.ims.example.org</ServerName></ApplicationServer></InitialFilterCriteria>", "registration types only apply to the REGISTER method"},
		"not XML":                    {"hello", "text outside InitialFilterCriteria"},
	} {
		status, resp, err := apiDo[IMSMessageResponse](client, "PUT", path, token, IMSServiceProfileBody{InitialFilterCriteria: tc.ifcs})
		if err != nil || status != http.StatusBadRequest || !strings.HasPrefix(resp.Error, "Invalid initial filter criteria: ") || (tc.reason != "" && !strings.HasSuffix(resp.Error, tc.reason)) {
			t.Fatalf("%s: status %d, response %+v, err %v; want 400 %q", name, status, resp, err, tc.reason)
		}
	}

	if status, resp, err := apiDo[IMSMessageResponse](client, "PUT", path, token, map[string]any{"initialFilterCriteria": "", "initialFilterCriterion": ""}); err != nil || status != http.StatusBadRequest {
		t.Fatalf("an unknown field: status %d, response %+v, err %v; want 400", status, resp, err)
	}

	if got := notifier.take(); len(got) != 0 {
		t.Fatalf("failed updates notified %v", got)
	}

	if got := get(t); !slices.Equal(got.ApplicationServers, []string{"mcptt", "conf"}) {
		t.Fatalf("rejected updates changed the service profile to %+v", got)
	}

	status, list, err := apiDo[ListIMSServiceProfilesResponse](client, "GET", url+imsSPPath, token, nil)
	if err != nil || status != http.StatusOK || len(list.Result.Items) != 1 || list.Result.Items[0].Name != "mc" {
		t.Fatalf("list: status %d, response %+v, err %v", status, list, err)
	}

	if status, del, err := apiDo[IMSMessageResponse](client, "DELETE", path, token, nil); err != nil || status != http.StatusOK {
		t.Fatalf("delete: status %d, response %+v, err %v", status, del, err)
	}

	if status, del, err := apiDo[IMSMessageResponse](client, "DELETE", path, token, nil); err != nil || status != http.StatusNotFound {
		t.Fatalf("delete again: status %d, response %+v, err %v", status, del, err)
	}
}

func TestProfileIMSServiceProfiles_TS23228_4_3_3_4(t *testing.T) {
	env, client, token, notifier := newIMSServicesTestEnv(t)
	url := env.Server.URL
	path := url + "/api/v1/profiles/mc/ims-service-profiles"

	if status, _, err := apiDo[ProfileIMSServiceProfilesResponse](client, "GET", path, token, nil); err != nil || status != http.StatusNotFound {
		t.Fatalf("get on a missing profile: status %d, err %v", status, err)
	}

	if _, _, err := createProfile(url, client, token, &CreateProfileParams{Name: "mc", UeAmbrUplink: "200 Mbps", UeAmbrDownlink: "200 Mbps"}); err != nil {
		t.Fatalf("create profile: %s", err)
	}

	profile, err := env.DB.GetProfile(context.Background(), "mc")
	if err != nil {
		t.Fatalf("get profile: %v", err)
	}

	get := func(t *testing.T) ProfileIMSServiceProfilesBody {
		t.Helper()

		status, resp, err := apiDo[ProfileIMSServiceProfilesResponse](client, "GET", path, token, nil)
		if err != nil || status != http.StatusOK {
			t.Fatalf("get: status %d, response %+v, err %v", status, resp, err)
		}

		return resp.Result
	}

	if got := get(t); got.MMTel != nil || got.MCPTT != nil {
		t.Fatalf("service profiles of a new profile = %+v, want none", got)
	}

	for _, name := range []string{"volte", "mcptt"} {
		if status, resp, err := createIMSSP(url, client, token, IMSServiceProfileBody{Name: name}); err != nil || status != http.StatusCreated {
			t.Fatalf("create service profile %s: status %d, response %+v, err %v", name, status, resp, err)
		}
	}

	both := ProfileIMSServiceProfilesBody{MMTel: strPtr("volte"), MCPTT: strPtr("mcptt")}

	if status, resp, err := apiDo[IMSMessageResponse](client, "PUT", path, token, both); err != nil || status != http.StatusOK {
		t.Fatalf("assign: status %d, response %+v, err %v", status, resp, err)
	}

	if got := get(t); !reflect.DeepEqual(got, both) {
		t.Fatalf("service profiles = %+v, want %+v", got, both)
	}

	if got := notifier.take(); !slices.Equal(got, []string{"profile:" + profile.ID}) {
		t.Fatalf("notifications = %v, want the profile", got)
	}

	status, del, err := apiDo[IMSMessageResponse](client, "DELETE", url+imsSPPath+"/mcptt", token, nil)
	if err != nil || status != http.StatusConflict || del.Error != "Service profile is assigned to a profile" {
		t.Fatalf("delete an assigned service profile: status %d, response %+v, err %v", status, del, err)
	}

	status, resp, err := apiDo[IMSMessageResponse](client, "PUT", path, token, ProfileIMSServiceProfilesBody{MMTel: strPtr("missing")})
	if err != nil || status != http.StatusBadRequest || resp.Error != "Service profile not found: missing" {
		t.Fatalf("assign a missing service profile: status %d, response %+v, err %v", status, resp, err)
	}

	if status, resp, err := apiDo[IMSMessageResponse](client, "PUT", path, token, map[string]any{"mmtel": "volte", "mcpt": "mcptt"}); err != nil || status != http.StatusBadRequest {
		t.Fatalf("assign with a misspelt set: status %d, response %+v, err %v; want 400", status, resp, err)
	}

	if got := get(t); !reflect.DeepEqual(got, both) {
		t.Fatalf("a rejected assignment changed it to %+v", got)
	}

	if status, resp, err := apiDo[IMSMessageResponse](client, "PUT", path, token, ProfileIMSServiceProfilesBody{MMTel: strPtr("volte")}); err != nil || status != http.StatusOK {
		t.Fatalf("unassign mcptt: status %d, response %+v, err %v", status, resp, err)
	}

	if got := get(t); got.MCPTT != nil || got.MMTel == nil || *got.MMTel != "volte" {
		t.Fatalf("service profiles = %+v, want volte alone", got)
	}

	if status, del, err := apiDo[IMSMessageResponse](client, "DELETE", url+imsSPPath+"/mcptt", token, nil); err != nil || status != http.StatusOK {
		t.Fatalf("delete an unassigned service profile: status %d, response %+v, err %v", status, del, err)
	}
}

func TestSubscriberProfileChangeNotifiesIMS(t *testing.T) {
	env, client, token, notifier := newIMSServicesTestEnv(t)
	url := env.Server.URL

	if _, _, err := createProfile(url, client, token, &CreateProfileParams{Name: "mc", UeAmbrUplink: "200 Mbps", UeAmbrDownlink: "200 Mbps"}); err != nil {
		t.Fatalf("create profile: %s", err)
	}

	if status, resp, err := createPolicy(url, client, token, &CreatePolicyParams{
		Name: "mc", ProfileName: "mc", SliceName: DefaultSliceName, DataNetworkName: "internet",
		SessionAmbrUplink: "100 Mbps", SessionAmbrDownlink: "100 Mbps", Var5qi: 9, Arp: 3,
	}); err != nil || status != http.StatusCreated {
		t.Fatalf("create policy: status %d, response %+v, err %v", status, resp, err)
	}

	if got := notifier.take(); !slices.Equal(got, []string{"all"}) {
		t.Fatalf("notifications = %v, want every registered subscriber after a policy change", got)
	}

	if status, resp, err := createSubscriber(url, client, token, &CreateSubscriberParams{Imsi: Imsi, Key: Key, Opc: Opc, SequenceNumber: SequenceNumber, ProfileName: DefaultProfileName}); err != nil || status != http.StatusCreated {
		t.Fatalf("create subscriber: status %d, response %+v, err %v", status, resp, err)
	}

	if status, resp, err := updateSubscriber(url, client, token, Imsi, &UpdateSubscriberParams{Imsi: Imsi, ProfileName: DefaultProfileName, Description: "same profile"}); err != nil || status != http.StatusOK {
		t.Fatalf("update without a profile change: status %d, response %+v, err %v", status, resp, err)
	}

	if got := notifier.take(); len(got) != 0 {
		t.Fatalf("an update keeping the profile notified %v", got)
	}

	if status, resp, err := updateSubscriber(url, client, token, Imsi, &UpdateSubscriberParams{Imsi: Imsi, ProfileName: "mc"}); err != nil || status != http.StatusOK {
		t.Fatalf("update to mc: status %d, response %+v, err %v", status, resp, err)
	}

	if got := notifier.take(); !slices.Equal(got, []string{"subscriber:" + Imsi}) {
		t.Fatalf("notifications = %v, want the subscriber", got)
	}

	if status, resp, err := updateSubscriber(url, client, token, Imsi, &UpdateSubscriberParams{Imsi: Imsi, ProfileName: "mc", Msisdn: "+15550100"}); err != nil || status != http.StatusOK {
		t.Fatalf("add an MSISDN: status %d, response %+v, err %v", status, resp, err)
	}

	if status, resp, err := updateSubscriber(url, client, token, Imsi, &UpdateSubscriberParams{Imsi: Imsi, ProfileName: DefaultProfileName, Msisdn: "+15550199"}); err != nil || status != http.StatusOK {
		t.Fatalf("change the MSISDN and the profile: status %d, response %+v, err %v", status, resp, err)
	}

	if got := notifier.take(); !slices.Equal(got, []string{"subscriber:" + Imsi, "subscriber:" + Imsi}) {
		t.Fatalf("notifications = %v, want the subscriber twice", got)
	}
}

func TestIMSApplicationServersFollowOperatorID(t *testing.T) {
	env, client, token, _ := newIMSServicesTestEnv(t)
	url := env.Server.URL

	if status, resp, err := updateOperatorID(url, client, token, &UpdateOperatorIDParams{Mcc: "001", Mnc: "01"}); err != nil || status != http.StatusCreated {
		t.Fatalf("set operator ID: status %d, response %+v, err %v", status, resp, err)
	}

	if status, resp, err := createIMSAS(url, client, token, IMSApplicationServerItem{
		Name:                    "mcptt",
		ServerName:              "sip:mcptt.ims.mnc001.mcc001.3gppnetwork.org",
		PublicServiceIdentities: []string{"sip:!.*!@mcptt.ims.mnc001.mcc001.3gppnetwork.org"},
	}); err != nil || status != http.StatusCreated {
		t.Fatalf("create mcptt: status %d, response %+v, err %v", status, resp, err)
	}

	if status, resp, err := updateOperatorID(url, client, token, &UpdateOperatorIDParams{Mcc: "999", Mnc: "010"}); err != nil || status != http.StatusCreated {
		t.Fatalf("update operator ID: status %d, response %+v, err %v", status, resp, err)
	}

	status, resp, err := apiDo[IMSApplicationServerResponse](client, "GET", url+imsASPath+"/mcptt", token, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("get mcptt: status %d, response %+v, err %v", status, resp, err)
	}

	want := IMSApplicationServerItem{
		Name:                    "mcptt",
		ServerName:              "sip:mcptt.ims.mnc010.mcc999.3gppnetwork.org",
		PublicServiceIdentities: []string{"sip:!.*!@mcptt.ims.mnc010.mcc999.3gppnetwork.org"},
	}
	if !reflect.DeepEqual(resp.Result, want) {
		t.Fatalf("mcptt = %+v, want %+v", resp.Result, want)
	}
}

func TestIMSServicesPermissions(t *testing.T) {
	env, err := setupServer(filepath.Join(t.TempDir(), "db.sqlite3"))
	if err != nil {
		t.Fatalf("couldn't create test server: %s", err)
	}

	t.Cleanup(env.Server.Close)

	url := env.Server.URL
	admin := newTestClient(env.Server)

	adminToken, err := initializeAndRefresh(url, admin)
	if err != nil {
		t.Fatalf("login: %s", err)
	}

	if status, resp, err := createIMSAS(url, admin, adminToken, IMSApplicationServerItem{Name: "as", ServerName: "sip:as.ims.example.org"}); err != nil || status != http.StatusCreated {
		t.Fatalf("create AS: status %d, response %+v, err %v", status, resp, err)
	}

	readOnly := newTestClient(env.Server)

	readOnlyToken, err := createUserAndLogin(url, adminToken, "readonly@ellanetworks.com", RoleReadOnly, readOnly)
	if err != nil {
		t.Fatalf("create read-only user: %s", err)
	}

	manager := newTestClient(env.Server)

	managerToken, err := createUserAndLogin(url, adminToken, "manager@ellanetworks.com", RoleNetworkManager, manager)
	if err != nil {
		t.Fatalf("create network manager: %s", err)
	}

	if status, resp, err := createIMSSP(url, admin, adminToken, IMSServiceProfileBody{Name: "sp", InitialFilterCriteria: mcpttFilterCriteria("sip:as.ims.example.org")}); err != nil || status != http.StatusCreated {
		t.Fatalf("create service profile: status %d, response %+v, err %v", status, resp, err)
	}

	for _, path := range []string{imsASPath, imsASPath + "/as", imsSPPath, imsSPPath + "/sp", "/api/v1/profiles/default/ims-service-profiles"} {
		status, _, err := apiDo[map[string]any](readOnly, "GET", url+path, readOnlyToken, nil)
		if err != nil || status != http.StatusOK {
			t.Fatalf("read-only GET %s: status %d, err %v", path, status, err)
		}
	}

	if status, _, err := createIMSAS(url, readOnly, readOnlyToken, IMSApplicationServerItem{Name: "ro", ServerName: "sip:ro.ims.example.org"}); err != nil || status != http.StatusForbidden {
		t.Fatalf("read-only create AS: status %d, err %v", status, err)
	}

	if status, _, err := createIMSSP(url, readOnly, readOnlyToken, IMSServiceProfileBody{Name: "ro"}); err != nil || status != http.StatusForbidden {
		t.Fatalf("read-only create service profile: status %d, err %v", status, err)
	}

	if status, _, err := apiDo[IMSMessageResponse](readOnly, "PUT", url+"/api/v1/profiles/default/ims-service-profiles", readOnlyToken, ProfileIMSServiceProfilesBody{}); err != nil || status != http.StatusForbidden {
		t.Fatalf("read-only assign service profiles: status %d, err %v", status, err)
	}

	if status, _, err := apiDo[IMSMessageResponse](manager, "PUT", url+"/api/v1/profiles/default/ims-service-profiles", managerToken, ProfileIMSServiceProfilesBody{MCPTT: strPtr("sp")}); err != nil || status != http.StatusOK {
		t.Fatalf("network manager assign service profiles: status %d, err %v", status, err)
	}
}

func TestIMSNamesAreBounded(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)
	url := env.Server.URL
	long := strings.Repeat("a", 256)

	status, _, err := apiDo[map[string]any](client, "POST", url+"/api/v1/integrations/ims/application-servers", token, map[string]any{"name": long, "serverName": "sip:as.example.org"})
	if err != nil || status != http.StatusBadRequest {
		t.Fatalf("create an application server with a 256-character name: status %d, err %v", status, err)
	}
}

func TestEntitlementChangesNotifyEveryIMSSubscriber(t *testing.T) {
	env, client, token, notifier := newIMSServicesTestEnv(t)
	url := env.Server.URL

	if _, _, err := createProfile(url, client, token, &CreateProfileParams{Name: "mc", UeAmbrUplink: "200 Mbps", UeAmbrDownlink: "200 Mbps"}); err != nil {
		t.Fatalf("create profile: %s", err)
	}

	if status, resp, err := createPolicy(url, client, token, &CreatePolicyParams{
		Name: "mc", ProfileName: "mc", SliceName: DefaultSliceName, DataNetworkName: "internet",
		SessionAmbrUplink: "100 Mbps", SessionAmbrDownlink: "100 Mbps", Var5qi: 9, Arp: 3,
	}); err != nil || status != http.StatusCreated {
		t.Fatalf("create policy: status %d, response %+v, err %v", status, resp, err)
	}

	if status, resp, err := deletePolicy(url, client, token, "mc"); err != nil || status != http.StatusOK {
		t.Fatalf("delete policy: status %d, response %+v, err %v", status, resp, err)
	}

	ims := false
	if status, resp, err := apiDo[CreateDataNetworkResponse](client, "PUT", url+"/api/v1/networking/data-networks/internet", token, &UpdateDataNetworkParams{
		IPv4Pool: "10.45.0.0/22", DNS: "8.8.8.8", MTU: 1400, IMS: &ims,
	}); err != nil || status != http.StatusOK {
		t.Fatalf("update data network: status %d, response %+v, err %v", status, resp, err)
	}

	if status, resp, err := updateOperatorID(url, client, token, &UpdateOperatorIDParams{Mcc: "002", Mnc: "02"}); err != nil || status != http.StatusCreated {
		t.Fatalf("update operator ID: status %d, response %+v, err %v", status, resp, err)
	}

	if got := notifier.take(); !slices.Equal(got, []string{"all", "all", "all", "all"}) {
		t.Fatalf("notifications = %v, want every registered subscriber after each change", got)
	}
}
