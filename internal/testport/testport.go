// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package testport

import (
	"errors"
	"fmt"
	"net/netip"
	"testing"

	"golang.org/x/sys/unix"
)

const attempts = 100

func TCP(t testing.TB, addrs ...netip.Addr) int {
	t.Helper()

	return hold(t, []int{unix.IPPROTO_TCP}, addrs)
}

func TCPAndSCTP(t testing.TB, addrs ...netip.Addr) int {
	t.Helper()

	return hold(t, []int{unix.IPPROTO_TCP, unix.IPPROTO_SCTP}, addrs)
}

func hold(t testing.TB, protocols []int, addrs []netip.Addr) int {
	t.Helper()

	if len(addrs) == 0 {
		t.Fatal("hold a port: no address")
	}

	for range attempts {
		fds, port, err := bindAll(protocols, addrs)
		if errors.Is(err, unix.EADDRINUSE) {
			continue
		}

		if err != nil {
			t.Fatalf("hold a port on %v: %v", addrs, err)
		}

		t.Cleanup(func() { closeAll(fds) })

		return port
	}

	t.Fatalf("hold a port on %v: every port tried is in use", addrs)

	return 0
}

func bindAll(protocols []int, addrs []netip.Addr) ([]int, int, error) {
	var fds []int

	port := 0

	for _, protocol := range protocols {
		for _, addr := range addrs {
			fd, bound, err := bind(protocol, addr.Unmap(), port)
			if err != nil {
				closeAll(fds)

				return nil, 0, err
			}

			fds = append(fds, fd)
			port = bound
		}
	}

	return fds, port, nil
}

func bind(protocol int, addr netip.Addr, port int) (int, int, error) {
	family, sa := unix.AF_INET6, unix.Sockaddr(&unix.SockaddrInet6{Port: port, Addr: addr.As16()})
	if addr.Is4() {
		family, sa = unix.AF_INET, &unix.SockaddrInet4{Port: port, Addr: addr.As4()}
	}

	fd, err := unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, protocol)
	if err != nil {
		return -1, 0, fmt.Errorf("socket: %w", err)
	}

	bound, err := bindSocket(fd, addr.Is6(), sa)
	if err != nil {
		_ = unix.Close(fd)

		return -1, 0, err
	}

	return fd, bound, nil
}

func bindSocket(fd int, v6 bool, sa unix.Sockaddr) (int, error) {
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
		return 0, fmt.Errorf("set SO_REUSEADDR: %w", err)
	}

	if v6 {
		if err := unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 1); err != nil {
			return 0, fmt.Errorf("set IPV6_V6ONLY: %w", err)
		}
	}

	if err := unix.Bind(fd, sa); err != nil {
		return 0, fmt.Errorf("bind: %w", err)
	}

	local, err := unix.Getsockname(fd)
	if err != nil {
		return 0, fmt.Errorf("getsockname: %w", err)
	}

	switch a := local.(type) {
	case *unix.SockaddrInet4:
		return a.Port, nil
	case *unix.SockaddrInet6:
		return a.Port, nil
	default:
		return 0, fmt.Errorf("getsockname returned %T", local)
	}
}

func closeAll(fds []int) {
	for _, fd := range fds {
		_ = unix.Close(fd)
	}
}
