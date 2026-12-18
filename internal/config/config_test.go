// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package config_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ellanetworks/core/internal/config"
)

const (
	InterfaceName = "enp3s0"
)

func TestValidConfigSuccess(t *testing.T) {
	testcases := []struct {
		name    string
		n2IP    string
		n3IP    string
		apiIP   string
		apiName string
		file    string
	}{
		{
			name:  "IPv4",
			n2IP:  "1.2.3.4",
			n3IP:  "1.2.3.4",
			apiIP: "1.2.3.4",
			file:  "testdata/valid.yaml",
		},
		{
			name:  "IPv6",
			n2IP:  "fc42:dead:beef:2::1",
			n3IP:  "10.0.0.1",
			apiIP: "fc42:dead:beef::1",
			file:  "testdata/valid_v6.yaml",
		},
		{
			name:    "Interface",
			n2IP:    "",
			n3IP:    "10.0.0.1",
			apiIP:   "",
			apiName: "eth0",
			file:    "testdata/valid_iface.yaml",
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			tempCertFile, err := os.CreateTemp("", "ella_cert_*.pem")
			if err != nil {
				t.Fatalf("Failed to create temp cert file: %s", err)
			}

			defer func() {
				if err := os.Remove(tempCertFile.Name()); err != nil {
					t.Fatalf("Failed to remove temp key file: %v", err)
				}
			}()

			tempKeyFile, err := os.CreateTemp("", "ella_key_*.pem")
			if err != nil {
				t.Fatalf("Failed to create temp key file: %s", err)
			}

			defer func() {
				if err := os.Remove(tempKeyFile.Name()); err != nil {
					t.Fatalf("Failed to remove temp key file: %v", err)
				}
			}()

			if err := os.WriteFile(tempCertFile.Name(), []byte("dummy cert data"), 0o644); err != nil {
				t.Fatalf("Failed to write to temp cert file: %s", err)
			}

			if err := os.WriteFile(tempKeyFile.Name(), []byte("dummy key data"), 0o644); err != nil {
				t.Fatalf("Failed to write to temp key file: %s", err)
			}

			defer func() {
				if err := tempCertFile.Close(); err != nil {
					t.Fatalf("Faile to close temp cert file: %v", err)
				}
			}()

			defer func() {
				if err := tempKeyFile.Close(); err != nil {
					t.Fatalf("Faile to close temp key file: %v", err)
				}
			}()

			config.CheckInterfaceExistsFunc = func(name string) (bool, error) {
				return true, nil
			}

			config.GetInterfaceIPFunc = func(name string, family config.AddressFamily) (string, error) {
				switch name {
				case "enp2s0":
					return tc.n2IP, nil
				case "enp3s0":
					return tc.n3IP, nil
				case "eth0":
					return tc.apiIP, nil
				}

				return tc.n3IP, nil
			}
			config.GetInterfaceNameFunc = func(address string) (string, error) {
				return "eth0", nil
			}
			config.GetVLANConfigForInterfaceFunc = func(name string) (*config.VlanConfig, error) {
				return nil, nil
			}
			config.VRFDeviceForInterfaceFunc = func(name string) (string, error) {
				return "", nil
			}

			originalContent, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatalf("Failed to read config file: %s", err)
			}

			updatedContent := strings.ReplaceAll(string(originalContent), "/etc/ella/cert.pem", tempCertFile.Name())
			updatedContent = strings.ReplaceAll(updatedContent, "/etc/ella/key.pem", tempKeyFile.Name())

			err = os.WriteFile(tc.file, []byte(updatedContent), os.FileMode(0o600))
			if err != nil {
				t.Fatalf("Failed to update config file: %s", err)
			}

			defer func() {
				if err := os.WriteFile(tc.file, originalContent, os.FileMode(0o600)); err != nil {
					t.Fatalf("Failed to close database: %v", err)
				}
			}()

			conf, err := config.Validate(tc.file)
			if err != nil {
				t.Fatalf("Error occurred: %s", err)
			}

			if conf.Interfaces.N2.Address != tc.n2IP {
				t.Fatalf("N2 interface address was not configured correctly, expected %s, got %s", tc.n2IP, conf.Interfaces.N2.Address)
			}

			if conf.Interfaces.N2.NGAPPort != 38412 {
				t.Fatalf("N2 port was not configured correctly")
			}

			if conf.Interfaces.N3.Name != "enp3s0" {
				t.Fatalf("N3 interface was not configured correctly")
			}

			if conf.Interfaces.N3.Address != tc.n3IP {
				t.Fatalf("N3 interface address was not configured correctly")
			}

			if conf.Interfaces.N6.Name != "enp6s0" {
				t.Fatalf("N6 interface was not configured correctly")
			}

			if conf.Interfaces.API.Name != tc.apiName {
				t.Fatalf("API interface name was not configured correctly, expected: %s, got %s", tc.apiName, conf.Interfaces.API.Name)
			}

			if conf.Interfaces.API.Address != tc.apiIP {
				t.Fatalf("API interface was not configured correctly, expected: %s, got %s", tc.apiIP, conf.Interfaces.API.Address)
			}

			if conf.Interfaces.API.Port != 5002 {
				t.Fatalf("API port was not configured correctly")
			}

			if conf.Interfaces.API.TLS.Cert != tempCertFile.Name() {
				t.Fatalf("TLS cert was not configured correctly")
			}

			if conf.Interfaces.API.TLS.Key != tempKeyFile.Name() {
				t.Fatalf("TLS key was not configured correctly")
			}

			if conf.DB.Path != "test" {
				t.Fatalf("Database path was not configured correctly")
			}
		})
	}
}

func TestValidConfigNoTLSSuccess(t *testing.T) {
	config.CheckInterfaceExistsFunc = func(name string) (bool, error) {
		return true, nil
	}

	config.GetInterfaceNameFunc = func(name string) (string, error) {
		return InterfaceName, nil
	}
	config.GetVLANConfigForInterfaceFunc = func(name string) (*config.VlanConfig, error) {
		return nil, nil
	}
	config.VRFDeviceForInterfaceFunc = func(name string) (string, error) { return "", nil }

	confFilePath := "testdata/valid_no_tls.yaml"

	originalContent, err := os.ReadFile(confFilePath)
	if err != nil {
		t.Fatalf("Failed to read config file: %s", err)
	}

	defer func() {
		if err := os.WriteFile(confFilePath, originalContent, os.FileMode(0o600)); err != nil {
			t.Fatalf("Failed to close database: %v", err)
		}
	}()

	conf, err := config.Validate(confFilePath)
	if err != nil {
		t.Fatalf("Error occurred: %s", err)
	}

	if conf.Interfaces.N2.NGAPPort != 38412 {
		t.Fatalf("N2 port was not configured correctly")
	}

	if conf.Interfaces.N2.Address != "0.0.0.0" {
		t.Fatalf("N2 address was not configured correctly")
	}

	if conf.Interfaces.N3.Name != "enp3s0" {
		t.Fatalf("N3 interface was not configured correctly")
	}

	if conf.Interfaces.N3.Address != "33.33.33.3" {
		t.Fatalf("N3 interface address was not configured correctly")
	}

	if conf.Interfaces.N6.Name != "enp6s0" {
		t.Fatalf("N6 interface was not configured correctly")
	}

	if conf.Interfaces.API.Address != "0.0.0.0" {
		t.Fatalf("API interface was not configured correctly")
	}

	if conf.Interfaces.API.Port != 5002 {
		t.Fatalf("API port was not configured correctly")
	}

	if conf.Interfaces.API.TLS.Cert != "" {
		t.Fatalf("TLS cert was not configured correctly")
	}

	if conf.Interfaces.API.TLS.Key != "" {
		t.Fatalf("TLS key was not configured correctly")
	}

	if conf.DB.Path != "test" {
		t.Fatalf("Database path was not configured correctly")
	}
}

func TestN2PortResolution(t *testing.T) {
	config.CheckInterfaceExistsFunc = func(name string) (bool, error) { return true, nil }
	config.GetInterfaceNameFunc = func(name string) (string, error) { return InterfaceName, nil }
	config.GetVLANConfigForInterfaceFunc = func(name string) (*config.VlanConfig, error) { return nil, nil }
	config.VRFDeviceForInterfaceFunc = func(name string) (string, error) { return "", nil }

	const tmpl = `logging:
  system:
    level: "info"
    output: "stdout"
  audit:
    output: "stdout"
db:
  path: "test"
interfaces:
  n2:
%s
  n3:
    address: "33.33.33.3"
  n6:
    name: "enp6s0"
  api:
    address: "0.0.0.0"
    port: 5002
datapath:
  attach-mode: "xdp-native"
`

	cases := []struct {
		name         string
		n2           string
		wantNGAP     int
		wantS1AP     int
		wantErrParts string
	}{
		{"defaults when omitted", "    address: \"0.0.0.0\"", 38412, 36412, ""},
		{"explicit ngap and s1ap", "    address: \"0.0.0.0\"\n    ngap-port: 1111\n    s1ap-port: 2222", 1111, 2222, ""},
		{"deprecated port aliases ngap", "    address: \"0.0.0.0\"\n    port: 9999", 9999, 36412, ""},
		{"port and ngap-port together", "    address: \"0.0.0.0\"\n    port: 9999\n    ngap-port: 8888", 0, 0, "interfaces.n2.port is deprecated"},
		{"colliding ports", "    address: \"0.0.0.0\"\n    ngap-port: 5000\n    s1ap-port: 5000", 0, 0, "must differ"},
		{"out of range", "    address: \"0.0.0.0\"\n    ngap-port: 70000", 0, 0, "between 1 and 65535"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir() + "/config.yaml"
			if err := os.WriteFile(path, []byte(strings.Replace(tmpl, "%s", tc.n2, 1)), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			conf, err := config.Validate(path)
			if tc.wantErrParts != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrParts) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErrParts, err)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if conf.Interfaces.N2.NGAPPort != tc.wantNGAP {
				t.Errorf("NGAP port = %d, want %d", conf.Interfaces.N2.NGAPPort, tc.wantNGAP)
			}

			if conf.Interfaces.N2.S1APPort != tc.wantS1AP {
				t.Errorf("S1AP port = %d, want %d", conf.Interfaces.N2.S1APPort, tc.wantS1AP)
			}
		})
	}
}

func TestDiameterInterface(t *testing.T) {
	config.CheckInterfaceExistsFunc = func(name string) (bool, error) { return true, nil }
	config.GetInterfaceNameFunc = func(name string) (string, error) { return InterfaceName, nil }
	config.GetInterfaceIPFunc = func(name string, family config.AddressFamily) (string, error) { return "10.0.0.10", nil }
	config.GetVLANConfigForInterfaceFunc = func(name string) (*config.VlanConfig, error) { return nil, nil }
	config.VRFDeviceForInterfaceFunc = func(name string) (string, error) { return "", nil }

	const tmpl = `logging:
  system:
    level: "info"
    output: "stdout"
  audit:
    output: "stdout"
db:
  path: "test"
interfaces:
  n2:
    address: "0.0.0.0"
  n3:
    address: "33.33.33.3"
  n6:
    name: "enp6s0"
  api:
    address: "0.0.0.0"
    port: 5002
%s
datapath:
  attach-mode: "xdp-native"
`

	cases := []struct {
		name         string
		diameter     string
		want         config.DiameterInterface
		wantErrParts string
	}{
		{"omitted", "", config.DiameterInterface{}, ""},
		{"address with default port", "  diameter:\n    address: \"10.0.0.10\"", config.DiameterInterface{Enabled: true, Address: "10.0.0.10", Port: 3868}, ""},
		{"name with explicit port", "  diameter:\n    name: \"ens5\"\n    port: 3869", config.DiameterInterface{Enabled: true, Name: "ens5", Port: 3869}, ""},
		{"name and address", "  diameter:\n    name: \"ens5\"\n    address: \"10.0.0.10\"", config.DiameterInterface{}, "interfaces.diameter"},
		{"port only", "  diameter:\n    port: 3868", config.DiameterInterface{}, "interfaces.diameter"},
		{"out of range", "  diameter:\n    address: \"10.0.0.10\"\n    port: 70000", config.DiameterInterface{}, "between 1 and 65535"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir() + "/config.yaml"
			if err := os.WriteFile(path, []byte(strings.Replace(tmpl, "%s", tc.diameter, 1)), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			conf, err := config.Validate(path)
			if tc.wantErrParts != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrParts) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErrParts, err)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if conf.Interfaces.Diameter != tc.want {
				t.Fatalf("diameter = %+v, want %+v", conf.Interfaces.Diameter, tc.want)
			}
		})
	}
}

func TestN32Interface(t *testing.T) {
	config.CheckInterfaceExistsFunc = func(name string) (bool, error) { return true, nil }
	config.GetInterfaceNameFunc = func(name string) (string, error) { return InterfaceName, nil }
	config.GetInterfaceIPFunc = func(name string, family config.AddressFamily) (string, error) { return "10.0.0.10", nil }
	config.GetVLANConfigForInterfaceFunc = func(name string) (*config.VlanConfig, error) { return nil, nil }
	config.VRFDeviceForInterfaceFunc = func(name string) (string, error) { return "", nil }

	const tmpl = `logging:
  system:
    level: "info"
    output: "stdout"
  audit:
    output: "stdout"
db:
  path: "test"
interfaces:
  n2:
    address: "0.0.0.0"
  n3:
    address: "33.33.33.3"
  n6:
    name: "enp6s0"
  api:
    address: "0.0.0.0"
    port: 5002
%s
datapath:
  attach-mode: "xdp-native"
`

	cases := []struct {
		name         string
		n32          string
		want         config.N32Interface
		wantErrParts string
	}{
		{"omitted", "", config.N32Interface{}, ""},
		{"address with default port", "  n32:\n    address: \"10.0.0.10\"", config.N32Interface{Enabled: true, Address: "10.0.0.10", Port: 443}, ""},
		{"name with explicit port", "  n32:\n    name: \"ens5\"\n    port: 8443", config.N32Interface{Enabled: true, Name: "ens5", Port: 8443}, ""},
		{"name and address", "  n32:\n    name: \"ens5\"\n    address: \"10.0.0.10\"", config.N32Interface{}, "interfaces.n32"},
		{"port only", "  n32:\n    port: 443", config.N32Interface{}, "interfaces.n32"},
		{"invalid address", "  n32:\n    address: \"not-an-ip\"", config.N32Interface{}, "interfaces.n32"},
		{"out of range", "  n32:\n    address: \"10.0.0.10\"\n    port: 70000", config.N32Interface{}, "interfaces.n32.port must be between 1 and 65535"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir() + "/config.yaml"
			if err := os.WriteFile(path, []byte(strings.Replace(tmpl, "%s", tc.n32, 1)), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			conf, err := config.Validate(path)
			if tc.wantErrParts != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrParts) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErrParts, err)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if conf.Interfaces.N32 != tc.want {
				t.Fatalf("n32 = %+v, want %+v", conf.Interfaces.N32, tc.want)
			}
		})
	}
}

func TestBadConfigFail(t *testing.T) {
	cases := []struct {
		Name               string
		ConfigYAMLFilePath string
		ExpectedError      string
	}{
		{"no db", "testdata/invalid_no_db.yaml", "db is empty"},
		{"invalid yaml", "testdata/invalid_yaml.yaml", "cannot unmarshal config file"},
		{"n2 missing both name and address", "testdata/invalid_both_name_and_address.yaml", "interfaces.n2: interface name and address cannot be both set"},
		{"invalid ip address", "testdata/invalid_ip.yaml", "is not a valid IP address"},
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			_, err := config.Validate(tc.ConfigYAMLFilePath)
			if err == nil {
				t.Fatalf("Expected error, got nil")
			}

			if !strings.Contains(err.Error(), tc.ExpectedError) {
				t.Errorf("Expected error: %s, got: %s", tc.ExpectedError, err)
			}
		})
	}
}

func TestAttachModeResolution(t *testing.T) {
	config.CheckInterfaceExistsFunc = func(name string) (bool, error) { return true, nil }
	config.GetInterfaceNameFunc = func(name string) (string, error) { return InterfaceName, nil }
	config.VRFDeviceForInterfaceFunc = func(name string) (string, error) { return "", nil }

	const tmpl = `logging:
  system:
    level: "info"
    output: "stdout"
  audit:
    output: "stdout"
db:
  path: "test"
interfaces:
  n2:
    address: "0.0.0.0"
  n3:
    address: "33.33.33.3"
  n6:
    name: "enp6s0"
  api:
    address: "0.0.0.0"
    port: 5002
%s`

	cases := []struct {
		name         string
		attach       string
		wantMode     string
		wantVLANRead bool
		wantErrParts string
	}{
		{"absent block is the automatic chain", "", config.DatapathChain, true, ""},
		{"explicit xdp-native", "datapath:\n  attach-mode: \"xdp-native\"\n", config.DatapathXDPNative, true, ""},
		{"explicit tcx", "datapath:\n  attach-mode: \"tcx\"\n", config.DatapathTCX, true, ""},
		{"explicit xdp-generic keeps the subinterface", "datapath:\n  attach-mode: \"xdp-generic\"\n", config.DatapathXDPGeneric, false, ""},
		{"deprecated native maps to xdp-native", "xdp:\n  attach-mode: \"native\"\n", config.DatapathXDPNative, true, ""},
		{"deprecated generic maps to xdp-generic", "xdp:\n  attach-mode: \"generic\"\n", config.DatapathXDPGeneric, false, ""},
		{"both blocks set", "xdp:\n  attach-mode: \"native\"\ndatapath:\n  attach-mode: \"tcx\"\n", "", false, "both set"},
		{"unknown datapath value", "datapath:\n  attach-mode: \"native\"\n", "", false, "datapath.attach-mode is invalid"},
		{"unknown deprecated value", "xdp:\n  attach-mode: \"offload\"\n", "", false, "xdp.attach-mode is invalid"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vlanRead := false
			config.GetVLANConfigForInterfaceFunc = func(name string) (*config.VlanConfig, error) {
				vlanRead = true
				return nil, nil
			}

			path := filepath.Join(t.TempDir(), "core.yaml")
			if err := os.WriteFile(path, []byte(fmt.Sprintf(tmpl, tc.attach)), 0o600); err != nil {
				t.Fatalf("write config: %s", err)
			}

			cfg, err := config.Validate(path)

			if tc.wantErrParts != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got none", tc.wantErrParts)
				}

				if !strings.Contains(err.Error(), tc.wantErrParts) {
					t.Fatalf("error = %q, want it to contain %q", err.Error(), tc.wantErrParts)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %s", err)
			}

			if cfg.Datapath.AttachMode != tc.wantMode {
				t.Errorf("attach mode = %q, want %q", cfg.Datapath.AttachMode, tc.wantMode)
			}

			// Every mechanism but generic attaches to the VLAN master, so it
			// has to resolve the subinterface at config time.
			if vlanRead != tc.wantVLANRead {
				t.Errorf("VLAN resolution ran = %v, want %v", vlanRead, tc.wantVLANRead)
			}
		})
	}
}

func TestUserPlaneVRFConsistency(t *testing.T) {
	config.CheckInterfaceExistsFunc = func(name string) (bool, error) { return true, nil }
	config.GetInterfaceNameFunc = func(name string) (string, error) { return InterfaceName, nil }
	config.GetVLANConfigForInterfaceFunc = func(name string) (*config.VlanConfig, error) { return nil, nil }

	const tmpl = `logging:
  system:
    level: "info"
    output: "stdout"
  audit:
    output: "stdout"
db:
  path: "test"
interfaces:
  n2:
    address: "0.0.0.0"
  n3:
    address: "33.33.33.3"
  n6:
    name: "enp6s0"
  api:
    address: "0.0.0.0"
    port: 5002
datapath:
  attach-mode: "xdp-native"
`

	cases := []struct {
		name         string
		vrfs         map[string]string
		lookupErr    error
		wantErrParts string
	}{
		{"both in the main table", map[string]string{}, nil, ""},
		{"same vrf", map[string]string{InterfaceName: "up-vrf", "enp6s0": "up-vrf"}, nil, ""},
		{"different vrfs", map[string]string{InterfaceName: "up-vrf", "enp6s0": "down-vrf"}, nil, "must be in the same VRF"},
		{"only n3 in a vrf", map[string]string{InterfaceName: "up-vrf"}, nil, "must be in the same VRF"},
		{"only n6 in a vrf", map[string]string{"enp6s0": "up-vrf"}, nil, "must be in the same VRF"},
		{"lookup failure", nil, errors.New("netlink: dump failed"), "cannot resolve VRF"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config.VRFDeviceForInterfaceFunc = func(name string) (string, error) {
				if tc.lookupErr != nil {
					return "", tc.lookupErr
				}

				return tc.vrfs[name], nil
			}

			path := filepath.Join(t.TempDir(), "core.yaml")
			if err := os.WriteFile(path, []byte(tmpl), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			_, err := config.Validate(path)
			if tc.wantErrParts != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrParts) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErrParts, err)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestMaxSessionsResolution(t *testing.T) {
	config.CheckInterfaceExistsFunc = func(name string) (bool, error) { return true, nil }
	config.GetInterfaceNameFunc = func(name string) (string, error) { return InterfaceName, nil }
	config.VRFDeviceForInterfaceFunc = func(name string) (string, error) { return "", nil }
	config.GetVLANConfigForInterfaceFunc = func(name string) (*config.VlanConfig, error) { return nil, nil }

	const tmpl = `logging:
  system:
    level: "info"
    output: "stdout"
  audit:
    output: "stdout"
db:
  path: "test"
interfaces:
  n2:
    address: "0.0.0.0"
  n3:
    address: "33.33.33.3"
  n6:
    name: "enp6s0"
  api:
    address: "0.0.0.0"
    port: 5002
%s`

	cases := []struct {
		name         string
		datapath     string
		want         uint32
		wantErrParts string
	}{
		{"absent is unset", "", 0, ""},
		{"absent within datapath is unset", "datapath:\n  attach-mode: \"tcx\"\n", 0, ""},
		{"explicit value", "datapath:\n  max-sessions: 100000\n", 100000, ""},
		{"upper bound", "datapath:\n  max-sessions: 508400\n", 508400, ""},
		{"zero", "datapath:\n  max-sessions: 0\n", 0, "datapath.max-sessions must be between 1 and 508400"},
		{"negative", "datapath:\n  max-sessions: -1\n", 0, "datapath.max-sessions must be between 1 and 508400"},
		{"above the bound", "datapath:\n  max-sessions: 508401\n", 0, "datapath.max-sessions must be between 1 and 508400"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "core.yaml")
			if err := os.WriteFile(path, []byte(fmt.Sprintf(tmpl, tc.datapath)), 0o600); err != nil {
				t.Fatalf("write config: %s", err)
			}

			cfg, err := config.Validate(path)

			if tc.wantErrParts != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got none", tc.wantErrParts)
				}

				if !strings.Contains(err.Error(), tc.wantErrParts) {
					t.Fatalf("error = %q, want it to contain %q", err.Error(), tc.wantErrParts)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %s", err)
			}

			if cfg.Datapath.MaxSessions != tc.want {
				t.Errorf("max sessions = %d, want %d", cfg.Datapath.MaxSessions, tc.want)
			}
		})
	}
}
