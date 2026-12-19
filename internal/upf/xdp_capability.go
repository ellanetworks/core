// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package upf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"unsafe"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

const (
	netdevCmdDevGet       = 1
	netdevFamilyVersion   = 1
	netdevAttrDevIfindex  = 1
	netdevAttrXDPFeatures = 3

	xdpActBasic   = 1
	xdpActNdoXmit = 4

	ethtoolGDrvinfo   = 0x03
	ethtoolGCoalesce  = 0x0e
	ethtoolDrvinfoLen = 196
	ethtoolCoalesceLn = 92
)

type xdpProbe struct {
	ifname        string
	features      uint64
	featuresKnown bool
	gveGQI        bool
}

func xdpFeatures(ifindex int) (uint64, bool) {
	family, err := netlink.GenlFamilyGet("netdev")
	if err != nil {
		return 0, false
	}

	req := nl.NewNetlinkRequest(int(family.ID), 0)
	req.AddRawData([]byte{netdevCmdDevGet, netdevFamilyVersion, 0, 0})
	req.AddRawData(nl.NewRtAttr(netdevAttrDevIfindex, nl.Uint32Attr(uint32(ifindex))).Serialize())

	msgs, err := req.Execute(unix.NETLINK_GENERIC, 0)
	if err != nil || len(msgs) != 1 || len(msgs[0]) < nl.SizeofGenlmsg {
		return 0, false
	}

	attrs, err := nl.ParseRouteAttr(msgs[0][nl.SizeofGenlmsg:])
	if err != nil {
		return 0, false
	}

	for _, attr := range attrs {
		if attr.Attr.Type == netdevAttrXDPFeatures && len(attr.Value) == 8 {
			return binary.NativeEndian.Uint64(attr.Value), true
		}
	}

	return 0, false
}

func driverName(ifname string) string {
	info := make([]byte, ethtoolDrvinfoLen)
	binary.NativeEndian.PutUint32(info[0:], ethtoolGDrvinfo)

	if err := ethtoolCall(ifname, unsafe.Pointer(&info[0])); err != nil {
		return ""
	}

	name := info[4:36]
	if end := bytes.IndexByte(name, 0); end >= 0 {
		name = name[:end]
	}

	return string(name)
}

func isGveGQI(ifname string) bool {
	if driverName(ifname) != "gve" {
		return false
	}

	coalesce := make([]byte, ethtoolCoalesceLn)
	binary.NativeEndian.PutUint32(coalesce[0:], ethtoolGCoalesce)

	return errors.Is(ethtoolCall(ifname, unsafe.Pointer(&coalesce[0])), unix.EOPNOTSUPP)
}

func probeNativeXDP(ifaces []datapathIface) []xdpProbe {
	probes := make([]xdpProbe, 0, len(ifaces))

	for _, iface := range ifaces {
		features, known := xdpFeatures(iface.index)
		probes = append(probes, xdpProbe{
			ifname:        iface.name,
			features:      features,
			featuresKnown: known,
			gveGQI:        slices.ContainsFunc(receivingDevices(iface.name), isGveGQI),
		})
	}

	return probes
}

func distinctInterfaces(ifaces []datapathIface) int {
	seen := make(map[int]bool, len(ifaces))
	for _, iface := range ifaces {
		seen[iface.index] = true
	}

	return len(seen)
}

func nativeXDPForwardProblem(p xdpProbe, redirects bool) string {
	if p.gveGQI {
		return "the gve driver in the GQI queue format gives XDP 2 bytes of headroom, " +
			"so every downlink GTP-U encapsulation fails, counted in app_upf_datapath_drop_total under internal_encap_failed"
	}

	if !p.featuresKnown {
		return ""
	}

	if p.features&xdpActBasic == 0 {
		return "the driver advertises no native XDP support in its current queue configuration"
	}

	if redirects && p.features&xdpActNdoXmit == 0 {
		return "the driver cannot transmit redirected XDP frames in its current queue configuration, " +
			"so every frame forwarded out of it is dropped"
	}

	return ""
}

func nativeXDPCannotForward(ifaces []datapathIface) (string, string, bool) {
	redirects := distinctInterfaces(ifaces) > 1

	for _, p := range probeNativeXDP(ifaces) {
		if reason := nativeXDPForwardProblem(p, redirects); reason != "" {
			return p.ifname, reason, true
		}
	}

	return "", "", false
}

func xdpRefusalHint(driver string, features uint64, featuresKnown bool) string {
	switch driver {
	case "ena":
		return "ena refuses native XDP when the MTU is above its XDP maximum (3498 with 4 KiB pages) " +
			"or more than half of the maximum channels are in use"
	case "gve":
		return "gve refuses native XDP when its queue format has no XDP support, hardware GRO or header split is on, " +
			"the RX buffer length is not 2048, the MTU is above about 2032, the RX and TX queue counts differ, " +
			"or more than half of the maximum queues are in use"
	}

	if featuresKnown && features&xdpActBasic != 0 {
		return "the driver supports native XDP but refused it with the current interface settings; " +
			"the driver may log its reason in the kernel log"
	}

	return ""
}

func nativeXDPRefusalHint(ifindex int) string {
	l, err := netlink.LinkByIndex(ifindex)
	if err != nil {
		return ""
	}

	features, known := xdpFeatures(ifindex)

	return xdpRefusalHint(driverName(l.Attrs().Name), features, known)
}
