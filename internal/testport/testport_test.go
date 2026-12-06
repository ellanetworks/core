// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package testport_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"testing"

	"github.com/ellanetworks/core/internal/testport"
	"github.com/ellanetworks/core/sctp"
	"golang.org/x/sys/unix"
)

var loopback = netip.MustParseAddr("127.0.0.1")

func TestHeldPortRefusesAndBlocksOtherBinds(t *testing.T) {
	port := testport.TCP(t, loopback)
	addr := net.JoinHostPort(loopback.String(), strconv.Itoa(port))

	var d net.Dialer

	if conn, err := d.DialContext(t.Context(), "tcp", addr); err == nil {
		_ = conn.Close()

		t.Fatal("a held port accepted a connection")
	}

	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, unix.IPPROTO_TCP)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = unix.Close(fd) }()

	if err := unix.Bind(fd, &unix.SockaddrInet4{Port: port, Addr: loopback.As4()}); !errors.Is(err, unix.EADDRINUSE) {
		t.Fatalf("bind of a held port: %v, want EADDRINUSE", err)
	}
}

func TestServerListensOnHeldPortAcrossRestarts(t *testing.T) {
	type listen struct {
		network string
		host    netip.Addr
	}

	for _, listens := range [][]listen{
		{{"tcp", loopback}},
		{{"tcp4", netip.IPv4Unspecified()}, {"tcp6", netip.IPv6Unspecified()}},
	} {
		var hosts []netip.Addr
		for _, l := range listens {
			hosts = append(hosts, l.host)
		}

		port := testport.TCP(t, hosts...)

		for range 2 {
			var lns []net.Listener

			for _, l := range listens {
				var lc net.ListenConfig

				ln, err := lc.Listen(t.Context(), l.network, net.JoinHostPort(l.host.String(), strconv.Itoa(port)))
				if err != nil {
					t.Fatalf("%s listen on held [%s]:%d: %v", l.network, l.host, port, err)
				}

				lns = append(lns, ln)
			}

			var d net.Dialer

			conn, err := d.DialContext(t.Context(), "tcp", net.JoinHostPort(loopback.String(), strconv.Itoa(port)))
			if err != nil {
				t.Fatalf("dial port %d: %v", port, err)
			}

			_ = conn.Close()

			for _, ln := range lns {
				_ = ln.Close()
			}
		}
	}
}

func TestSCTPServerListensOnHeldPort(t *testing.T) {
	probe, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_SCTP)
	if err != nil {
		t.Skipf("SCTP not available: %v", err)
	}

	_ = unix.Close(probe)

	port := testport.TCPAndSCTP(t, loopback)

	for range 2 {
		ln, err := (&sctp.ListenConfig{}).Listen(context.Background(), &sctp.SCTPAddr{IPAddrs: []net.IPAddr{{IP: loopback.AsSlice()}}, Port: port})
		if err != nil {
			t.Fatalf("SCTP listen on held port %d: %v", port, err)
		}

		var lc net.ListenConfig

		tl, err := lc.Listen(t.Context(), "tcp", net.JoinHostPort(loopback.String(), strconv.Itoa(port)))
		if err != nil {
			t.Fatalf("TCP listen on held port %d: %v", port, err)
		}

		_ = tl.Close()
		_ = ln.Close()
	}
}
