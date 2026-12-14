// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: Apache-2.0

#pragma once

#include <linux/bpf.h>
#include <bpf/bpf_helpers.h>
#include <stdbool.h>

#include "bpf/utils/common.h"
#include "bpf/utils/packet_context.h"
#include "bpf/utils/pdr.h"

// True when ctx ingressed on the buffer injection veth.
static __always_inline bool
frame_is_reinjected(struct __ctx_buff *ctx)
{
	__u32 buffer = buffer_veth_ifindex();

	return buffer != 0 && ctx_ingress_ifindex(ctx) == buffer;
}

// Largest capturable L3 packet.
#define DL_BUFFER_MAX_PKT 9000

// Smallest capturable L3 packet: the bare IPv4 header.
#define DL_BUFFER_MIN_PKT 20

/* Scratch slack so the length clamp and pointer arithmetic verify. */
#define DL_BUFFER_SCRATCH_PAD 8

/* One record: the 16-byte header followed by the packet. */
struct dl_buffer_hdr {
	__u64 local_seid;
	__u16 pdr_id;
	__u16 len;
	__u8 qfi;
	__u8 family; /* 4 or 6 */
	__u16 pad;
};

struct dl_buffer_scratch {
	struct dl_buffer_hdr hdr;
	__u8 payload[DL_BUFFER_MAX_PKT];
	__u8 pad[DL_BUFFER_SCRATCH_PAD];
};

/* 2 MiB ring buffer carrying whole packets; must be a power of two >= PAGE_SIZE. */
struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(key, 0);
	__uint(value, 0);
	__uint(max_entries, 2 * 1024 * 1024);
} dl_buffer_map SEC(".maps");

/* Per-CPU-indexed regular ARRAY; the Go loader sets max_entries to the CPU count. */
struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__type(key, __u32);
	__type(value, struct dl_buffer_scratch);
	__uint(max_entries, 1);
} dl_buffer_scratch SEC(".maps");

/* Capture counters, kept separate from drop reasons. */
struct dl_buffer_counters {
	__u64 captured;
	__u64 ring_full;
	__u64 too_large;
	__u64 gso;
};

struct {
	__uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
	__type(key, __u32);
	__type(value, struct dl_buffer_counters);
	__uint(max_entries, 1);
} dl_buffer_counters_map SEC(".maps");

enum l3_capture_result {
	L3_CAPTURED = 0,
	L3_CAPTURE_GSO,
	L3_CAPTURE_TOO_LARGE,
	L3_CAPTURE_RING_FULL,
	L3_CAPTURE_FAILED,
};

static __always_inline enum l3_capture_result
l3_capture(struct packet_context *ctx, void *ring, struct dl_buffer_hdr hdr,
	   const void *l3)
{
	if (frame_is_merged(ctx))
		return L3_CAPTURE_GSO;

	__u32 len = ctx_len_from(ctx->ctx_buff, ctx->data_end, l3);

	__be16 ip_len = 0;
	const __u32 l3_off = ctx_frame_offset(ctx->ctx_buff, l3);
	if (ctx_load_bytes(ctx->ctx_buff,
			   l3_off + (hdr.family == 4 ? 2 : 4), &ip_len,
			   sizeof(ip_len)) < 0)
		return L3_CAPTURE_FAILED;

	__u32 true_len = bpf_ntohs(ip_len);
	if (hdr.family != 4)
		true_len += sizeof(struct ipv6hdr);
	if (true_len < len)
		len = true_len;

	// Two-sided clamp to help the verifier.
	const bool too_large = len > DL_BUFFER_MAX_PKT;
	if (len > DL_BUFFER_MAX_PKT)
		len = DL_BUFFER_MAX_PKT;
	if (len < DL_BUFFER_MIN_PKT)
		len = DL_BUFFER_MIN_PKT;

	if (too_large)
		return L3_CAPTURE_TOO_LARGE;

	const __u32 cpu = bpf_get_smp_processor_id();
	struct dl_buffer_scratch *s =
		bpf_map_lookup_elem(&dl_buffer_scratch, &cpu);
	if (!s)
		return L3_CAPTURE_FAILED;

	hdr.len = len;
	s->hdr = hdr;

	if (ctx_load_bytes(ctx->ctx_buff, ctx_frame_offset(ctx->ctx_buff, l3),
			   s->payload, len) < 0)
		return L3_CAPTURE_FAILED;

	if (bpf_ringbuf_output(ring, s, sizeof(s->hdr) + len, 0) != 0)
		return L3_CAPTURE_RING_FULL;

	return L3_CAPTURED;
}

/* Copy the L3 packet at l3 into the ring buffer, prefixed by the session identity. */
static __always_inline bool dl_buffer_capture(struct packet_context *ctx,
					      __u64 seid, __u32 pdr_id,
					      __u8 qfi, const void *l3,
					      __u8 family)
{
	const __u32 zero = 0;
	struct dl_buffer_counters *ctrs =
		bpf_map_lookup_elem(&dl_buffer_counters_map, &zero);

	const struct dl_buffer_hdr hdr = {
		.local_seid = seid,
		.pdr_id = pdr_id,
		.qfi = qfi,
		.family = family,
	};

	switch (l3_capture(ctx, &dl_buffer_map, hdr, l3)) {
	case L3_CAPTURED:
		if (ctrs)
			ctrs->captured++;
		return true;
	case L3_CAPTURE_GSO:
		if (ctrs)
			ctrs->gso++;
		return false;
	case L3_CAPTURE_TOO_LARGE:
		if (ctrs)
			ctrs->too_large++;
		return false;
	case L3_CAPTURE_RING_FULL:
		if (ctrs)
			ctrs->ring_full++;
		return false;
	case L3_CAPTURE_FAILED:
		break;
	}

	return false;
}

struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(key, 0);
	__uint(value, 0);
	__uint(max_entries, 1024 * 1024);
} cp_delivery_map SEC(".maps");

static __always_inline bool cp_deliver(struct packet_context *ctx, __u64 seid)
{
	const void *l3 = ctx->ip4 ? (const void *)ctx->ip4 :
				    (const void *)ctx->ip6;
	if (!l3)
		return false;

	const struct dl_buffer_hdr hdr = {
		.local_seid = seid,
		.family = ctx->ip4 ? 4 : 6,
	};

	return l3_capture(ctx, &cp_delivery_map, hdr, l3) == L3_CAPTURED;
}
