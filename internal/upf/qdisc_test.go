// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package upf

import (
	"os"
	"testing"

	"github.com/vishvananda/netlink"
)

func testQdisc(kind string, handle, parent uint32) netlink.Qdisc {
	return &netlink.GenericQdisc{
		QdiscAttrs: netlink.QdiscAttrs{Handle: handle, Parent: parent},
		QdiscType:  kind,
	}
}

func TestPlanFIFOQdisc(t *testing.T) {
	mq := netlink.MakeHandle(0x8001, 0)
	clsact := testQdisc("clsact", netlink.MakeHandle(0xffff, 0), netlink.HANDLE_CLSACT)

	cases := []struct {
		name   string
		qdiscs []netlink.Qdisc
		phys   bool
		want   qdiscPlan
	}{
		{"default mq", []netlink.Qdisc{
			testQdisc("mq", 0, netlink.HANDLE_ROOT),
			testQdisc("fq_codel", 0, netlink.MakeHandle(0, 1)),
		}, false, qdiscRebuild},
		{"own mq with fq_codel leaves", []netlink.Qdisc{
			testQdisc("mq", mq, netlink.HANDLE_ROOT),
			testQdisc("fq_codel", 0, netlink.MakeHandle(0x8001, 1)),
			testQdisc(fifoQdisc, 0, netlink.MakeHandle(0x8001, 2)),
		}, false, qdiscReplaceLeaves},
		{"own mq with fifo leaves", []netlink.Qdisc{
			testQdisc("mq", mq, netlink.HANDLE_ROOT),
			testQdisc(fifoQdisc, 0, netlink.MakeHandle(0x8001, 1)),
			testQdisc(fifoQdisc, 0, netlink.MakeHandle(0x8001, 2)),
			clsact,
		}, false, qdiscKeep},
		{"single queue fq_codel", []netlink.Qdisc{testQdisc("fq_codel", 0, netlink.HANDLE_ROOT), clsact}, false, qdiscRebuild},
		{"single queue fifo", []netlink.Qdisc{testQdisc(fifoQdisc, 0, netlink.HANDLE_ROOT)}, false, qdiscKeep},
		{"noqueue virtual", []netlink.Qdisc{testQdisc("noqueue", 0, netlink.HANDLE_ROOT), clsact}, false, qdiscKeep},
		{"noqueue physical", []netlink.Qdisc{testQdisc("noqueue", 0, netlink.HANDLE_ROOT), clsact}, true, qdiscRebuild},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := planFIFOQdisc(tc.qdiscs, tc.phys); got != tc.want {
				t.Errorf("planFIFOQdisc = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSetFIFOQdisc(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("qdisc changes require root/CAP_NET_ADMIN; skipping")
	}

	const dev = "ellqdisc0"

	_ = netlink.LinkDel(&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: dev}})

	attrs := netlink.NewLinkAttrs()
	attrs.Name = dev
	attrs.NumTxQueues = 4
	attrs.NumRxQueues = 4
	attrs.TxQLen = 1000

	if err := netlink.LinkAdd(&netlink.Dummy{LinkAttrs: attrs}); err != nil {
		t.Fatalf("add dummy: %v", err)
	}

	t.Cleanup(func() { _ = netlink.LinkDel(&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: dev}}) })

	l, err := netlink.LinkByName(dev)
	if err != nil {
		t.Fatalf("lookup dummy: %v", err)
	}

	if err := replaceQdisc(l.Attrs().Index, netlink.HANDLE_ROOT, "fq_codel"); err != nil {
		t.Fatal(err)
	}

	if err := netlink.QdiscAdd(&netlink.GenericQdisc{
		QdiscAttrs: netlink.QdiscAttrs{LinkIndex: l.Attrs().Index, Parent: netlink.HANDLE_CLSACT, Handle: netlink.MakeHandle(0xffff, 0)},
		QdiscType:  "clsact",
	}); err != nil {
		t.Fatalf("add clsact: %v", err)
	}

	which, err := setFIFOQdisc(dev)
	if err != nil || which == "" {
		t.Fatalf("setFIFOQdisc = %q, %v, want a change", which, err)
	}

	qdiscs, err := netlink.QdiscList(l)
	if err != nil {
		t.Fatal(err)
	}

	if plan, _ := planFIFOQdisc(qdiscs, false); plan != qdiscKeep {
		t.Errorf("plan after setFIFOQdisc = %v, want keep: %v", plan, qdiscs)
	}

	leaves, hasClsact := 0, false

	for _, q := range qdiscs {
		switch {
		case q.Type() == "clsact":
			hasClsact = true
		case q.Type() == fifoQdisc && q.Attrs().Parent != netlink.HANDLE_ROOT:
			leaves++
		}
	}

	if !hasClsact {
		t.Errorf("clsact removed: %v", qdiscs)
	}

	if leaves != 4 {
		t.Errorf("%d %s leaves, want 4: %v", leaves, fifoQdisc, qdiscs)
	}

	if which, err := setFIFOQdisc(dev); err != nil || which != "" {
		t.Errorf("second setFIFOQdisc = %q, %v, want no change", which, err)
	}
}

func TestSetFIFOQdiscSingleQueue(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("qdisc changes require root/CAP_NET_ADMIN; skipping")
	}

	const dev = "ellqdisc1"

	_ = netlink.LinkDel(&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: dev}})

	attrs := netlink.NewLinkAttrs()
	attrs.Name = dev
	attrs.TxQLen = 1000

	if err := netlink.LinkAdd(&netlink.Dummy{LinkAttrs: attrs}); err != nil {
		t.Fatalf("add dummy: %v", err)
	}

	t.Cleanup(func() { _ = netlink.LinkDel(&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: dev}}) })

	l, err := netlink.LinkByName(dev)
	if err != nil {
		t.Fatalf("lookup dummy: %v", err)
	}

	if err := replaceQdisc(l.Attrs().Index, netlink.HANDLE_ROOT, "fq_codel"); err != nil {
		t.Fatal(err)
	}

	if which, err := setFIFOQdisc(dev); err != nil || which != fifoQdisc {
		t.Fatalf("setFIFOQdisc = %q, %v, want %s", which, err, fifoQdisc)
	}

	if which, err := setFIFOQdisc(dev); err != nil || which != "" {
		t.Errorf("second setFIFOQdisc = %q, %v, want no change", which, err)
	}
}
