// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package main

import (
	"os"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func TestNoCoreDumps(t *testing.T) {
	if err := noCoreDumps(); err != nil {
		t.Fatal(err)
	}

	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_CORE, &limit); err != nil || limit.Cur != 0 || limit.Max != 0 {
		t.Fatalf("core limit = %+v, %v", limit, err)
	}

	if dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0); err != nil || dumpable != 0 {
		t.Fatalf("dumpable = %d, %v", dumpable, err)
	}

	f, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = f.Close() }()

	if _, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(int(f.Fd()))); err != nil {
		t.Fatalf("read own fdinfo after disabling dumps: %v", err)
	}

	if _, err := os.ReadFile("/proc/self/stat"); err != nil {
		t.Fatalf("read own stat after disabling dumps: %v", err)
	}
}
