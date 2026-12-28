// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package upf

import (
	"testing"
)

func TestNativeXDPForwardProblem(t *testing.T) {
	cases := []struct {
		name      string
		probe     xdpProbe
		redirects bool
		want      bool
	}{
		{"unknown features", xdpProbe{}, true, false},
		{"full support", xdpProbe{features: xdpActBasic | xdpActNdoXmit, featuresKnown: true}, true, false},
		{"no xdp support", xdpProbe{features: 0, featuresKnown: true}, true, true},
		{"no xdp support single interface", xdpProbe{features: 0, featuresKnown: true}, false, true},
		{"no redirect target", xdpProbe{features: xdpActBasic, featuresKnown: true}, true, true},
		{"no redirect target single interface", xdpProbe{features: xdpActBasic, featuresKnown: true}, false, false},
		{"gve gqi", xdpProbe{features: xdpActBasic | xdpActNdoXmit, featuresKnown: true, gveGQI: true}, true, true},
		{"gve gqi unknown features", xdpProbe{gveGQI: true}, false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nativeXDPForwardProblem(tc.probe, tc.redirects) != ""; got != tc.want {
				t.Errorf("nativeXDPForwardProblem(%+v, %v) reports a problem = %v, want %v", tc.probe, tc.redirects, got, tc.want)
			}
		})
	}
}

func TestXDPRefusalHint(t *testing.T) {
	cases := []struct {
		driver   string
		features uint64
		known    bool
		want     bool
	}{
		{"ena", 0, false, true},
		{"gve", 0, false, true},
		{"mlx5_core", xdpActBasic, true, true},
		{"virtio_net", 0, true, false},
		{"", 0, false, false},
	}

	for _, tc := range cases {
		if got := xdpRefusalHint(tc.driver, tc.features, tc.known) != ""; got != tc.want {
			t.Errorf("xdpRefusalHint(%q, %d, %v) gives a hint = %v, want %v", tc.driver, tc.features, tc.known, got, tc.want)
		}
	}
}

func TestDistinctInterfaces(t *testing.T) {
	ifaces := []datapathIface{{index: 2, name: "eth0"}, {index: 2, name: "eth0"}, {index: 3, name: "eth1"}}

	if got := distinctInterfaces(ifaces[:2]); got != 1 {
		t.Errorf("distinctInterfaces(same) = %d, want 1", got)
	}

	if got := distinctInterfaces(ifaces); got != 2 {
		t.Errorf("distinctInterfaces(all) = %d, want 2", got)
	}
}

func TestXDPFeaturesLoopback(t *testing.T) {
	features, known := xdpFeatures(1)
	if !known {
		t.Skip("kernel does not report xdp_features")
	}

	if features&xdpActNdoXmit != 0 {
		t.Errorf("loopback xdp_features = %#x, want no NDO_XMIT", features)
	}
}
