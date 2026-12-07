// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/config"
)

func TestSplitRolesOnlyNeedTheirOwnInterfaces(t *testing.T) {
	oldName := config.GetInterfaceNameFunc
	oldVRF := config.VRFDeviceForInterfaceFunc
	oldVLAN := config.GetVLANConfigForInterfaceFunc

	defer func() {
		config.GetInterfaceNameFunc = oldName
		config.VRFDeviceForInterfaceFunc = oldVRF
		config.GetVLANConfigForInterfaceFunc = oldVLAN
	}()

	config.GetInterfaceNameFunc = func(string) (string, error) { return "n3", nil }
	config.VRFDeviceForInterfaceFunc = func(string) (string, error) { return "", nil }
	config.GetVLANConfigForInterfaceFunc = func(string) (*config.VlanConfig, error) { return nil, nil }

	const common = "logging:\n  system: {level: info, output: stdout}\n  audit: {output: stdout}\nupf-link:\n"

	for _, tc := range []struct{ mode, body string }{
		{config.UserPlane, "  cores: ['core-a:9443', 'core-b:9443']\n  listen: 0.0.0.0:9444\n  advertise-address: upf.example:9444\ninterfaces:\n  n3: {address: 192.0.2.1}\n  n6: {name: n6}\n"},
		{config.ControlPlane, "  listen: 127.0.0.1:9443\n  allowed-upfs: [edge.test]\ndb: {path: ella.db}\ninterfaces:\n  n2: {address: 192.0.2.1}\n  api: {address: 192.0.2.1, port: 5002}\n"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ella.yaml")
			if err := os.WriteFile(path, []byte("mode: "+tc.mode+"\n"+common+tc.body), 0o600); err != nil {
				t.Fatal(err)
			}

			cfg, err := config.Validate(path)
			if err != nil {
				t.Fatal(err)
			}

			if cfg.Mode != tc.mode || cfg.UPFLink.DisconnectedLimit != 5*time.Minute {
				t.Fatal(cfg.Mode, cfg.UPFLink)
			}

			if cfg.Mode == config.UserPlane && (cfg.DB.Path != "" || len(cfg.UPFLink.Cores) != 2 || cfg.Cluster.Enabled || cfg.UPFLink.AdvertiseAddress != "upf.example:9444") {
				t.Fatal("worker needs no database or raft", cfg)
			}
		})
	}
}

func TestUPFLinkRejectsRemovedCertificateOptions(t *testing.T) {
	for _, key := range []string{"ca", "cert", "key", "name"} {
		path := filepath.Join(t.TempDir(), "ella.yaml")

		body := "mode: control-plane\nupf-link:\n  listen: 127.0.0.1:9443\n  " + key + ": value\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := config.Validate(path); err == nil || !strings.Contains(err.Error(), "field "+key+" not found") {
			t.Fatalf("upf-link.%s was accepted: %v", key, err)
		}
	}
}

func TestWorkerAdvertisesADialableControlAddress(t *testing.T) {
	oldName := config.GetInterfaceNameFunc
	oldVRF := config.VRFDeviceForInterfaceFunc
	oldVLAN := config.GetVLANConfigForInterfaceFunc

	defer func() {
		config.GetInterfaceNameFunc = oldName
		config.VRFDeviceForInterfaceFunc = oldVRF
		config.GetVLANConfigForInterfaceFunc = oldVLAN
	}()

	config.GetInterfaceNameFunc = func(string) (string, error) { return "n3", nil }
	config.VRFDeviceForInterfaceFunc = func(string) (string, error) { return "", nil }
	config.GetVLANConfigForInterfaceFunc = func(string) (*config.VlanConfig, error) { return nil, nil }

	const (
		logging = "logging:\n  system: {level: info, output: stdout}\n  audit: {output: stdout}\n"
		worker  = "mode: user-plane\n" + logging + "interfaces:\n  n3: {address: 192.0.2.1}\n  n6: {name: n6}\nupf-link:\n  cores: ['core-a:9443']\n"
		core    = "mode: control-plane\n" + logging + "db: {path: ella.db}\ninterfaces:\n  n2: {address: 192.0.2.1}\n  api: {address: 192.0.2.1, port: 5002}\nupf-link:\n  listen: 127.0.0.1:9443\n"
	)

	validate := func(body string) (config.Config, error) {
		path := filepath.Join(t.TempDir(), "ella.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		return config.Validate(path)
	}

	for listen, want := range map[string]string{"192.0.2.10:9444": "192.0.2.10:9444", "[2001:db8::10]:9444": "[2001:db8::10]:9444"} {
		cfg, err := validate(worker + "  listen: '" + listen + "'\n")
		if err != nil || cfg.UPFLink.AdvertiseAddress != want {
			t.Fatalf("listen %s: advertised %q, %v", listen, cfg.UPFLink.AdvertiseAddress, err)
		}
	}

	for name, body := range map[string]string{
		"no control listener":             worker,
		"wildcard listener, no address":   worker + "  listen: 0.0.0.0:9444\n",
		"hostless listener, no address":   worker + "  listen: ':9444'\n",
		"wildcard advertised address":     worker + "  listen: 0.0.0.0:9444\n  advertise-address: '[::]:9444'\n",
		"advertised address without port": worker + "  listen: 0.0.0.0:9444\n  advertise-address: upf.example\n",
		"core with an advertised address": core + "  advertise-address: core.example:9443\n",
		"worker with an allow list":       worker + "  listen: 192.0.2.10:9444\n  allowed-upfs: [edge]\n",
		"invalid control listener port":   worker + "  listen: 192.0.2.10:0\n",
	} {
		if _, err := validate(body); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
