// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"errors"
	"net/http"

	"github.com/ellanetworks/core/internal/logger"
)

type RoleID int

const (
	RoleAdmin          RoleID = 1
	RoleReadOnly       RoleID = 2
	RoleNetworkManager RoleID = 3
)

var PermissionsByRole = map[RoleID][]string{
	RoleAdmin: {"*"},

	RoleReadOnly: {
		PermReadMyUser, PermUpdateMyUserPassword,
		PermListMyAPITokens, PermCreateMyAPIToken, PermDeleteMyAPIToken,
		PermReadOperator,
		PermListSubscribers, PermReadSubscriber,
		PermListDataNetworks, PermReadDataNetwork, PermListDataNetworkStaticIPs, PermListDataNetworkFramedRoutes,
		PermListPolicies, PermReadPolicy,
		PermListProfiles, PermReadProfile,
		PermListSlices, PermReadSlice,
		PermListRoutes, PermReadRoute,
		PermListRadios, PermReadRadio,
		PermReadBGP,
		PermReadIntegrations,
		PermGetFlowAccountingInfo,
		PermGetSubscriberUsageRetentionPolicy, PermGetSubscriberUsage,
		PermListRadioEvents, PermGetRadioEventRetentionPolicy, PermGetRadioEventSettings,
		PermGetFlowReportsRetentionPolicy, PermListFlowReports,
		PermListNetworkRules, PermReadNetworkRule,
		PermReadLocation,
		PermReadDeferredLocation,
		PermListCellPositions, PermReadCellPosition,
		PermListWarnings, PermReadWarning,
		PermReadClusterHealth,
	},

	RoleNetworkManager: {
		PermReadUser, PermReadMyUser, PermUpdateMyUserPassword,
		PermListMyAPITokens, PermCreateMyAPIToken, PermDeleteMyAPIToken,
		PermReadOperator, PermUpdateOperatorTracking, PermUpdateOperatorNASSecurity, PermUpdateOperatorHomeNetwork, PermReadHomeNetworkPrivateKey, PermUpdateOperatorSPN,
		PermReadIntegrations, PermUpdateIntegrationsSMS, PermUpdateIntegrationsIMS, PermUpdateIntegrationsRoaming,
		PermListDataNetworks, PermCreateDataNetwork, PermUpdateDataNetwork, PermReadDataNetwork, PermDeleteDataNetwork,
		PermListDataNetworkStaticIPs, PermCreateDataNetworkStaticIP, PermUpdateDataNetworkStaticIP, PermDeleteDataNetworkStaticIP,
		PermListDataNetworkFramedRoutes, PermCreateDataNetworkFramedRoute, PermUpdateDataNetworkFramedRoute, PermDeleteDataNetworkFramedRoute,
		PermListSubscribers, PermCreateSubscriber, PermUpdateSubscriber, PermReadSubscriber, PermDeleteSubscriber, PermReadSubscriberCredentials,
		PermListPolicies, PermCreatePolicy, PermUpdatePolicy, PermReadPolicy, PermDeletePolicy,
		PermListProfiles, PermCreateProfile, PermUpdateProfile, PermReadProfile, PermDeleteProfile,
		PermListSlices, PermCreateSlice, PermUpdateSlice, PermReadSlice, PermDeleteSlice,
		PermListRoutes, PermCreateRoute, PermReadRoute, PermDeleteRoute,
		PermListRadios, PermReadRadio,
		PermReadBGP, PermUpdateBGP,
		PermGetFlowAccountingInfo, PermUpdateFlowAccountingInfo,
		PermListRadioEvents, PermGetRadioEventRetentionPolicy, PermSetRadioEventRetentionPolicy, PermClearRadioEvents, PermGetRadioEvent,
		PermGetRadioEventSettings, PermUpdateRadioEventSettings,
		PermGetFlowReportsRetentionPolicy, PermSetFlowReportsRetentionPolicy, PermListFlowReports, PermClearFlowReports,
		PermSupportBundle,
		PermCreateNetworkRule, PermListNetworkRules, PermReadNetworkRule, PermUpdateNetworkRule, PermDeleteNetworkRule,
		PermReadLocation,
		PermReadDeferredLocation, PermCreateDeferredLocation, PermDeleteDeferredLocation,
		PermListCellPositions, PermReadCellPosition, PermCreateCellPosition, PermUpdateCellPosition, PermDeleteCellPosition,
		PermListWarnings, PermReadWarning, PermCreateWarning, PermCancelWarning,
		PermReadClusterHealth,
	},
}

const (
	// Pprof permission
	PermPprof = "pprof"

	// User permissions
	PermListUsers            = "user:list"
	PermCreateUser           = "user:create"
	PermUpdateUser           = "user:update"
	PermUpdateUserPassword   = "user:update_password"
	PermReadUser             = "user:read"
	PermDeleteUser           = "user:delete"
	PermReadMyUser           = "user:read_my_user"
	PermUpdateMyUserPassword = "user:update_my_user_password" // #nosec: G101
	PermListMyAPITokens      = "user:list_my_api_tokens"      // #nosec: G101
	PermCreateMyAPIToken     = "user:create_my_api_token"
	PermDeleteMyAPIToken     = "user:delete_my_api_token"
	PermListUserAPITokens    = "user:list_user_api_tokens" // #nosec: G101
	PermCreateUserAPIToken   = "user:create_user_api_token"
	PermDeleteUserAPIToken   = "user:delete_user_api_token"

	// Data Network permissions
	PermListDataNetworks  = "data_network:list"
	PermCreateDataNetwork = "data_network:create"
	PermUpdateDataNetwork = "data_network:update"
	PermReadDataNetwork   = "data_network:read"
	PermDeleteDataNetwork = "data_network:delete"

	// Static IP permissions (data network sub-resource)
	PermListDataNetworkStaticIPs  = "data_network:list_static_ips"
	PermCreateDataNetworkStaticIP = "data_network:create_static_ip"
	PermUpdateDataNetworkStaticIP = "data_network:update_static_ip"
	PermDeleteDataNetworkStaticIP = "data_network:delete_static_ip"

	// Framed route permissions (data network sub-resource)
	PermListDataNetworkFramedRoutes  = "data_network:list_framed_routes"
	PermCreateDataNetworkFramedRoute = "data_network:create_framed_route"
	PermUpdateDataNetworkFramedRoute = "data_network:update_framed_route"
	PermDeleteDataNetworkFramedRoute = "data_network:delete_framed_route"

	// Operator permissions
	PermReadOperator              = "operator:read"
	PermUpdateOperatorTracking    = "operator:update_tracking"
	PermUpdateOperatorID          = "operator:update_id"
	PermUpdateOperatorCode        = "operator:update_code"
	PermUpdateOperatorHomeNetwork = "operator:update_home_network"
	PermReadHomeNetworkPrivateKey = "operator:read_home_network_private_key"
	PermUpdateOperatorNASSecurity = "operator:update_nas_security"
	PermUpdateOperatorSPN         = "operator:update_spn"

	PermReadIntegrations          = "integrations:read"
	PermUpdateIntegrationsSMS     = "integrations:update_sms"
	PermUpdateIntegrationsIMS     = "integrations:update_ims"
	PermUpdateIntegrationsRoaming = "integrations:update_roaming"

	// Subscriber permissions
	PermListSubscribers           = "subscriber:list"
	PermCreateSubscriber          = "subscriber:create"
	PermUpdateSubscriber          = "subscriber:update"
	PermReadSubscriber            = "subscriber:read"
	PermDeleteSubscriber          = "subscriber:delete"
	PermReadSubscriberCredentials = "subscriber:read_credentials"

	// Subscriber Usage permissions
	PermGetSubscriberUsageRetentionPolicy = "subscriber_usage:get_retention"
	PermSetSubscriberUsageRetentionPolicy = "subscriber_usage:set_retention"
	PermClearSubscriberUsage              = "subscriber_usage:clear"
	PermGetSubscriberUsage                = "subscriber_usage:get"

	// Policy permissions
	PermListPolicies = "policy:list"
	PermCreatePolicy = "policy:create"
	PermUpdatePolicy = "policy:update"
	PermReadPolicy   = "policy:read"
	PermDeletePolicy = "policy:delete"

	// Profile permissions
	PermListProfiles  = "profile:list"
	PermCreateProfile = "profile:create"
	PermUpdateProfile = "profile:update"
	PermReadProfile   = "profile:read"
	PermDeleteProfile = "profile:delete"

	// Slice permissions
	PermListSlices  = "slice:list"
	PermCreateSlice = "slice:create"
	PermUpdateSlice = "slice:update"
	PermReadSlice   = "slice:read"
	PermDeleteSlice = "slice:delete"

	// Route permissions
	PermListRoutes  = "route:list"
	PermCreateRoute = "route:create"
	PermReadRoute   = "route:read"
	PermDeleteRoute = "route:delete"

	// BGP permissions
	PermReadBGP   = "bgp:read"
	PermUpdateBGP = "bgp:update"

	// Flow Accounting permissions
	PermGetFlowAccountingInfo    = "flow_accounting:get"
	PermUpdateFlowAccountingInfo = "flow_accounting:update"

	// Interface permissions
	PermListNetworkInterfaces = "network_interface:list"
	PermUpdateN3Interface     = "network_interface:update_n3"

	// Radio permissions
	PermListRadios  = "radio:list"
	PermReadRadio   = "radio:read"
	PermForgetRadio = "radio:forget"

	// Radio event permissions
	PermGetRadioEventRetentionPolicy = "radio_events:get_retention"
	PermSetRadioEventRetentionPolicy = "radio_events:set_retention"
	PermListRadioEvents              = "radio_events:list"
	PermClearRadioEvents             = "radio_events:clear"
	PermGetRadioEvent                = "radio_events:get"
	PermGetRadioEventSettings        = "radio_events:get_settings"
	PermUpdateRadioEventSettings     = "radio_events:update_settings"

	// Backup and Restore permissions
	PermBackup        = "backup:create"
	PermRestore       = "backup:restore"
	PermSupportBundle = "support_bundle:generate"

	// Auth permissions
	PermRotateSecret = "auth:rotate_secret" // #nosec: G101

	PermReadOIDC           = "oidc:read"
	PermUpdateOIDC         = "oidc:update"
	PermDeleteUserPassword = "user:delete_password" // #nosec: G101
	PermUnlinkUser         = "user:unlink"

	// Audit Log permissions
	PermGetAuditLogRetentionPolicy = "audit_logs:get_retention"
	PermSetAuditLogRetentionPolicy = "audit_logs:set_retention"
	PermListAuditLogs              = "audit_logs:list"

	// Flow Reports permissions
	PermGetFlowReportsRetentionPolicy = "flow_reports:get_retention"
	PermSetFlowReportsRetentionPolicy = "flow_reports:set_retention"
	PermListFlowReports               = "flow_reports:list"
	PermClearFlowReports              = "flow_reports:clear"

	// Network Rule permissions
	PermCreateNetworkRule = "network_rule:create"
	PermListNetworkRules  = "network_rule:list"
	PermReadNetworkRule   = "network_rule:read"
	PermUpdateNetworkRule = "network_rule:update"
	PermDeleteNetworkRule = "network_rule:delete"

	// Cluster permissions
	PermManageCluster     = "cluster:manage"
	PermReadClusterHealth = "cluster:read_health"

	PermManageEncryption = "encryption:manage"

	// Location permissions
	PermReadLocation = "location:read"

	PermReadDeferredLocation   = "location:deferred:read"
	PermCreateDeferredLocation = "location:deferred:create"
	PermDeleteDeferredLocation = "location:deferred:delete"

	// Cell position permissions
	PermListCellPositions  = "cell_position:list"
	PermReadCellPosition   = "cell_position:read"
	PermCreateCellPosition = "cell_position:create"
	PermUpdateCellPosition = "cell_position:update"
	PermDeleteCellPosition = "cell_position:delete"

	PermListWarnings  = "warning:list"
	PermReadWarning   = "warning:read"
	PermCreateWarning = "warning:create"
	PermCancelWarning = "warning:cancel"
)

func roleHasPermission(roleID RoleID, permission string) bool {
	for _, p := range PermissionsByRole[roleID] {
		if p == permission || p == "*" {
			return true
		}
	}

	return false
}

func Authorize(permission string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		roleID, ok := r.Context().Value(contextKeyRoleID).(RoleID)
		if !ok {
			writeError(r.Context(), w, http.StatusForbidden, "Forbidden", errors.New("missing role"), logger.APILog)
			return
		}

		if !roleHasPermission(roleID, permission) {
			writeError(r.Context(), w, http.StatusForbidden, "Forbidden", errors.New("permission denied"), logger.APILog)
			return
		}

		next.ServeHTTP(w, r)
	})
}
