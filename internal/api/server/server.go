// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/pprof"
	"sync/atomic"

	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/bgp"
	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/cluster/pkiissuer"
	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/lmf"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/oidc"
	"github.com/ellanetworks/core/internal/smf"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
)

type HandlerConfig struct {
	DB                  *db.Database
	Config              config.Config
	JWTSecret           *JWTSecret
	SecureCookie        bool
	FrontendFS          fs.FS
	Sessions            smf.SessionQuerier
	AMF                 *amf.AMF
	MME                 *mme.MME
	HSS                 IMSSubscribers
	IMSProfiles         IMSProfileNotifier
	BGP                 *bgp.BGPService
	BcryptCost          int
	Ready               *atomic.Bool
	ReconcileRoutes     func(context.Context) error
	RegisterExtraRoutes func(*http.ServeMux)
	ClusterListener     *listener.Listener
	LMF                 *lmf.LMF
	Diameter            DiameterNode
	SEPP                SEPPRuntime
	DatapathAttachMode  func() string
	UPFs                func() []UPFStatus
	UPFAdmission        UPFAdmissionFunc
	InviteUPF           InviteUPFFunc
	Context             context.Context
	OIDC                OIDCSettings
	Encryption          EncryptionNode
}

func NewHandler(cfg HandlerConfig) http.Handler {
	dbInstance := cfg.DB
	appCfg := cfg.Config
	jwtSecret := cfg.JWTSecret
	secureCookie := cfg.SecureCookie
	embedFS := cfg.FrontendFS
	sessions := cfg.Sessions
	amfInstance := cfg.AMF
	mmeInstance := cfg.MME
	hssInstance := cfg.HSS
	bgpService := cfg.BGP
	bcryptCost := cfg.BcryptCost
	reconcileRoutes := cfg.ReconcileRoutes
	registerExtraRoutes := cfg.RegisterExtraRoutes
	lmfInstance := cfg.LMF

	oidcSettings := cfg.OIDC
	if oidcSettings == nil {
		oidcSettings = newOIDCSettings(cfg.Context, dbInstance)
	}

	mux := http.NewServeMux()

	// Status (Unauthenticated)
	ready := cfg.Ready
	if ready == nil {
		ready = &atomic.Bool{}
		ready.Store(true)
	}

	mux.HandleFunc("GET /api/v1/status", GetStatus(dbInstance, ready, cfg.DatapathAttachMode, cfg.Config.Encryption.Key.Type).ServeHTTP)
	mux.HandleFunc("GET /api/v1/livez", Livez().ServeHTTP)
	mux.HandleFunc("GET /api/v1/readyz", Readyz(cfg.Context, dbInstance, false, cfg.Encryption).ServeHTTP)

	// OpenAPI Specification (Unauthenticated)
	mux.HandleFunc("GET /api/v1/openapi.yaml", OpenAPISpec().ServeHTTP)

	// Metrics (Unauthenticated)
	mux.HandleFunc("GET /api/v1/metrics", GetMetrics().ServeHTTP)

	// Pprof (Authenticated)
	registerAuthenticatedPprof(mux, jwtSecret, dbInstance)

	// Authentication
	loginLimiter := newIPRateLimiter(LoginRateLimit, LoginRateWindow)
	lookupTokenLimiter := newIPRateLimiter(LookupTokenRateLimit, LookupTokenRateWindow)

	if cfg.Context != nil {
		context.AfterFunc(cfg.Context, func() {
			loginLimiter.stop()
			lookupTokenLimiter.stop()
		})
	}

	mux.HandleFunc("POST /api/v1/auth/login", Login(dbInstance, jwtSecret, cfg.Encryption, secureCookie, loginLimiter).ServeHTTP)
	mux.HandleFunc("POST /api/v1/auth/refresh", Refresh(dbInstance, jwtSecret, cfg.Encryption, secureCookie).ServeHTTP)
	mux.HandleFunc("POST /api/v1/auth/logout", Logout(dbInstance, oidcSettings, secureCookie).ServeHTTP)
	mux.HandleFunc("POST /api/v1/auth/lookup-token", rateLimit(lookupTokenLimiter, LookupToken(dbInstance, jwtSecret)).ServeHTTP)
	mux.HandleFunc("GET /api/v1/auth/oidc", GetOIDCLogin(oidcSettings).ServeHTTP)
	mux.HandleFunc("GET /api/v1/auth/oidc/login", StartOIDCLogin(dbInstance, oidcSettings, jwtSecret, loginLimiter).ServeHTTP)
	mux.HandleFunc("GET "+oidc.CallbackPath, OIDCCallback(dbInstance, oidcSettings, jwtSecret, secureCookie).ServeHTTP)
	mux.HandleFunc("POST /api/v1/auth/rotate-secret", Authenticate(jwtSecret, dbInstance, Authorize(PermRotateSecret, RotateSecret(dbInstance, jwtSecret))).ServeHTTP)

	// Initialization (Unauthenticated)
	mux.HandleFunc("POST /api/v1/init", Initialize(dbInstance, jwtSecret, secureCookie, bcryptCost, nil).ServeHTTP)

	// Users (Authenticated except for first user creation)
	mux.HandleFunc("GET /api/v1/users/me", Authenticate(jwtSecret, dbInstance, Authorize(PermReadMyUser, GetLoggedInUser(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/users/me/password", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateMyUserPassword, UpdateMyUserPassword(dbInstance, bcryptCost))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/users/me/api-tokens", Authenticate(jwtSecret, dbInstance, Authorize(PermListMyAPITokens, ListMyAPITokens(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/users/me/api-tokens", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateMyAPIToken, CreateMyAPIToken(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/users/me/api-tokens/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteMyAPIToken, DeleteMyAPIToken(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/users", Authenticate(jwtSecret, dbInstance, Authorize(PermListUsers, ListUsers(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/users", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateUser, CreateUser(dbInstance, bcryptCost))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/users/{email}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateUser, UpdateUser(dbInstance, oidcSettings))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/users/{email}/password", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateUserPassword, UpdateUserPassword(dbInstance, bcryptCost))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/users/{email}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadUser, GetUser(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/users/{email}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteUser, DeleteUser(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/users/{email}/password", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteUserPassword, DeleteUserPassword(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/users/{email}/oidc", Authenticate(jwtSecret, dbInstance, Authorize(PermUnlinkUser, UnlinkUser(dbInstance))).ServeHTTP)

	mux.HandleFunc("GET /api/v1/oidc", Authenticate(jwtSecret, dbInstance, Authorize(PermReadOIDC, GetOIDC(oidcSettings))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/oidc", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateOIDC, UpdateOIDC(oidcSettings))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/users/{email}/api-tokens", Authenticate(jwtSecret, dbInstance, Authorize(PermListUserAPITokens, ListUserAPITokens(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/users/{email}/api-tokens", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateUserAPIToken, CreateUserAPIToken(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/users/{email}/api-tokens/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteUserAPIToken, DeleteUserAPIToken(dbInstance))).ServeHTTP)

	// Subscribers (Authenticated)
	mux.HandleFunc("GET /api/v1/subscribers", Authenticate(jwtSecret, dbInstance, Authorize(PermListSubscribers, ListSubscribers(dbInstance, amfInstance, mmeInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/subscribers", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateSubscriber, CreateSubscriber(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/subscribers/{imsi}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateSubscriber, UpdateSubscriber(dbInstance, cfg.IMSProfiles))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/subscribers/{imsi}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadSubscriber, GetSubscriber(dbInstance, amfInstance, mmeInstance, sessions, hssInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/subscribers/{imsi}/ims/deregister", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateSubscriber, DeregisterSubscriberIMS(dbInstance, hssInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/subscribers/{imsi}/credentials", Authenticate(jwtSecret, dbInstance, Authorize(PermReadSubscriberCredentials, GetSubscriberCredentials(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/subscribers/{imsi}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteSubscriber, DeleteSubscriber(dbInstance, amfInstance, mmeInstance, hssInstance))).ServeHTTP)

	mux.HandleFunc("GET /api/v1/roamers", Authenticate(jwtSecret, dbInstance, Authorize(PermListSubscribers, ListRoamers(dbInstance, amfInstance, mmeInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/roamers/{imsi}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadSubscriber, GetRoamer(dbInstance, amfInstance, mmeInstance, sessions))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/roamers/{imsi}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateSubscriber, DeregisterRoamer(dbInstance))).ServeHTTP)

	// Subscriber Usage (Authenticated)
	mux.HandleFunc("GET /api/v1/subscriber-usage/retention", Authenticate(jwtSecret, dbInstance, Authorize(PermGetSubscriberUsageRetentionPolicy, GetSubscriberUsageRetentionPolicy(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/subscriber-usage/retention", Authenticate(jwtSecret, dbInstance, Authorize(PermSetSubscriberUsageRetentionPolicy, UpdateSubscriberUsageRetentionPolicy(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/subscriber-usage", Authenticate(jwtSecret, dbInstance, Authorize(PermClearSubscriberUsage, ClearSubscriberUsage(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/subscriber-usage", Authenticate(jwtSecret, dbInstance, Authorize(PermGetSubscriberUsage, GetSubscriberUsage(dbInstance))).ServeHTTP)

	// Policies (Authenticated)
	mux.HandleFunc("GET /api/v1/policies", Authenticate(jwtSecret, dbInstance, Authorize(PermListPolicies, ListPolicies(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/policies", Authenticate(jwtSecret, dbInstance, Authorize(PermCreatePolicy, CreatePolicy(dbInstance, cfg.IMSProfiles))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/policies/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdatePolicy, UpdatePolicy(dbInstance, cfg.IMSProfiles))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/policies/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadPolicy, GetPolicy(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/policies/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeletePolicy, DeletePolicy(dbInstance, cfg.IMSProfiles))).ServeHTTP)

	// Profiles (Authenticated)
	mux.HandleFunc("GET /api/v1/profiles", Authenticate(jwtSecret, dbInstance, Authorize(PermListProfiles, ListProfiles(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/profiles", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateProfile, CreateProfile(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/profiles/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateProfile, UpdateProfile(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/profiles/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadProfile, GetProfile(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/profiles/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteProfile, DeleteProfile(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/profiles/{name}/ims-service-profiles", Authenticate(jwtSecret, dbInstance, Authorize(PermReadProfile, GetProfileIMSServiceProfiles(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/profiles/{name}/ims-service-profiles", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateProfile, UpdateProfileIMSServiceProfiles(dbInstance, cfg.IMSProfiles))).ServeHTTP)

	// Slices (Authenticated)
	mux.HandleFunc("GET /api/v1/slices", Authenticate(jwtSecret, dbInstance, Authorize(PermListSlices, ListSlices(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/slices", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateSlice, CreateSlice(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/slices/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateSlice, UpdateSlice(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/slices/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadSlice, GetSlice(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/slices/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteSlice, DeleteSlice(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/slices/{name}/data-networks", Authenticate(jwtSecret, dbInstance, Authorize(PermReadSlice, ListSliceDataNetworks(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/slices/{name}/data-networks", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateSlice, CreateSliceDataNetwork(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/slices/{name}/data-networks/{data_network}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadSlice, GetSliceDataNetwork(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/slices/{name}/data-networks/{data_network}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateSlice, UpdateSliceDataNetwork(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/slices/{name}/data-networks/{data_network}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateSlice, DeleteSliceDataNetwork(dbInstance))).ServeHTTP)

	// Operator (Authenticated)
	mux.HandleFunc("GET /api/v1/operator", Authenticate(jwtSecret, dbInstance, Authorize(PermReadOperator, GetOperator(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/operator/tracking", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateOperatorTracking, UpdateOperatorTracking(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/operator/id", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateOperatorID, UpdateOperatorID(dbInstance, cfg.IMSProfiles))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/operator/home-network-keys/{id}/private-key", Authenticate(jwtSecret, dbInstance, Authorize(PermReadHomeNetworkPrivateKey, GetHomeNetworkKeyPrivateKey(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/operator/home-network-keys", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateOperatorHomeNetwork, CreateHomeNetworkKey(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/operator/home-network-keys/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateOperatorHomeNetwork, DeleteHomeNetworkKey(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/operator/code", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateOperatorCode, UpdateOperatorCode(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/operator/nas-security", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateOperatorNASSecurity, UpdateOperatorNASSecurity(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/operator/spn", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateOperatorSPN, UpdateOperatorSPN(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/sms", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetSMSSettings(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/sms", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsSMS, UpdateSMSSettings(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/sms/smscs", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, ListSMSCs(dbInstance, cfg.Diameter))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/upfs", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, ListUPFs(cfg.UPFs, dbInstance, cfg.InviteUPF != nil, cfg.UPFAdmission != nil))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/integrations/upfs", Authenticate(jwtSecret, dbInstance, Authorize(PermInviteUPF, InviteUPF(cfg.InviteUPF))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/integrations/upfs/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermInviteUPF, RevokeUPF(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/upfs/{name}/admission", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsUPFs, SetUPFAdmission(cfg.UPFAdmission))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/sms/smscs/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetSMSC(dbInstance, cfg.Diameter))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/integrations/sms/smscs", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsSMS, CreateSMSC(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/sms/smscs/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsSMS, UpdateSMSC(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/integrations/sms/smscs/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsSMS, DeleteSMSC(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/ims", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetIMSSettings(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/ims", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, UpdateIMSSettings(dbInstance, cfg.IMSProfiles))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/ims/allowed-peers", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, ListAllowedIMSPeers(dbInstance, cfg.Diameter))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/ims/allowed-peers/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetAllowedIMSPeer(dbInstance, cfg.Diameter))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/integrations/ims/allowed-peers", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, CreateAllowedIMSPeer(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/ims/allowed-peers/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, UpdateAllowedIMSPeer(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/integrations/ims/allowed-peers/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, DeleteAllowedIMSPeer(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/ims/application-servers", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, ListIMSApplicationServers(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/ims/application-servers/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetIMSApplicationServer(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/integrations/ims/application-servers", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, CreateIMSApplicationServer(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/ims/application-servers/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, UpdateIMSApplicationServer(dbInstance, cfg.IMSProfiles))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/integrations/ims/application-servers/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, DeleteIMSApplicationServer(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/ims/service-profiles", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, ListIMSServiceProfiles(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/ims/service-profiles/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetIMSServiceProfile(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/integrations/ims/service-profiles", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, CreateIMSServiceProfile(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/ims/service-profiles/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, UpdateIMSServiceProfile(dbInstance, cfg.IMSProfiles))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/integrations/ims/service-profiles/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsIMS, DeleteIMSServiceProfile(dbInstance))).ServeHTTP)

	mux.HandleFunc("GET /api/v1/integrations/roaming/partners", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, ListRoamingPartners(dbInstance, cfg.SEPP))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/integrations/roaming/partners", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, CreateRoamingPartner(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/roaming/partners/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetRoamingPartner(dbInstance, cfg.SEPP))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/integrations/roaming/partners/{id}/handshake", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, RehandshakeRoamingPartner(dbInstance, cfg.SEPP))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/roaming/partners/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, UpdateRoamingPartner(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/integrations/roaming/partners/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, DeleteRoamingPartner(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/roaming/diameter-peers", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, ListRoamingDiameterPeers(dbInstance, cfg.Diameter))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/integrations/roaming/diameter-peers", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, CreateRoamingDiameterPeer(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/roaming/diameter-peers/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetRoamingDiameterPeer(dbInstance, cfg.Diameter))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/roaming/diameter-peers/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, UpdateRoamingDiameterPeer(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/integrations/roaming/diameter-peers/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, DeleteRoamingDiameterPeer(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/integrations/roaming/sepp", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetSEPPStatus(dbInstance, cfg.SEPP))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/integrations/roaming/sepp/nodes/{seppID}/certificate", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, ImportSEPPCertificate(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/integrations/roaming/sepp/nodes/{seppID}/certificate", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, DeleteSEPPCertificate(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/integrations/roaming/sepp/ca/regenerate", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateIntegrationsRoaming, RegenerateSEPPCA(dbInstance))).ServeHTTP)

	// Data Networks (Authenticated)
	mux.HandleFunc("GET /api/v1/networking/data-networks", Authenticate(jwtSecret, dbInstance, Authorize(PermListDataNetworks, ListDataNetworks(dbInstance, sessions))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/networking/data-networks", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateDataNetwork, CreateDataNetwork(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/networking/data-networks/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateDataNetwork, UpdateDataNetwork(dbInstance, cfg.IMSProfiles))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/networking/data-networks/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadDataNetwork, GetDataNetwork(dbInstance, sessions))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/networking/data-networks/{name}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteDataNetwork, DeleteDataNetwork(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/networking/data-networks/{name}/ipv4-allocations", Authenticate(jwtSecret, dbInstance, Authorize(PermReadDataNetwork, ListIPv4Allocations(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/networking/data-networks/{name}/ipv6-allocations", Authenticate(jwtSecret, dbInstance, Authorize(PermReadDataNetwork, ListIPv6Allocations(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/networking/data-networks/{name}/static-ips", Authenticate(jwtSecret, dbInstance, Authorize(PermListDataNetworkStaticIPs, ListDataNetworkStaticIps(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/networking/data-networks/{name}/static-ips", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateDataNetworkStaticIP, CreateDataNetworkStaticIp(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/networking/data-networks/{name}/static-ips/{imsi}/{ip_version}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateDataNetworkStaticIP, UpdateDataNetworkStaticIp(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/networking/data-networks/{name}/static-ips/{imsi}/{ip_version}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteDataNetworkStaticIP, DeleteDataNetworkStaticIp(dbInstance))).ServeHTTP)

	mux.HandleFunc("GET /api/v1/networking/data-networks/{name}/framed-routes", Authenticate(jwtSecret, dbInstance, Authorize(PermListDataNetworkFramedRoutes, ListDataNetworkFramedRoutes(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/networking/data-networks/{name}/framed-routes", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateDataNetworkFramedRoute, CreateDataNetworkFramedRoute(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/networking/data-networks/{name}/framed-routes/{imsi}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateDataNetworkFramedRoute, UpdateDataNetworkFramedRoute(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/networking/data-networks/{name}/framed-routes/{imsi}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteDataNetworkFramedRoute, DeleteDataNetworkFramedRoute(dbInstance))).ServeHTTP)

	// Routes (Authenticated)
	mux.HandleFunc("GET /api/v1/networking/routes", Authenticate(jwtSecret, dbInstance, Authorize(PermListRoutes, ListRoutes(dbInstance, bgpService))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/networking/routes", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateRoute, CreateRoute(dbInstance, reconcileRoutes))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/networking/routes/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadRoute, GetRoute(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/networking/routes/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteRoute, DeleteRoute(dbInstance, reconcileRoutes))).ServeHTTP)

	mux.HandleFunc("GET /api/v1/integrations/diameter", Authenticate(jwtSecret, dbInstance, Authorize(PermReadIntegrations, GetDiameterStatus(dbInstance, appCfg, cfg.Diameter))).ServeHTTP)

	// BGP (Authenticated)
	mux.HandleFunc("GET /api/v1/networking/bgp", Authenticate(jwtSecret, dbInstance, Authorize(PermReadBGP, GetBGPSettings(dbInstance, appCfg))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/networking/bgp", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateBGP, UpdateBGPSettings(dbInstance, bgpService, appCfg))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/networking/bgp/peers", Authenticate(jwtSecret, dbInstance, Authorize(PermReadBGP, ListBGPPeers(dbInstance, bgpService))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/networking/bgp/peers", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateBGP, CreateBGPPeer(dbInstance, bgpService))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/networking/bgp/peers/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadBGP, GetBGPPeer(dbInstance, bgpService))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/networking/bgp/peers/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateBGP, UpdateBGPPeer(dbInstance, bgpService))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/networking/bgp/peers/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateBGP, DeleteBGPPeer(dbInstance, bgpService))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/networking/bgp/advertised-routes", Authenticate(jwtSecret, dbInstance, Authorize(PermReadBGP, GetBGPAdvertisedRoutes(bgpService))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/networking/bgp/learned-routes", Authenticate(jwtSecret, dbInstance, Authorize(PermReadBGP, GetBGPLearnedRoutes(bgpService))).ServeHTTP)

	// Flow Accounting (Authenticated)
	mux.HandleFunc("GET /api/v1/networking/flow-accounting", Authenticate(jwtSecret, dbInstance, Authorize(PermGetFlowAccountingInfo, GetFlowAccountingInfo(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/networking/flow-accounting", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateFlowAccountingInfo, UpdateFlowAccountingInfo(dbInstance))).ServeHTTP)

	// Interfaces (Authenticated)
	mux.HandleFunc("GET /api/v1/networking/interfaces", Authenticate(jwtSecret, dbInstance, Authorize(PermListNetworkInterfaces, ListNetworkInterfaces(dbInstance, appCfg))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/networking/interfaces/n3", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateN3Interface, UpdateN3Interface(dbInstance))).ServeHTTP)

	// Radios (Authenticated)
	mux.HandleFunc("GET /api/v1/ran/radios", Authenticate(jwtSecret, dbInstance, Authorize(PermListRadios, ListRadios(amfInstance, mmeInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/ran/radios/{ref}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadRadio, GetRadio(amfInstance, mmeInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/ran/radios/{ref}", Authenticate(jwtSecret, dbInstance, Authorize(PermForgetRadio, ForgetRadio(amfInstance, mmeInstance))).ServeHTTP)

	// Radio Events (Authenticated)
	mux.HandleFunc("GET /api/v1/ran/events/retention", Authenticate(jwtSecret, dbInstance, Authorize(PermGetRadioEventRetentionPolicy, GetRadioEventRetentionPolicy(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/ran/events/retention", Authenticate(jwtSecret, dbInstance, Authorize(PermSetRadioEventRetentionPolicy, UpdateRadioEventRetentionPolicy(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/ran/events/settings", Authenticate(jwtSecret, dbInstance, Authorize(PermGetRadioEventSettings, GetRadioEventSettings(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/ran/events/settings", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateRadioEventSettings, UpdateRadioEventSettings(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/ran/events", Authenticate(jwtSecret, dbInstance, Authorize(PermListRadioEvents, ListRadioEvents(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/ran/events", Authenticate(jwtSecret, dbInstance, Authorize(PermClearRadioEvents, ClearRadioEvents(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/ran/events/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermGetRadioEvent, GetRadioEvent(dbInstance))).ServeHTTP)

	// Flow Reports (Authenticated)
	mux.HandleFunc("GET /api/v1/flow-reports/retention", Authenticate(jwtSecret, dbInstance, Authorize(PermGetFlowReportsRetentionPolicy, GetFlowReportsRetentionPolicy(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/flow-reports/retention", Authenticate(jwtSecret, dbInstance, Authorize(PermSetFlowReportsRetentionPolicy, UpdateFlowReportsRetentionPolicy(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/flow-reports/stats", Authenticate(jwtSecret, dbInstance, Authorize(PermListFlowReports, GetFlowReportStats(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/flow-reports", Authenticate(jwtSecret, dbInstance, Authorize(PermListFlowReports, ListFlowReports(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/flow-reports", Authenticate(jwtSecret, dbInstance, Authorize(PermClearFlowReports, ClearFlowReports(dbInstance))).ServeHTTP)

	// Backup and Restore (Authenticated)
	mux.HandleFunc("POST /api/v1/backup", Authenticate(jwtSecret, dbInstance, Authorize(PermBackup, Backup(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/restore", Authenticate(jwtSecret, dbInstance, Authorize(PermRestore, Restore(dbInstance))).ServeHTTP)

	// Support bundle generation (Authenticated)
	mux.HandleFunc("POST /api/v1/support-bundle", Authenticate(jwtSecret, dbInstance, Authorize(PermSupportBundle, SupportBundle(dbInstance))).ServeHTTP)

	// Audit Logs (Authenticated)
	mux.HandleFunc("GET /api/v1/logs/audit/retention", Authenticate(jwtSecret, dbInstance, Authorize(PermGetAuditLogRetentionPolicy, GetAuditLogRetentionPolicy(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/logs/audit/retention", Authenticate(jwtSecret, dbInstance, Authorize(PermSetAuditLogRetentionPolicy, UpdateAuditLogRetentionPolicy(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/v1/logs/audit", Authenticate(jwtSecret, dbInstance, Authorize(PermListAuditLogs, ListAuditLogs(dbInstance))).ServeHTTP)

	mux.HandleFunc("POST /api/beta/location", Authenticate(jwtSecret, dbInstance, Authorize(PermReadLocation, GetSubscriberLocation(lmfInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/beta/location/deferred-requests", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateDeferredLocation, CreateDeferredLocationRequest(lmfInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/beta/location/deferred-requests", Authenticate(jwtSecret, dbInstance, Authorize(PermReadDeferredLocation, ListDeferredLocationRequests(lmfInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/beta/location/deferred-requests/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadDeferredLocation, GetDeferredLocationRequest(lmfInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/beta/location/deferred-requests/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteDeferredLocation, DeleteDeferredLocationRequest(lmfInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/beta/location/deferred-requests/{id}/reports", Authenticate(jwtSecret, dbInstance, Authorize(PermReadDeferredLocation, ListLocationReports(lmfInstance))).ServeHTTP)

	// Cell positions - provisioned antenna coordinates for Cell-ID / E-CID
	mux.HandleFunc("GET /api/beta/cell-positions", Authenticate(jwtSecret, dbInstance, Authorize(PermListCellPositions, ListCellPositions(dbInstance))).ServeHTTP)
	mux.HandleFunc("GET /api/beta/cell-positions/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermReadCellPosition, GetCellPosition(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/beta/cell-positions", Authenticate(jwtSecret, dbInstance, Authorize(PermCreateCellPosition, CreateCellPosition(dbInstance))).ServeHTTP)
	mux.HandleFunc("PUT /api/beta/cell-positions/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermUpdateCellPosition, UpdateCellPosition(dbInstance))).ServeHTTP)
	mux.HandleFunc("DELETE /api/beta/cell-positions/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermDeleteCellPosition, DeleteCellPosition(dbInstance))).ServeHTTP)

	// Cluster (Authenticated; admin only except the health read)
	mux.HandleFunc("GET /api/v1/cluster/members", Authenticate(jwtSecret, dbInstance, Authorize(PermManageCluster, ListClusterMembers(dbInstance, cfg.Encryption))).ServeHTTP)
	mux.HandleFunc("DELETE /api/v1/cluster/members/{id}", Authenticate(jwtSecret, dbInstance, Authorize(PermManageCluster, LeaderOnly(dbInstance, RemoveClusterMember(dbInstance)))).ServeHTTP)
	mux.HandleFunc("PUT /api/v1/cluster/members/{id}/display-name", Authenticate(jwtSecret, dbInstance, Authorize(PermManageCluster, SetClusterMemberDisplayName(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/cluster/members/{id}/promote", Authenticate(jwtSecret, dbInstance, Authorize(PermManageCluster, LeaderOnly(dbInstance, PromoteClusterMember(dbInstance)))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/cluster/members/{id}/drain", Authenticate(jwtSecret, dbInstance, Authorize(PermManageCluster, DrainClusterMember(dbInstance))).ServeHTTP)
	mux.HandleFunc("POST /api/v1/cluster/members/{id}/resume", Authenticate(jwtSecret, dbInstance, Authorize(PermManageCluster, ResumeClusterMember(dbInstance))).ServeHTTP)

	mux.HandleFunc("POST /api/v1/encryption/rotate", Authenticate(jwtSecret, dbInstance, Authorize(PermManageEncryption, RequireLogin(LeaderOnly(dbInstance, RotateEncryptionKeys(cfg.Encryption))))).ServeHTTP)

	mux.HandleFunc("GET /api/v1/cluster/autopilot", Authenticate(jwtSecret, dbInstance, Authorize(PermManageCluster, GetAutopilotState(dbInstance))).ServeHTTP)

	mux.HandleFunc("GET /api/v1/cluster/health", Authenticate(jwtSecret, dbInstance, Authorize(PermReadClusterHealth, GetClusterHealth(dbInstance))).ServeHTTP)

	mux.HandleFunc("POST /api/v1/cluster/join", ClusterJoin().ServeHTTP)
	mux.HandleFunc("GET /api/v1/cluster/join", GetClusterJoinStatus().ServeHTTP)

	// PKI admin endpoints. Handlers resolve the issuer service at
	// request time (set by runtime after first-leader bootstrap), so
	// these routes can be registered before the issuer is ready.
	mux.HandleFunc("POST /api/v1/cluster/pki/join-tokens", Authenticate(jwtSecret, dbInstance, Authorize(PermManageCluster, pkiAdminEndpoint(func(svc *pkiissuer.Service) http.Handler {
		return PKIMintJoinToken(svc)
	}))).ServeHTTP)

	// Fallback to UI
	frontendHandler, err := newFrontendFileServer(embedFS)
	if err != nil {
		logger.APILog.Fatal("Failed to create frontend file server", zap.Error(err))
		return nil
	}

	mux.Handle("/", frontendHandler)

	if registerExtraRoutes != nil {
		registerExtraRoutes(mux)
	}

	var handler http.Handler = mux

	handler = MaxBodySizeMiddleware(handler)
	handler = SecurityHeadersMiddleware(secureCookie, handler)
	handler = MetricsMiddleware(handler)

	if appCfg.Telemetry.Enabled {
		handler = PublicTracingMiddleware("ella-core/api", handler)
	}

	return handler
}

// DiscoveryHandlerConfig holds the dependencies for the discovery-phase
// HTTP handler that runs before cluster formation.
type DiscoveryHandlerConfig struct {
	Context     context.Context
	DB          *db.Database
	Config      config.Config
	FrontendFS  fs.FS
	APIUpgraded <-chan struct{}
	Encryption  EncryptionNode
}

// NewDiscoveryHandler returns an HTTP handler serving only the routes
// needed for cluster discovery: status, cluster membership, metrics,
// and the OpenAPI spec. It requires no JWT secret or NF instances.
func NewDiscoveryHandler(cfg DiscoveryHandlerConfig) http.Handler {
	dbInstance := cfg.DB
	appCfg := cfg.Config
	secureCookie := appCfg.Interfaces.API.TLS.Cert != "" && appCfg.Interfaces.API.TLS.Key != ""

	mux := http.NewServeMux()

	ready := &atomic.Bool{}

	// The datapath is not attached during discovery, so the mode is absent.
	mux.HandleFunc("GET /api/v1/status", GetStatus(dbInstance, ready, nil, appCfg.Encryption.Key.Type).ServeHTTP)
	mux.HandleFunc("GET /api/v1/livez", Livez().ServeHTTP)
	mux.HandleFunc("GET /api/v1/readyz", Readyz(cfg.Context, dbInstance, true, cfg.Encryption).ServeHTTP)
	mux.HandleFunc("GET /api/v1/metrics", GetMetrics().ServeHTTP)
	mux.HandleFunc("GET /api/v1/openapi.yaml", OpenAPISpec().ServeHTTP)

	mux.HandleFunc("POST /api/v1/cluster/join", ClusterJoin().ServeHTTP)
	mux.HandleFunc("GET /api/v1/cluster/join", GetClusterJoinStatus().ServeHTTP)

	mux.HandleFunc("POST /api/v1/init", Initialize(dbInstance, NewJWTSecret(nil), secureCookie, bcrypt.DefaultCost, cfg.APIUpgraded).ServeHTTP)

	// POST /api/v1/cluster/members is not served during discovery; in mTLS
	// mode, join requests arrive on the cluster port (wired in a later step).

	// Catch-all: anything not wired in this phase responds 503 with a
	// Retry-After hint, so clients hitting a node mid-startup back off
	// instead of misreading 404 as a permanent route error.
	mux.HandleFunc("/api/", phaseAFallback)

	if cfg.FrontendFS != nil {
		frontendHandler, err := newFrontendFileServer(cfg.FrontendFS)
		if err != nil {
			logger.APILog.Fatal("Failed to create frontend file server", zap.Error(err))
			return nil
		}

		mux.Handle("/", frontendHandler)
	} else {
		mux.HandleFunc("/", phaseAFallback)
	}

	var handler http.Handler = mux

	handler = MaxBodySizeMiddleware(handler)
	handler = SecurityHeadersMiddleware(secureCookie, handler)
	handler = MetricsMiddleware(handler)

	if appCfg.Telemetry.Enabled {
		handler = PublicTracingMiddleware("ella-core/api", handler)
	}

	return handler
}

// phaseAFallback handles every path the discovery mux does not serve.
// 503 + Retry-After lets clients (operator dashboards, integration
// tests, monitoring) back off across the brief Phase A → Phase B
// window without misreading the gap as a permanent 404.
func phaseAFallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "1")
	writeError(r.Context(), w, http.StatusServiceUnavailable,
		"API server starting; retry after cluster initialization", nil, logger.APILog)
}

func registerAuthenticatedPprof(root *http.ServeMux, jwtSecret *JWTSecret, dbInstance *db.Database) {
	pp := http.NewServeMux()

	pp.HandleFunc("/api/v1/pprof/", pprof.Index)
	pp.HandleFunc("/api/v1/pprof/cmdline", pprof.Cmdline)
	pp.HandleFunc("/api/v1/pprof/profile", pprof.Profile)
	pp.HandleFunc("/api/v1/pprof/symbol", pprof.Symbol)
	pp.HandleFunc("/api/v1/pprof/trace", pprof.Trace)

	pp.Handle("/api/v1/pprof/allocs", pprof.Handler("allocs"))
	pp.Handle("/api/v1/pprof/block", pprof.Handler("block"))
	pp.Handle("/api/v1/pprof/goroutine", pprof.Handler("goroutine"))
	pp.Handle("/api/v1/pprof/heap", pprof.Handler("heap"))
	pp.Handle("/api/v1/pprof/mutex", pprof.Handler("mutex"))
	pp.Handle("/api/v1/pprof/threadcreate", pprof.Handler("threadcreate"))

	root.Handle("/api/v1/pprof/", Authenticate(jwtSecret, dbInstance, Authorize(PermPprof, pp)))
}
