// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package ebpf

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/cilium/ebpf"
	"golang.org/x/sys/unix"
)

func TestDatapathVerdictsOnMutatedFrames(t *testing.T) {
	requireProgTestRun(t)

	const ulTEID, dlTEID = 0x4d555401, 0x4d555402

	obj := loadN3N6Program(t)
	putForwardingUplinkPDR(t, obj, ulTEID, 0)
	putDownlinkPDR(t, obj, ueIP, dlTEID, testUPFN3IP, testGNBIP, 9)

	seeds := [][]byte{
		uplinkGPDU(ulTEID, innerIPv4UDP([4]byte{8, 8, 8, 8}, 53)),
		uplinkGPDUv6(ulTEID, innerIPv4UDP([4]byte{8, 8, 8, 8}, 53)),
		uplinkGPDUWithQFI(ulTEID, 9, innerIPv4UDP([4]byte{8, 8, 8, 8}, 53)),
		ethFrame(0x0800, ipv4Packet(serverIP, ueIP, 17, udpDatagram(53, 4000, []byte("mutation")))),
	}

	rng := rand.New(rand.NewPCG(1, 2))
	ran := 0

	for range 20000 {
		b := bytes.Clone(seeds[rng.IntN(len(seeds))])

		for range 1 + rng.IntN(8) {
			b[rng.IntN(len(b))] = byte(rng.Uint32())
		}

		if rng.IntN(4) == 0 {
			b = b[:ethHdrLen+rng.IntN(len(b)-ethHdrLen+1)]
		}

		opts := &ebpf.RunOptions{Data: b, DataOut: make([]byte, len(b)+256)}

		action, err := obj.UpfEntryFunc.Run(opts)
		if errors.Is(err, unix.EINVAL) {
			continue
		}

		if err != nil {
			t.Fatalf("%x: %v", b, err)
		}

		ran++

		if action > ActionRedirect {
			t.Fatalf("%x: XDP action %d is not a valid verdict", b, action)
		}
	}

	if ran < 10000 {
		t.Fatalf("only %d of 20000 frames reached the program", ran)
	}
}
