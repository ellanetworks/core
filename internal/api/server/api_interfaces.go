// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/ellanetworks/core/internal/config"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"go.uber.org/zap"
)

type N2Interface struct {
	Addresses []string `json:"addresses"`
	NGAPPort  int      `json:"ngap_port"`
	S1APPort  int      `json:"s1ap_port"`
	Interface string   `json:"interface,omitempty"`
}

type N3Interface struct {
	Name            string   `json:"name"`
	Addresses       []string `json:"addresses"`
	ExternalAddress string   `json:"external_address"`
	Vlan            *Vlan    `json:"vlan,omitempty"`
}

type Vlan struct {
	MasterInterface string `json:"master_interface"`
	VlanId          int    `json:"vlan_id"`
}

type N6Interface struct {
	Name      string   `json:"name"`
	Addresses []string `json:"addresses"`
	Vlan      *Vlan    `json:"vlan,omitempty"`
	VRF       string   `json:"vrf,omitempty"`
}

type NetworkInstanceInterface struct {
	Name string      `json:"name"`
	N6   N6Interface `json:"n6"`
}

type APIInterface struct {
	Addresses []string `json:"addresses"`
	Port      int      `json:"port"`
}

type DiameterInterface struct {
	Addresses []string `json:"addresses"`
	Port      int      `json:"port"`
	Interface string   `json:"interface,omitempty"`
}

type N32Interface struct {
	Addresses []string `json:"addresses"`
	Port      int      `json:"port"`
	Interface string   `json:"interface,omitempty"`
}

type NetworkInterfaces struct {
	N2               N2Interface                `json:"n2"`
	N3               N3Interface                `json:"n3"`
	N6               N6Interface                `json:"n6"`
	NetworkInstances []NetworkInstanceInterface `json:"network_instances"`
	API              APIInterface               `json:"api"`
	Diameter         *DiameterInterface         `json:"diameter,omitempty"`
	N32              *N32Interface              `json:"n32,omitempty"`
}

type UpdateN3SettingsParams struct {
	ExternalAddress string `json:"external_address"`
}

const (
	UpdateN3SettingsAction = "update_n3_settings"
)

func ListNetworkInterfaces(dbInstance *db.Database, cfg config.Config) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n3Settings, err := dbInstance.GetN3Settings(r.Context())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get N3 settings", err, logger.APILog)
			return
		}

		var apiAddresses []string

		if cfg.Interfaces.API.Name != "" {
			ips, err := config.GetInterfaceIPs(cfg.Interfaces.API.Name)
			if err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get API interface IPs", err, logger.APILog)
				return
			}

			apiAddresses = ips
		} else if cfg.Interfaces.API.Address != "" {
			apiAddresses = []string{cfg.Interfaces.API.Address}
		}

		var n2Addresses []string

		if cfg.Interfaces.N2.Name != "" {
			ips, err := config.GetInterfaceIPs(cfg.Interfaces.N2.Name)
			if err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get N2 interface IPs", err, logger.APILog)
				return
			}

			n2Addresses = ips
		} else if cfg.Interfaces.N2.Address != "" {
			n2Addresses = []string{cfg.Interfaces.N2.Address}
		}

		var n3Addresses []string

		if cfg.Interfaces.N3.Name != "" {
			ips, err := config.GetInterfaceIPs(cfg.Interfaces.N3.Name)
			if err != nil {
				writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get N3 interface IPs", err, logger.APILog)
				return
			}

			n3Addresses = ips
		} else if cfg.Interfaces.N3.Address != "" {
			n3Addresses = []string{cfg.Interfaces.N3.Address}
		}

		var n6Addresses []string

		if cfg.Interfaces.N6.Name != "" {
			ips, err := config.GetInterfaceIPs(cfg.Interfaces.N6.Name)
			if err != nil {
				logger.APILog.Warn("Failed to get N6 interface IPs; returning empty list", zap.Error(err), zap.String("interface", cfg.Interfaces.N6.Name))
			} else {
				n6Addresses = ips
			}
		}

		resp := &NetworkInterfaces{
			N2: N2Interface{
				Addresses: n2Addresses,
				NGAPPort:  cfg.Interfaces.N2.NGAPPort,
				S1APPort:  cfg.Interfaces.N2.S1APPort,
				Interface: cfg.Interfaces.N2.Name,
			},
			N3: N3Interface{
				Name:            cfg.Interfaces.N3.Name,
				Addresses:       n3Addresses,
				ExternalAddress: n3Settings.ExternalAddress,
			},
			N6: N6Interface{
				Name:      cfg.Interfaces.N6.Name,
				Addresses: n6Addresses,
			},
			API: APIInterface{
				Addresses: apiAddresses,
				Port:      cfg.Interfaces.API.Port,
			},
		}

		if cfg.Interfaces.Diameter.Enabled {
			diameterAddresses := []string{cfg.Interfaces.Diameter.Address}

			if cfg.Interfaces.Diameter.Name != "" {
				ips, err := config.GetInterfaceIPs(cfg.Interfaces.Diameter.Name)
				if err != nil {
					writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get Diameter interface IPs", err, logger.APILog)
					return
				}

				diameterAddresses = ips
			}

			resp.Diameter = &DiameterInterface{
				Addresses: diameterAddresses,
				Port:      cfg.Interfaces.Diameter.Port,
				Interface: cfg.Interfaces.Diameter.Name,
			}
		}

		if cfg.Interfaces.N32.Enabled {
			n32Addresses := []string{cfg.Interfaces.N32.Address}

			if cfg.Interfaces.N32.Name != "" {
				ips, err := config.GetInterfaceIPs(cfg.Interfaces.N32.Name)
				if err != nil {
					writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get N32 interface IPs", err, logger.APILog)
					return
				}

				n32Addresses = ips
			}

			resp.N32 = &N32Interface{
				Addresses: n32Addresses,
				Port:      cfg.Interfaces.N32.Port,
				Interface: cfg.Interfaces.N32.Name,
			}
		}

		if cfg.Interfaces.N3.VlanConfig != nil {
			resp.N3.Vlan = &Vlan{
				MasterInterface: cfg.Interfaces.N3.VlanConfig.MasterInterface,
				VlanId:          cfg.Interfaces.N3.VlanConfig.VlanId,
			}
		}

		if cfg.Interfaces.N6.VlanConfig != nil {
			resp.N6.Vlan = &Vlan{
				MasterInterface: cfg.Interfaces.N6.VlanConfig.MasterInterface,
				VlanId:          cfg.Interfaces.N6.VlanConfig.VlanId,
			}
		}

		resp.N6.VRF = interfaceVRF(cfg.Interfaces.N6.Name)
		resp.NetworkInstances = append(resp.NetworkInstances, NetworkInstanceInterface{Name: models.DefaultNetworkInstanceName, N6: resp.N6})

		for _, ni := range cfg.Interfaces.NetworkInstances {
			resp.NetworkInstances = append(resp.NetworkInstances, NetworkInstanceInterface{Name: ni.Name, N6: n6InterfaceResponse(ni.N6)})
		}

		writeResponse(r.Context(), w, resp, http.StatusOK, logger.APILog)
	})
}

func n6InterfaceResponse(iface config.N6Interface) N6Interface {
	out := N6Interface{Name: iface.Name, VRF: interfaceVRF(iface.Name)}

	if ips, err := config.GetInterfaceIPs(iface.Name); err == nil {
		out.Addresses = ips
	}

	if iface.VlanConfig != nil {
		out.Vlan = &Vlan{MasterInterface: iface.VlanConfig.MasterInterface, VlanId: iface.VlanConfig.VlanId}
	}

	return out
}

func interfaceVRF(name string) string {
	vrf, err := config.VRFDeviceForInterfaceFunc(name)
	if err != nil {
		return ""
	}

	return vrf
}

func UpdateN3Interface(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		emailAny := r.Context().Value(contextKeyEmail)

		email, ok := emailAny.(string)
		if !ok {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get email", nil, logger.APILog)
			return
		}

		var params UpdateN3SettingsParams
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid request data", err, logger.APILog)
			return
		}

		if params.ExternalAddress != "" {
			if _, _, err := models.ParseN3ExternalAddress(params.ExternalAddress); err != nil {
				writeError(r.Context(), w, http.StatusBadRequest, "Invalid external address. Must be an IPv4 address, an IPv6 address, or an IPv4 and an IPv6 address separated by a comma", err, logger.APILog)
				return
			}
		}

		if err := dbInstance.UpdateN3Settings(r.Context(), params.ExternalAddress); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to update N3 settings", err, logger.APILog)
			return
		}

		writeResponse(r.Context(), w, SuccessResponse{Message: "N3 interface updated"}, http.StatusOK, logger.APILog)

		logger.LogAuditEvent(
			r.Context(),
			UpdateN3SettingsAction,
			email,
			getClientIP(r),
			fmt.Sprintf("N3 settings updated: external_address=%q", params.ExternalAddress),
		)
	})
}
