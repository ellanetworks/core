// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ellanetworks/core/internal/models"
)

const (
	AllInOne     = "all-in-one"
	ControlPlane = "control-plane"
	UserPlane    = "user-plane"
)

type UPFLink struct {
	StateDir          string        `yaml:"state-dir"`
	TokenFile         string        `yaml:"token-file"`
	Listen            string        `yaml:"listen"`
	AdvertiseAddress  string        `yaml:"advertise-address"`
	Cores             []string      `yaml:"cores"`
	Allowed           []string      `yaml:"allowed-upfs"`
	ExternalN3        string        `yaml:"n3-external-address"`
	MetricsListen     string        `yaml:"metrics-listen"`
	DisconnectedLimit time.Duration `yaml:"disconnected-limit"`
}

func validateMode(mode string, link *UPFLink) (string, error) {
	if mode == "" {
		mode = AllInOne
	}

	switch mode {
	case AllInOne, ControlPlane, UserPlane:
	default:
		return "", fmt.Errorf("unknown mode %q", mode)
	}

	if link == nil {
		if mode != AllInOne {
			return "", errors.New("upf-link is required for split modes")
		}

		return mode, nil
	}

	if link.DisconnectedLimit == 0 {
		link.DisconnectedLimit = 5 * time.Minute
	}

	if link.DisconnectedLimit < 0 {
		return "", errors.New("upf-link.disconnected-limit must be positive")
	}

	endpoints := link.Cores
	if mode == UserPlane {
		if len(endpoints) == 0 || link.Listen == "" {
			return "", errors.New("user-plane upf-link requires cores and listen")
		}

		if len(link.Allowed) > 0 {
			return "", errors.New("allowed-upfs is not allowed for user-plane upf-link")
		}

		if link.AdvertiseAddress == "" {
			link.AdvertiseAddress = link.Listen
		}

		if err := validateDialable(link.AdvertiseAddress); err != nil {
			return "", fmt.Errorf("upf-link.advertise-address: %w (set it when listen uses a wildcard address)", err)
		}

		endpoints = append(append([]string{}, endpoints...), link.Listen)

		if link.StateDir == "" {
			link.StateDir = "/var/lib/ella-core/upf"
			if dir := os.Getenv("SNAP_COMMON"); dir != "" {
				link.StateDir = filepath.Join(dir, "upf")
			}
		}

		if link.ExternalN3 != "" {
			if _, _, err := models.ParseN3ExternalAddress(link.ExternalN3); err != nil {
				return "", err
			}
		}

		if link.MetricsListen != "" {
			endpoints = append(append([]string{}, endpoints...), link.MetricsListen)
		}
	} else {
		if link.Listen == "" || len(endpoints) > 0 || link.ExternalN3 != "" || link.MetricsListen != "" || link.StateDir != "" || link.TokenFile != "" || link.AdvertiseAddress != "" {
			return "", errors.New("core upf-link requires listen, not worker settings")
		}

		endpoints = []string{link.Listen}
		for _, name := range link.Allowed {
			if name == "" || name == "local" {
				return "", fmt.Errorf("invalid allowed UPF identity %q", name)
			}
		}
	}

	for i, addr := range endpoints {
		host, port, err := net.SplitHostPort(addr)

		n, e := strconv.Atoi(port)
		if err != nil || e != nil || n < 1 || n > 65535 || (mode == UserPlane && i < len(link.Cores) && host == "") {
			return "", fmt.Errorf("invalid upf-link address %q (expected host:port)", addr)
		}
	}

	return mode, nil
}

func validateDialable(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not host:port", addr)
	}

	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || host == "" || len(addr) > 255 {
		return fmt.Errorf("%q is not a reachable host:port", addr)
	}

	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		return fmt.Errorf("%q is a wildcard address", addr)
	}

	return nil
}
