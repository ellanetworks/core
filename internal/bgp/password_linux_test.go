// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package bgp

import (
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRejectedPasswordUpdateKeepsListenerAuthenticated(t *testing.T) {
	service, settings := newPeerActivationService(t)

	reservation, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}

	settings.ListenAddress = reservation.Addr().String()

	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}

	service.SetListenPort(defaultListenPort)

	password := strings.Repeat("x", 80)
	peer := BGPPeer{ID: 1, Address: "127.0.0.2", RemoteAS: 65001, HoldTime: 90, Password: password}

	if err := service.Start(t.Context(), settings, []BGPPeer{peer}, true); err != nil {
		t.Fatal(err)
	}

	dialer := net.Dialer{
		LocalAddr: &net.TCPAddr{IP: net.ParseIP(peer.Address)},
		Timeout:   300 * time.Millisecond,
	}

	for _, update := range []bool{false, true} {
		if update {
			peer.Password = strings.Repeat("x", 81)

			if err := service.Reconfigure(t.Context(), settings, []BGPPeer{peer}); err == nil {
				t.Fatal("oversized password was accepted")
			}
		}

		conn, err := dialer.DialContext(t.Context(), "tcp4", settings.ListenAddress)
		if conn != nil {
			_ = conn.Close()
		}

		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("unsigned connect after update=%t: got %v, want timeout", update, err)
		}
	}

	dialer.Control = func(_, _ string, raw syscall.RawConn) error {
		signature := unix.TCPMD5Sig{Keylen: uint16(len(password))}
		signature.Addr.Family = unix.AF_INET
		copy(signature.Addr.Data[2:], net.ParseIP("127.0.0.1").To4())
		copy(signature.Key[:], password)

		var socketErr error

		if err := raw.Control(func(fd uintptr) {
			socketErr = unix.SetsockoptTCPMD5Sig(int(fd), unix.IPPROTO_TCP, unix.TCP_MD5SIG_EXT, &signature)
		}); err != nil {
			return err
		}

		return socketErr
	}

	conn, err := dialer.DialContext(t.Context(), "tcp4", settings.ListenAddress)
	if err != nil {
		t.Fatalf("original authenticated connection failed: %v", err)
	}

	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}
