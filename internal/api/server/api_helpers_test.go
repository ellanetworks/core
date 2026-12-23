// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

// Contains helper functions for testing the server
package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/api/server"
	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/kernel"
	"github.com/ellanetworks/core/internal/lmf"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	ellaraft "github.com/ellanetworks/core/internal/raft"
	"github.com/ellanetworks/core/internal/smf"
	"github.com/ellanetworks/core/internal/supportbundle"
	"golang.org/x/crypto/bcrypt"
)

const (
	FirstUserEmail = "my.user123@ellanetworks.com"
)

type FakeKernel struct{}

func (fk FakeKernel) CreateRoute(_ context.Context, destination netip.Prefix, gateway netip.Addr, priority int, networkInterface kernel.NetworkInterface) error {
	return nil
}

func (fk FakeKernel) DeleteRoute(_ context.Context, destination netip.Prefix, gateway netip.Addr, priority int, networkInterface kernel.NetworkInterface) error {
	return nil
}

func (fk FakeKernel) InterfaceExists(_ context.Context, networkInterface kernel.NetworkInterface) (bool, error) {
	return true, nil
}

func (fk FakeKernel) RouteExists(_ context.Context, destination netip.Prefix, gateway netip.Addr, priority int, networkInterface kernel.NetworkInterface) (bool, error) {
	return false, nil
}

func (fk FakeKernel) EnableIPForwarding(_ context.Context) error {
	return nil
}

func (fk FakeKernel) IsIPForwardingEnabled(_ context.Context) (bool, error) {
	return true, nil
}

func (fk FakeKernel) ReplaceRoute(_ context.Context, destination netip.Prefix, gateway netip.Addr, priority int, networkInterface kernel.NetworkInterface) error {
	return nil
}

func (fk FakeKernel) ListManagedRoutes(_ context.Context, networkInterface kernel.NetworkInterface) ([]kernel.ManagedRoute, error) {
	return nil, nil
}

func (fk FakeKernel) EnsureGatewaysOnInterfaceInNeighTable(_ context.Context, ifKey kernel.NetworkInterface) error {
	return nil
}

type dummyFS struct{}

func (dummyFS) Open(name string) (fs.File, error) {
	return nil, fs.ErrNotExist
}

// testEnv holds the components created by setupServer.
type testEnv struct {
	Server    *httptest.Server
	JWTSecret *server.JWTSecret
	DB        *db.Database
	SMF       *smf.SMF
	AMF       *amf.AMF
	LMF       *lmf.LMF
}

func setupServer(filepath string) (testEnv, error) {
	testdb, err := db.NewDatabaseWithoutRaft(context.Background(), filepath)
	if err != nil {
		return testEnv{}, err
	}

	return buildTestEnv(testdb)
}

// setupServerWithRaft is the slow path for tests that exercise cluster /
// restore behavior and therefore need a live Raft manager.
func setupServerWithRaft(filepath string) (testEnv, error) {
	testdb, err := db.NewDatabase(context.Background(), filepath, ellaraft.FastTestConfig())
	if err != nil {
		return testEnv{}, err
	}

	if err := testdb.WaitUntilReady(context.Background()); err != nil {
		return testEnv{}, err
	}

	return buildTestEnv(testdb)
}

func buildTestEnv(testdb *db.Database) (testEnv, error) {
	return buildTestEnvWithHSS(testdb, nil)
}

func buildTestEnvWithHSS(testdb *db.Database, hssInstance server.IMSSubscribers) (testEnv, error) {
	return buildTestEnvWith(testdb, hssInstance, nil)
}

func buildTestEnvWith(testdb *db.Database, hssInstance server.IMSSubscribers, imsProfiles server.IMSProfileNotifier, options ...func(*server.HandlerConfig)) (testEnv, error) {
	logger.SetDb(testdb)

	// Initialize SMF context with test stubs
	smfInstance := smf.New(&fakePCF{}, &fakeSessionStore{}, &fakeUPFClient{}, &fakeAMFCallback{})

	jwtSecret := server.NewJWTSecret([]byte("testsecret"))
	dummyfs := dummyFS{}

	cfg := config.Config{
		Interfaces: config.Interfaces{
			N2: config.N2Interface{
				Address:  "12.12.12.12",
				NGAPPort: 2152,
				S1APPort: 36412,
			},
			N3: config.N3Interface{
				Address: "13.13.13.13",
			},
			N6: config.N6Interface{
				Name: "eth1",
			},
			API: config.APIInterface{
				Port: 8443,
			},
			Diameter: config.DiameterInterface{
				Enabled: true,
				Address: "15.15.15.15",
				Port:    3868,
			},
		},
	}

	amfInstance := amf.New(testdb, nil, smfInstance)
	lmfInstance := lmf.New(amfInstance, nil, nil)
	handlerCfg := server.HandlerConfig{
		DB:           testdb,
		Config:       cfg,
		JWTSecret:    jwtSecret,
		SecureCookie: false,
		FrontendFS:   dummyfs,
		Sessions:     smfInstance,
		AMF:          amfInstance,
		LMF:          lmfInstance,
		HSS:          hssInstance,
		IMSProfiles:  imsProfiles,
		BcryptCost:   bcrypt.MinCost,
	}

	for _, o := range options {
		o(&handlerCfg)
	}

	ts := httptest.NewTLSServer(server.NewHandler(handlerCfg))

	supportbundle.ConfigProvider = func(ctx context.Context) ([]byte, error) {
		return []byte("fake test config"), nil
	}

	return testEnv{
		Server:    ts,
		JWTSecret: jwtSecret,
		DB:        testdb,
		SMF:       smfInstance,
		AMF:       amfInstance,
		LMF:       lmfInstance,
	}, nil
}

// newTestClient returns an independent HTTP client for the given test server.
// Each call creates a fresh cookie jar, so different users/sessions don't
// interfere with each other. The TLS transport is shared from the server.
func newTestClient(ts *httptest.Server) *http.Client {
	jar, _ := cookiejar.New(nil)

	return &http.Client{
		Transport: ts.Client().Transport,
		Jar:       jar,
	}
}

func initializeAndRefresh(url string, client *http.Client) (string, error) {
	initParams := &InitializeParams{
		Email:    FirstUserEmail,
		Password: "password123",
	}

	statusCode, initResponse, err := initialize(url, client, initParams)
	if err != nil {
		return "", fmt.Errorf("couldn't create user: %s", err)
	}

	if statusCode != http.StatusCreated {
		return "", fmt.Errorf("expected status %d, got %d", http.StatusCreated, statusCode)
	}

	if initResponse.Result.Token == "" {
		return "", fmt.Errorf("expected non-empty token from initialize")
	}

	return initResponse.Result.Token, nil
}

func createUserAndLogin(url string, token string, email string, roleID RoleID, client *http.Client) (string, error) {
	user := &CreateUserParams{
		Email:    email,
		Password: "password123",
		RoleID:   roleID,
	}

	statusCode, _, err := createUser(url, client, token, user)
	if err != nil {
		return "", fmt.Errorf("couldn't create user: %s", err)
	}

	if statusCode != http.StatusCreated {
		return "", fmt.Errorf("expected status %d, got %d", http.StatusCreated, statusCode)
	}

	loginParams := &LoginParams{
		Email:    email,
		Password: "password123",
	}

	statusCode, loginResp, err := login(url, client, loginParams)
	if err != nil {
		return "", fmt.Errorf("couldn't login: %s", err)
	}

	if statusCode != http.StatusOK {
		return "", fmt.Errorf("expected status %d, got %d", http.StatusOK, statusCode)
	}

	if loginResp.Result.Token == "" {
		return "", fmt.Errorf("expected non-empty token from login")
	}

	return loginResp.Result.Token, nil
}

// Stub adapters for SMF initialization in tests.

type fakePCF struct{}

func (f *fakePCF) CreateAssociation(context.Context, string, smf.PolicyContext) (*smf.PolicyDecision, error) {
	return nil, fmt.Errorf("not implemented in test")
}

func (f *fakePCF) UpdateAssociation(context.Context, string, smf.SubscribedQoS) (*smf.PolicyDecision, error) {
	return nil, fmt.Errorf("not implemented in test")
}

func (f *fakePCF) ReportEnforcementFailure(string, []smf.RuleReport, smf.EnforcementFailure) {}

func (f *fakePCF) TerminateAssociation(string) {}

type fakeSessionStore struct{}

func (f *fakeSessionStore) Config(context.Context, models.Snssai) (smf.DataNetworkConfig, error) {
	return smf.DataNetworkConfig{}, nil
}

func (f *fakeSessionStore) ResolveDNN(_ context.Context, _ string) (smf.DNNStore, error) {
	return f, nil
}

func (f *fakeSessionStore) AllocateIP(_ context.Context, _ string, _ uint8) (netip.Addr, error) {
	return netip.Addr{}, fmt.Errorf("not implemented in test")
}

func (f *fakeSessionStore) ReleaseIP(_ context.Context, _ string, _ uint8) (netip.Addr, error) {
	return netip.Addr{}, fmt.Errorf("not implemented in test")
}

func (f *fakeSessionStore) AllocateIPv6(_ context.Context, _ string, _ uint8) (netip.Addr, error) {
	return netip.Addr{}, fmt.Errorf("not implemented in test")
}

func (f *fakeSessionStore) ReleaseIPv6(_ context.Context, _ string, _ uint8) (netip.Addr, error) {
	return netip.Addr{}, fmt.Errorf("not implemented in test")
}

func (f *fakeSessionStore) IncrementDailyUsageBatch(_ context.Context, _ []models.SubscriberUsage) error {
	return nil
}

func (f *fakeSessionStore) InsertFlowReports(_ context.Context, _ []*models.FlowReportRequest) error {
	return nil
}

func (f *fakeSessionStore) ListFramedRoutes(_ context.Context, _ string) ([]netip.Prefix, error) {
	return nil, nil
}

func (f *fakeSessionStore) GetStaticIP(_ context.Context, _ string, _ bool) (netip.Addr, bool, error) {
	return netip.Addr{}, false, nil
}

type fakeUPFClient struct{}

func (f *fakeUPFClient) EstablishSession(ctx context.Context, req *models.EstablishRequest) (*models.EstablishResponse, error) {
	return nil, fmt.Errorf("not implemented in test")
}

func (f *fakeUPFClient) ModifySession(ctx context.Context, req *models.ModifyRequest) (*models.ModifyResponse, error) {
	return &models.ModifyResponse{}, nil
}

func (f *fakeUPFClient) QueryUsage(ctx context.Context, _ uint64, _ models.UsageReportTrigger) ([]models.UsageReport, error) {
	return nil, nil
}

func (f *fakeUPFClient) PeekUsage(ctx context.Context, _ uint64) ([]models.UsageReport, error) {
	return nil, nil
}

func (f *fakeUPFClient) DeleteSession(ctx context.Context, _ uint64) ([]models.UsageReport, error) {
	return nil, nil
}

func (f *fakeUPFClient) SuppressDownlinkDataNotification(ctx context.Context, remoteSEID uint64) {}

func (f *fakeUPFClient) ClearDownlinkDataNotification(ctx context.Context, remoteSEID uint64) {}

func (f *fakeUPFClient) UpdateFilters(ctx context.Context, policyID string, direction models.Direction, rules []models.FilterRule) error {
	return nil
}

func (f *fakeUPFClient) RegisterIPv6Session(ctx context.Context, reg *models.IPv6SessionRegistration) error {
	return nil
}

func (f *fakeUPFClient) UnregisterIPv6Session(ctx context.Context, ulTEID uint32) error {
	return nil
}

type fakeAMFCallback struct{}

func (f *fakeAMFCallback) TransferN1(ctx context.Context, supi etsi.SUPI, n1Msg []byte, pduSessionID uint8) error {
	return nil
}

func (f *fakeAMFCallback) TransferN1N2(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, snssai *models.Snssai, n1Msg, n2Msg []byte) (models.N1N2MessageTransferCause, error) {
	return models.N1N2TransferInitiated, nil
}

func (f *fakeAMFCallback) ModifyN1N2(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, n1Msg, n2Msg []byte) error {
	return nil
}

func (f *fakeAMFCallback) ReleaseSession(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, n1Msg, n2Transfer []byte) error {
	return nil
}

func (f *fakeAMFCallback) ReleaseAccessResources(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, n2Transfer []byte) error {
	return nil
}

func (f *fakeAMFCallback) N2TransferOrPage(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, snssai *models.Snssai, n2Msg []byte, _ *models.Arp) (models.N1N2MessageTransferCause, error) {
	return models.N1N2TransferInitiated, nil
}

func (f *fakeAMFCallback) SMContextStatusNotifyRelease(_ context.Context, _ etsi.SUPI, _ uint8, _ string, _ []byte) {
}

func (f *fakeAMFCallback) AssignEPSBearerIdentity(_ etsi.SUPI, _ uint8, _ string) (uint8, error) {
	return 0, nil
}

func (f *fakeAMFCallback) ReleaseEPSBearerIdentities(_ etsi.SUPI, _ uint8, _ string, _ []uint8) {
}

func (f *fakeAMFCallback) ExtendedNASTimers(_ etsi.SUPI) bool {
	return false
}

func (f *fakeAMFCallback) NBIoT(_ etsi.SUPI) bool {
	return false
}

// ── Profile test helpers ────────────────────────────────────────────────

type CreateProfileParams struct {
	Name           string `json:"name"`
	UeAmbrUplink   string `json:"ue_ambr_uplink"`
	UeAmbrDownlink string `json:"ue_ambr_downlink"`
	Allow4G        *bool  `json:"allow_4g,omitempty"`
	Allow5G        *bool  `json:"allow_5g,omitempty"`
}

type ProfileResponse struct {
	Name           string `json:"name"`
	UeAmbrUplink   string `json:"ue_ambr_uplink"`
	UeAmbrDownlink string `json:"ue_ambr_downlink"`
}

type CreateProfileResponseResult struct {
	Message string `json:"message"`
}

type CreateProfileResponse struct {
	Result CreateProfileResponseResult `json:"result"`
	Error  string                      `json:"error,omitempty"`
}

type DeleteProfileResponseResult struct {
	Message string `json:"message"`
}

type DeleteProfileResponse struct {
	Result DeleteProfileResponseResult `json:"result"`
	Error  string                      `json:"error,omitempty"`
}

type GetProfileResponse struct {
	Result ProfileResponse `json:"result"`
	Error  string          `json:"error,omitempty"`
}

type ListProfilesResponseResult struct {
	Items      []ProfileResponse `json:"items"`
	Page       int               `json:"page"`
	PerPage    int               `json:"per_page"`
	TotalCount int               `json:"total_count"`
}

type ListProfilesResponse struct {
	Result ListProfilesResponseResult `json:"result"`
	Error  string                     `json:"error,omitempty"`
}

func setDataNetworkNAT(url string, client *http.Client, token string, name string, enabled bool) (int, error) {
	_, slices, err := apiDo[ListSlicesResponse](client, "GET", url+"/api/v1/slices?per_page=100", token, nil)
	if err != nil {
		return 0, err
	}

	code := http.StatusNotFound

	for _, slice := range slices.Result.Items {
		c, _, err := apiDo[CreatePolicyResponse](client, "PUT", url+"/api/v1/slices/"+slice.Name+"/data-networks/"+name, token, map[string]bool{"nat": enabled})
		if err != nil {
			return c, err
		}

		if c != http.StatusNotFound {
			code = c
		}

		if c != http.StatusOK && c != http.StatusNotFound {
			return c, nil
		}
	}

	return code, nil
}

func newAuthedTestEnv(t *testing.T) (testEnv, *http.Client, string) {
	t.Helper()

	env, err := setupServer(filepath.Join(t.TempDir(), "db.sqlite3"))
	if err != nil {
		t.Fatalf("couldn't create test server: %s", err)
	}

	t.Cleanup(env.Server.Close)

	client := newTestClient(env.Server)

	token, err := initializeAndRefresh(env.Server.URL, client)
	if err != nil {
		t.Fatalf("couldn't create first user and login: %s", err)
	}

	return env, client, token
}

func apiDo[T any](client *http.Client, method, url, token string, payload any) (int, *T, error) {
	var reader io.Reader

	if payload != nil {
		body, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}

		reader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(context.Background(), method, url, reader)
	if err != nil {
		return 0, nil, err
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}

	defer func() {
		if err := res.Body.Close(); err != nil {
			panic(err)
		}
	}()

	var decoded T
	if err := json.NewDecoder(res.Body).Decode(&decoded); err != nil {
		return 0, nil, err
	}

	return res.StatusCode, &decoded, nil
}

func createProfile(url string, client *http.Client, token string, data *CreateProfileParams) (int, *CreateProfileResponse, error) {
	return apiDo[CreateProfileResponse](client, "POST", url+"/api/v1/profiles", token, data)
}

// ── Slice test helpers ──────────────────────────────────────────────────

type CreateSliceParams struct {
	Name string `json:"name"`
	Sst  int    `json:"sst"`
	Sd   string `json:"sd,omitempty"`
}

type SliceResponse struct {
	Name string `json:"name"`
	Sst  int    `json:"sst"`
	Sd   string `json:"sd,omitempty"`
}

type CreateSliceResponseResult struct {
	Message string `json:"message"`
}

type CreateSliceResponse struct {
	Result CreateSliceResponseResult `json:"result"`
	Error  string                    `json:"error,omitempty"`
}

type UpdateSliceParams struct {
	Sst int    `json:"sst"`
	Sd  string `json:"sd,omitempty"`
}

type UpdateSliceResponseResult struct {
	Message string `json:"message"`
}

type UpdateSliceResponse struct {
	Result UpdateSliceResponseResult `json:"result"`
	Error  string                    `json:"error,omitempty"`
}

type GetSliceResponse struct {
	Result SliceResponse `json:"result"`
	Error  string        `json:"error,omitempty"`
}

type ListSlicesResponseResult struct {
	Items      []SliceResponse `json:"items"`
	Page       int             `json:"page"`
	PerPage    int             `json:"per_page"`
	TotalCount int             `json:"total_count"`
}

type ListSlicesResponse struct {
	Result ListSlicesResponseResult `json:"result"`
	Error  string                   `json:"error,omitempty"`
}

type DeleteSliceResponseResult struct {
	Message string `json:"message"`
}

type DeleteSliceResponse struct {
	Result DeleteSliceResponseResult `json:"result"`
	Error  string                    `json:"error,omitempty"`
}

type UpdateProfileParams struct {
	UeAmbrUplink   string `json:"ue_ambr_uplink"`
	UeAmbrDownlink string `json:"ue_ambr_downlink"`
	Allow4G        *bool  `json:"allow_4g,omitempty"`
	Allow5G        *bool  `json:"allow_5g,omitempty"`
}

type UpdateProfileResponseResult struct {
	Message string `json:"message"`
}

type UpdateProfileResponse struct {
	Result UpdateProfileResponseResult `json:"result"`
	Error  string                      `json:"error,omitempty"`
}

// ── Profile CRUD helpers (continued) ────────────────────────────────────

func listProfiles(url string, client *http.Client, token string) (int, *ListProfilesResponse, error) {
	return apiDo[ListProfilesResponse](client, "GET", url+"/api/v1/profiles", token, nil)
}

func getProfile(url string, client *http.Client, token string, name string) (int, *GetProfileResponse, error) {
	return apiDo[GetProfileResponse](client, "GET", url+"/api/v1/profiles/"+name, token, nil)
}

func editProfile(url string, client *http.Client, name string, token string, data *UpdateProfileParams) (int, *UpdateProfileResponse, error) {
	return apiDo[UpdateProfileResponse](client, "PUT", url+"/api/v1/profiles/"+name, token, data)
}

func deleteProfile(url string, client *http.Client, token string, name string) (int, *DeleteProfileResponse, error) {
	return apiDo[DeleteProfileResponse](client, "DELETE", url+"/api/v1/profiles/"+name, token, nil)
}

// ── Slice CRUD helpers ──────────────────────────────────────────────────

func createSlice(url string, client *http.Client, token string, data *CreateSliceParams) (int, *CreateSliceResponse, error) {
	return apiDo[CreateSliceResponse](client, "POST", url+"/api/v1/slices", token, data)
}

func listSlices(url string, client *http.Client, token string) (int, *ListSlicesResponse, error) {
	return apiDo[ListSlicesResponse](client, "GET", url+"/api/v1/slices", token, nil)
}

func getSlice(url string, client *http.Client, token string, name string) (int, *GetSliceResponse, error) {
	return apiDo[GetSliceResponse](client, "GET", url+"/api/v1/slices/"+name, token, nil)
}

func editSlice(url string, client *http.Client, name string, token string, data *UpdateSliceParams) (int, *UpdateSliceResponse, error) {
	return apiDo[UpdateSliceResponse](client, "PUT", url+"/api/v1/slices/"+name, token, data)
}

func deleteSlice(url string, client *http.Client, token string, name string) (int, *DeleteSliceResponse, error) {
	return apiDo[DeleteSliceResponse](client, "DELETE", url+"/api/v1/slices/"+name, token, nil)
}

func (*fakeUPFClient) InjectUplink(uint32, uint8, bool, []byte) error { return nil }

func (*fakeAMFCallback) ControlPlaneOnly(etsi.SUPI) bool { return false }

func (*fakeAMFCallback) DeliverDownlinkData(context.Context, etsi.SUPI, uint8, []byte) error {
	return nil
}

func (*fakeAMFCallback) PageForControlPlaneData(context.Context, etsi.SUPI, uint8) error { return nil }
