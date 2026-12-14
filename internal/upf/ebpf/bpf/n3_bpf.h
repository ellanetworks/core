/**
 * Copyright 2023 Edgecom LLC
 * SPDX-FileCopyrightText: Ella Networks Inc.
 *
 * SPDX-License-Identifier: Apache-2.0
 *
 * Modified by Ella Networks.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

#pragma once

#include <linux/bpf.h>
#include <linux/errno.h>
#include <bpf/bpf_helpers.h>

#include "bpf/utils/common.h"
#include "bpf/utils/routing.h"
#include "bpf/utils/trace.h"
#include "bpf/utils/profiling.h"
#include "bpf/utils/flow.h"
#include "bpf/utils/gtpu_frag.h"
#include "bpf/utils/gtp.h"
#include "bpf/utils/tailcall.h"
#include "bpf/utils/pdr.h"
#include "bpf/utils/pdr_maps.h"
#include "bpf/utils/qer.h"
#include "bpf/utils/sdf.h"
#include "bpf/utils/sdf_classifier.h"
#include "bpf/utils/urr.h"
#include "bpf/utils/statistics.h"
#include "bpf/utils/rs_event.h"
#include "bpf/utils/nocp.h"
#include "bpf/utils/ringbuf_lost.h"
#include "bpf/utils/dl_buffer.h"

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__type(key, __u32);
	__type(value, struct pdr_info);
	__uint(max_entries, PDR_MAP_UPLINK_SIZE);
	__uint(map_flags, BPF_F_NO_PREALLOC | BPF_F_RDONLY_PROG);
} pdrs_uplink SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
	__type(key, __u32);
	__type(value, struct route_stat);
	__uint(max_entries, 1);
} uplink_route_stats SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
	__type(key, __u32);
	__type(value, struct upf_statistic);
	__uint(max_entries, 1);
} uplink_statistics SEC(".maps");

/* Stashes the uplink PDR across the local-switch tail call, which
 * otherwise loses the stack (and the pdr pointer) it was on. */
struct {
	__uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
	__type(key, __u32);
	__type(value, struct pdr_info);
	__uint(max_entries, 1);
} local_switch_ul_pdr SEC(".maps");

/* Forward declarations: n6_bpf.h defines these, but local_switch_to_ue
 * references them and n3_bpf.h may be processed first by clang-tidy. */
enum ctx_action send_to_gtp_tunnel(struct packet_context *ctx,
				   const struct far_info *far,
				   __u8 tos, __u8 qfi, __u64 seid);

/*
 * fe80::/10 is rejected, so a future link-local-sourced feature (NS/NA proxy,
 * stateless DHCPv6) must be intercepted before this, as RS already is. IPv4 and
 * IPv6 use separate return paths to avoid a verifier ip4/ip6 state merge.
 */
static __always_inline bool source_allowed(struct packet_context *ctx,
					   const struct pdr_info *pdr)
{
	if (ctx->ip4) {
		__u32 ue4 = ipv4_from_mapped(&pdr->ue_ipv4);
		if (ue4 == 0)
			return false;

		__u32 src = ctx->ip4->saddr;
		if (src == ue4)
			return true;

		struct framed_ip4_key fk = { .prefixlen = 32, .addr = src };
		__u32 *owner = bpf_map_lookup_elem(&framed_downlink_ip4, &fk);
		return owner && *owner == ue4;
	}

	if (ctx->ip6) {
		const struct in6_addr *src = &ctx->ip6->saddr;
		if (src->in6_u.u6_addr8[0] == 0xfe &&
		    (src->in6_u.u6_addr8[1] & 0xc0) == 0x80)
			return false;

		if ((pdr->ue_ipv6.in6_u.u6_addr32[0] |
		     pdr->ue_ipv6.in6_u.u6_addr32[1]) == 0)
			return false;

		if (match_ipv6_prefix(&pdr->ue_ipv6, 64, src) == 1)
			return true;

		struct framed_ip6_key fk = { .prefixlen = 128 };
		fk.addr = *src;
		struct in6_addr *owner =
			bpf_map_lookup_elem(&framed_downlink_ip6, &fk);
		/* /64: owner is a /64 downlink key, robust even if ue_ipv6 is a full address */
		return owner &&
		       match_ipv6_prefix(owner, 64, &pdr->ue_ipv6) == 1;
	}

	return false;
}

/* try_local_switch looks up the inner destination address in the downlink
 * PDR maps. Returns the matching downlink PDR, or NULL if the destination is
 * not a local UE. Mirrors the lookup in handle_n6_packet_ipv4/ipv6, including
 * framed-route fallback (TS 29.244 §5.16). */
static __always_inline struct pdr_info *
try_local_switch(struct packet_context *ctx)
{
	if (ctx->ip4) {
		__u32 daddr = ctx->ip4->daddr;

		struct pdr_info *dl_pdr =
			bpf_map_lookup_elem(&pdrs_downlink_ip4, &daddr);
		if (dl_pdr)
			return dl_pdr;

		struct framed_ip4_key fk = { .prefixlen = 32, .addr = daddr };
		__u32 *ue_ip = bpf_map_lookup_elem(&framed_downlink_ip4, &fk);
		if (ue_ip)
			return bpf_map_lookup_elem(&pdrs_downlink_ip4, ue_ip);

		return NULL;
	}

	if (ctx->ip6) {
		struct in6_addr prefix = ctx->ip6->daddr;
		__builtin_memset(((void *)&prefix) + 8, 0, 8);

		struct pdr_info *dl_pdr =
			bpf_map_lookup_elem(&pdrs_downlink_ip6, &prefix);
		if (dl_pdr)
			return dl_pdr;

		struct framed_ip6_key fk = { .prefixlen = 128,
					     .addr = ctx->ip6->daddr };
		struct in6_addr *ue_prefix =
			bpf_map_lookup_elem(&framed_downlink_ip6, &fk);
		if (ue_prefix)
			return bpf_map_lookup_elem(&pdrs_downlink_ip6,
						   ue_prefix);

		return NULL;
	}

	return NULL;
}

static __always_inline enum ctx_action
enforce_uplink_qer(struct packet_context *ctx, __u64 seid, __u32 qer_id,
		   const struct qer_info *qer, __u64 size)
{
	if (qer->ul_gate_status != GATE_STATUS_OPEN)
		return drop_with(ctx, UPF_DROP_QER_GATE_CLOSED);

	enum qer_result result =
		limit_qer_rate(seid, qer_id, qer, size, QER_UPLINK);
	if (result == QER_METER_MISSING)
		return drop_with(ctx, UPF_DROP_QER_METER_MISSING);
	if (result == QER_RATE_LIMITED)
		return drop_with(ctx, UPF_DROP_QER_RATE_LIMIT);

	return CTX_ACT_OK;
}

static __always_inline enum ctx_action
local_switch_to_ue(struct packet_context *ctx, const struct pdr_info *dl_pdr,
		   const struct pdr_info *ul_pdr)
{
	const struct classifier_query *sel = select_downlink(ctx, dl_pdr, 0);
	if (!sel)
		return abort_with(ctx, UPF_DROP_INTERNAL_MAP_LOOKUP_FAILED);

	traffic_class_mark(sel->target.qer.class_id, sel->target.far.radio_id,
			   TRAFFIC_CLASS_DOWNLINK);

	ctx->interface = INTERFACE_N6;

	if (sel->target.qer.dl_gate_status != GATE_STATUS_OPEN) {
		return drop_with(ctx, UPF_DROP_QER_GATE_CLOSED);
	}
	if (sel->target.far.action & (FAR_BUFF | FAR_NOCP)) {
		struct nocp notif = { .local_seid = sel->seid,
				      .pdr_id = sel->target.pdr_id,
				      .qfi = sel->target.qer.qfi };
		ringbuf_submit(&nocp_map, &notif, sizeof(struct nocp),
			       RINGBUF_NOCP);

		dl_buffer_capture(ctx, sel->seid, sel->target.pdr_id,
				  sel->target.qer.qfi,
				  ctx->ip4 ? (const void *)ctx->ip4 :
					     (const void *)ctx->ip6,
				  ctx->ip4 ? 4 : 6);

		return drop_with(ctx, UPF_DROP_NOCP_BUFFER);
	}
	if (!(sel->target.far.action & FAR_FORW)) {
		return drop_with(ctx, UPF_DROP_FAR_NO_FORWARD);
	}
	if (!(sel->target.far.outer_header_creation &
	      (OHC_GTP_U_UDP_IPv4 | OHC_GTP_U_UDP_IPv6))) {
		return drop_with(ctx, UPF_DROP_FAR_NO_ENCAP);
	}
	if (frame_is_merged(ctx)) {
		return drop_with(ctx, UPF_DROP_ENCAP_GSO);
	}

	const __u64 billed_bytes = urr_packet_len(ctx);
	if (!billed_bytes)
		return drop_with(ctx, UPF_DROP_MALFORMED_HEADER);

	{
		enum ctx_action sdf_verdict =
			match_sdf_filters(ctx, sel->filter_map_index);
		if (sdf_verdict == CTX_ACT_DROP) {
			account_flow(ctx, n3_ifindex, sel->imsi,
				     ctx->ip4 ? IPV4 : IPV6, FLOW_DOWNLINK,
				     DROP);
			return drop_reported(ctx, UPF_DROP_SDF_FILTER);
		}
	}

	{
		__u32 mtu_len = 0;
		int encap_size = (sel->target.far.outer_header_creation &
				  OHC_GTP_U_UDP_IPv6) ?
					 GTP_ENCAP_SIZE_IPV6 :
					 GTP_ENCAP_SIZE_IPV4;
		if (sel->target.far.outer_header_creation & OHC_NO_PSC)
			encap_size -= GTP_PSC_EXT_SIZE;
		long mtu_ret = 0;
		if (!(sel->target.far.outer_header_creation & OHC_TO_CP))
			mtu_ret = bpf_check_mtu(ctx->ctx_buff, n3_mtu_ifindex(),
						&mtu_len, encap_size, 0);
		if (mtu_ret < 0)
			return abort_with(ctx, UPF_DROP_INTERNAL_MTU_CHECK_FAILED);
		if (mtu_ret > 0 &&
		    !(ctx->ip4 ? downlink_fragments_outer_ipv4(ctx->ip4) :
				 ctx->ip6 && downlink_fragments_outer_ipv6(
						     ctx->ip6,
						     mtu_len - encap_size))) {
			return drop_with(ctx, UPF_DROP_MTU_EXCEEDED);
		}
	}

	enum qer_result result = limit_qer_rate(
		sel->seid, sel->target.qer_id, &sel->target.qer, billed_bytes,
		QER_DOWNLINK);
	if (result == QER_METER_MISSING)
		return drop_with(ctx, UPF_DROP_QER_METER_MISSING);
	if (result == QER_RATE_LIMITED)
		return drop_with(ctx, UPF_DROP_QER_RATE_LIMIT);

	__u8 tos = tlm_dscp(&sel->target.far);
	const __u64 frame_bytes = ctx_full_len(ctx->ctx_buff);

	account_flow(ctx, n3_ifindex, sel->imsi, ctx->ip4 ? IPV4 : IPV6,
		     FLOW_DOWNLINK, ALLOW);

	enum ctx_action tunnel_ret = send_to_gtp_tunnel(
		ctx, &sel->target.far, tos, sel->target.qer.qfi, sel->seid);

	if (ctx_action_forwards(tunnel_ret)) {
		ctx->statistics->byte_counter.bytes += frame_bytes;
		const __u64 now = bpf_ktime_get_boot_ns();
		update_urr_bytes(ctx, sel->seid, sel->target.urr_id,
				 billed_bytes, now, URR_DOWNLINK);
		update_urr_bytes(ctx, ul_pdr->local_seid, ul_pdr->urr_id,
				 billed_bytes, now, URR_UPLINK);
		traffic_class_bill(billed_bytes);
		traffic_class_forward(ul_pdr->qer.class_id,
				      TRAFFIC_CLASS_UPLINK, billed_bytes);
		radio_forward(ul_pdr->radio_id, TRAFFIC_CLASS_UPLINK,
			      billed_bytes);
	}

	return tunnel_ret;
}

#define RELAY_IP6_HEAD_LEN 8

#if CTX_L4_CSUM_VIA_HELPERS
static __always_inline long relay_csum_teid(struct packet_context *ctx,
					    __u32 csum_off, __u16 old_check,
					    __u32 old_teid, __u32 new_teid)
{
	if (old_teid == new_teid)
		return 0;

	if (old_check != 0)
		return ctx_l4_csum_replace(ctx->ctx_buff, csum_off, old_teid,
					   new_teid, 4 | BPF_F_MARK_MANGLED_0);

	__s64 diff = bpf_csum_diff((__be32 *)&old_teid, sizeof(old_teid),
				   (__be32 *)&new_teid, sizeof(new_teid), 0);
	if (diff < 0)
		return -1;

	ctx_csum_update(ctx->ctx_buff, (__wsum)diff);

	return 0;
}

static __always_inline long relay_csum_ip4(struct packet_context *ctx,
					   __u16 old_check, __u32 old_saddr,
					   __u32 new_saddr, __u32 old_daddr,
					   __u32 new_daddr, __u32 old_teid,
					   __u32 new_teid)
{
	const __u32 csum_off =
		ctx_frame_offset(ctx->ctx_buff, &ctx->udp->check);
	long err = 0;

	if (old_saddr != new_saddr)
		err |= ctx_l4_csum_replace(ctx->ctx_buff, csum_off, old_saddr,
					   new_saddr,
					   4 | BPF_F_PSEUDO_HDR |
						   BPF_F_MARK_MANGLED_0);

	if (old_daddr != new_daddr)
		err |= ctx_l4_csum_replace(ctx->ctx_buff, csum_off, old_daddr,
					   new_daddr,
					   4 | BPF_F_PSEUDO_HDR |
						   BPF_F_MARK_MANGLED_0);

	err |= relay_csum_teid(ctx, csum_off, old_check, old_teid, new_teid);

	return err;
}

struct relay_addr_pair {
	struct in6_addr saddr;
	struct in6_addr daddr;
};

static __always_inline long relay_csum_ip6(struct packet_context *ctx,
					   __u16 old_check,
					   const struct in6_addr *old_saddr,
					   const struct in6_addr *old_daddr,
					   const struct far_info *far,
					   __u32 old_teid, __u32 new_teid,
					   const __u8 *old_head,
					   const __u8 *new_head)
{
	const __u32 csum_off =
		ctx_frame_offset(ctx->ctx_buff, &ctx->udp->check);

	__s64 head_diff = bpf_csum_diff((__be32 *)old_head, RELAY_IP6_HEAD_LEN,
					(__be32 *)new_head, RELAY_IP6_HEAD_LEN,
					0);
	if (head_diff < 0)
		return -1;

	ctx_csum_update(ctx->ctx_buff, (__wsum)head_diff);

	struct relay_addr_pair old_addrs;
	struct relay_addr_pair new_addrs;

	old_addrs.saddr = *old_saddr;
	old_addrs.daddr = *old_daddr;
	new_addrs.saddr = far->localip;
	new_addrs.daddr = far->remoteip;

	__s64 diff = bpf_csum_diff((__be32 *)&old_addrs, sizeof(old_addrs),
				   (__be32 *)&new_addrs, sizeof(new_addrs), 0);
	if (diff < 0)
		return -1;

	const __u64 to = (__u64)(__u32)diff;

	long err = ctx_l4_csum_replace(ctx->ctx_buff, csum_off, 0, to,
				       BPF_F_PSEUDO_HDR | BPF_F_IPV6 |
					       BPF_F_MARK_MANGLED_0);
	if (err == -EINVAL)
		err = ctx_l4_csum_replace(ctx->ctx_buff, csum_off, 0, to,
					  BPF_F_PSEUDO_HDR |
						  BPF_F_MARK_MANGLED_0);

	err |= relay_csum_teid(ctx, csum_off, old_check, old_teid, new_teid);

	return err;
}
#endif

static __always_inline enum ctx_action
relay_forwarded_gtp(struct packet_context *ctx, const struct pdr_info *pdr)
{
	const struct far_info *far = &pdr->far;

	if (!(far->action & FAR_FORW))
		return drop_with(ctx, UPF_DROP_FAR_NO_FORWARD);

	if (!ctx->gtp || !ctx->udp)
		return drop_with(ctx, UPF_DROP_MALFORMED_GTP);

	if (frame_is_merged(ctx))
		return drop_with(ctx, UPF_DROP_ENCAP_GSO);

	const __u32 key = 0;
	struct route_stat *route_statistic =
		bpf_map_lookup_elem(&uplink_route_stats, &key);
	if (!route_statistic)
		return abort_with(ctx, UPF_DROP_INTERNAL_MAP_LOOKUP_FAILED);

	const __u32 old_teid = ctx->gtp->teid;
	const __u32 new_teid = bpf_htonl(far->teid);
	const __u16 old_check = ctx->udp->check;

	ctx->interface = INTERFACE_N6;

	if (ctx->ip4 && (far->outer_header_creation & OHC_GTP_U_UDP_IPv4)) {
		struct iphdr *ip4 = ctx->ip4;
		__u8 *ip4_bytes = (__u8 *)ip4;

		const __u32 old_saddr = ip4->saddr;
		const __u32 old_daddr = ip4->daddr;
		const __u16 old_tos_word = *(__u16 *)ip4_bytes;
		const __u16 old_ttl_word = *(__u16 *)(ip4_bytes + 8);
		const __u32 new_saddr = ipv4_from_mapped(&far->localip);
		const __u32 new_daddr = ipv4_from_mapped(&far->remoteip);

		ctx->gtp->teid = new_teid;
		ip4->saddr = new_saddr;
		ip4->daddr = new_daddr;
		ip4->ttl = GTP_OUTER_TTL;

		if (far->transport_level_marking != 0)
			ip4->tos = tlm_dscp(far) | (ip4->tos & TOS_ECN_MASK);

		ip4->check = ipv4_csum_update_u16(ip4->check, old_tos_word,
						  *(__u16 *)ip4_bytes);
		ip4->check = ipv4_csum_update_u16(ip4->check, old_ttl_word,
						  *(__u16 *)(ip4_bytes + 8));
		ip4->check = ipv4_csum_update_u32(ip4->check, old_saddr,
						  new_saddr);
		ip4->check = ipv4_csum_update_u32(ip4->check, old_daddr,
						  new_daddr);

#if CTX_L4_CSUM_VIA_HELPERS
		if (relay_csum_ip4(ctx, old_check, old_saddr, new_saddr,
				   old_daddr, new_daddr, old_teid,
				   new_teid) != 0)
			return abort_with(ctx, UPF_DROP_INTERNAL_CSUM_FAILED);

		if (context_reinit(ctx, ctx_data(ctx->ctx_buff),
				   ctx_data_end(ctx->ctx_buff)) != 0 ||
		    !ctx->ip4)
			return abort_with(ctx, UPF_DROP_MALFORMED_HEADER);
#else
		if (old_check != 0) {
			struct udphdr *udp = ctx->udp;

			udp->check = ipv4_csum_update_u32(udp->check, old_saddr,
							  new_saddr);
			udp->check = ipv4_csum_update_u32(udp->check, old_daddr,
							  new_daddr);
			udp->check = ipv4_csum_update_u32(udp->check, old_teid,
							  new_teid);

			if (udp->check == 0)
				udp->check = 0xFFFF;
		}
#endif

		ctx->statistics->packet_counters.tx++;

		upf_printk("upf: relay forwarded gtp [ %pI4 -> %pI4 ]",
			   &ctx->ip4->saddr, &ctx->ip4->daddr);

		return route_ipv4(ctx, route_statistic, false, false);
	}

	if (ctx->ip6 && (far->outer_header_creation & OHC_GTP_U_UDP_IPv6)) {
		struct ipv6hdr *ip6 = ctx->ip6;

		const struct in6_addr old_saddr = ip6->saddr;
		const struct in6_addr old_daddr = ip6->daddr;
#if CTX_L4_CSUM_VIA_HELPERS
		__u8 old_head[RELAY_IP6_HEAD_LEN];
		__u8 new_head[RELAY_IP6_HEAD_LEN];

		__builtin_memcpy(old_head, ip6, sizeof(old_head));
#endif

		ctx->gtp->teid = new_teid;
		ip6->saddr = far->localip;
		ip6->daddr = far->remoteip;
		ip6->hop_limit = GTP_OUTER_TTL;

		if (far->transport_level_marking != 0) {
			const __u8 old_tc = (ip6->priority << 4) |
					    (ip6->flow_lbl[0] >> 4);
			const __u8 tc = tlm_dscp(far) | (old_tc & TOS_ECN_MASK);

			ip6->priority = tc >> 4;
			ip6->flow_lbl[0] = ((tc & 0x0f) << 4) |
					   (ip6->flow_lbl[0] & 0x0f);
		}

#if CTX_L4_CSUM_VIA_HELPERS
		__builtin_memcpy(new_head, ip6, sizeof(new_head));

		if (relay_csum_ip6(ctx, old_check, &old_saddr, &old_daddr, far,
				   old_teid, new_teid, old_head,
				   new_head) != 0)
			return abort_with(ctx, UPF_DROP_INTERNAL_CSUM_FAILED);

		if (context_reinit(ctx, ctx_data(ctx->ctx_buff),
				   ctx_data_end(ctx->ctx_buff)) != 0 ||
		    !ctx->ip6)
			return abort_with(ctx, UPF_DROP_MALFORMED_HEADER);
#else
		if (old_check != 0) {
			struct udphdr *udp = ctx->udp;

			udp->check = ipv4_csum_update_u32(udp->check, old_teid,
							  new_teid);

#pragma unroll
			for (int i = 0; i < 4; i++) {
				udp->check = ipv4_csum_update_u32(
					udp->check,
					old_saddr.in6_u.u6_addr32[i],
					far->localip.in6_u.u6_addr32[i]);
				udp->check = ipv4_csum_update_u32(
					udp->check,
					old_daddr.in6_u.u6_addr32[i],
					far->remoteip.in6_u.u6_addr32[i]);
			}

			if (udp->check == 0)
				udp->check = 0xFFFF;
		}
#endif

		ctx->statistics->packet_counters.tx++;

		upf_printk("upf: relay forwarded gtp [ %pI6c -> %pI6c ]",
			   &ctx->ip6->saddr, &ctx->ip6->daddr);

		return route_ipv6(ctx, route_statistic, false, false);
	}

	return drop_with(ctx, UPF_DROP_FAR_UNSUPPORTED);
}

static __always_inline enum ctx_action
handle_gtp_packet(struct packet_context *ctx)
{
	if (!ctx->gtp) {
		upf_printk("upf: unexpected packet context. no gtp header");
		return DEFAULT_CTX_ACTION;
	}

	__u32 teid = bpf_htonl(ctx->gtp->teid);

	/* Lookup uplink session using the TEID */
	PROFILE_START(PROF_N3_PDR_LOOKUP);
	struct pdr_info *pdr = bpf_map_lookup_elem(&pdrs_uplink, &teid);
	PROFILE_END(PROF_N3_PDR_LOOKUP);
	if (!pdr) {
		/* No PDU session for this TEID: discard the G-PDU and, for a non-zero
		 * TEID, return a GTP-U Error Indication to the sender over the same
		 * IP transport (TS 29.281 §7.3.1). */
		if (ctx->gtp->teid != 0 &&
		    !frame_is_reassembled(ctx->ctx_buff)) {
			return gtpu_control_tail_call(ctx);
		}

		upf_printk("upf: no uplink PDR for teid:%d, discarding", teid);
		return drop_with(ctx, UPF_DROP_NO_UPLINK_SESSION);
	}

	__u32 urr_id = pdr->urr_id;
	__u8 outer_header_removal = pdr->outer_header_removal;

	traffic_class_mark(pdr->qer.class_id, pdr->radio_id,
			   TRAFFIC_CLASS_UPLINK);

	struct far_info *far = &pdr->far;
	__u32 qer_id = pdr->qer_id;
	__u32 rule_pdr_id = 0;

	if (pdr->forwarding)
		return relay_forwarded_gtp(ctx, pdr);

	if (!ctx_select_ni(ctx, pdr->ni_id))
		return abort_with(ctx, UPF_DROP_INTERNAL_MAP_LOOKUP_FAILED);

	ctx->routing_ifindex =
		instance_routing_ifindex(ctx->ni_id, ctx->routing_ifindex);

	/* GTP-to-GTP forwarding (N9, S5/S8) is not supported: the frame would
	 * leave with a stale outer UDP checksum over rewritten addresses, and
	 * would bypass the SDF and anti-spoof checks the decap path runs. Only
	 * an indirect forwarding tunnel, marked above, relays. */
	if (far->outer_header_creation &
	    (OHC_GTP_U_UDP_IPv4 | OHC_GTP_U_UDP_IPv6))
		return drop_with(ctx, UPF_DROP_FAR_UNSUPPORTED);

	PROFILE_START(PROF_N3_MTU_CHECK);
	__u32 mtu_len = 0;
	__u32 decap_no_vlan = gtp_decap_size_no_vlan(ctx);
	if (decap_no_vlan == 0) {
		PROFILE_END(PROF_N3_MTU_CHECK);
		return abort_with(ctx, UPF_DROP_MALFORMED_GTP);
	}
	/* The same span remove_gtp_header strips: the input tag goes with the
	 * outer headers, and an output tag is added back. Both terms are 0 on
	 * TCX, where tags are out of band. */
	int decap_size = (int)decap_no_vlan +
			 (CTX_INBAND_VLAN && ctx->vlan ? (int)sizeof(struct vlan_hdr) : 0) -
			 (CTX_INBAND_VLAN && ctx_n6_vlan(ctx) ? (int)sizeof(struct vlan_hdr) : 0);
	long ret = bpf_check_mtu(ctx->ctx_buff, ctx_n6_ifindex(ctx), &mtu_len,
				 -decap_size, 0);
	PROFILE_END(PROF_N3_MTU_CHECK);
	if (ret < 0) {
		return abort_with(ctx, UPF_DROP_INTERNAL_MTU_CHECK_FAILED);
	}
	/* Acted on after decapsulation. Here ctx still describes the transport
	 * header, so DF and the address family are the gNB's, not the
	 * subscriber's, and neither can be read yet. */
	const bool inner_exceeds_n6_mtu = ret > 0;

	ctx->interface = INTERFACE_N3;

	upf_printk("upf: far action:%d outer_header_creation:%d", far->action,
		   far->outer_header_creation);
	if (!(far->action & FAR_FORW)) {
		return drop_with(ctx, UPF_DROP_FAR_NO_FORWARD);
	}

	/* Decap would strip the first datagram's outer headers and leave the
	 * rest in the payload as intact GTP-U. */
	if (frame_is_merged(ctx)) {
		upf_printk("upf: merged frame on the decap path, dropping");
		return drop_with(ctx, UPF_DROP_DECAP_GSO);
	}

	upf_printk("upf: session for teid:%d outer_header_removal:%d", teid,
		   outer_header_removal);
	PROFILE_START(PROF_N3_GTP_MANIP);
	if (outer_header_removal == OHR_GTP_U_UDP_IPv4 ||
	    outer_header_removal == OHR_GTP_U_UDP_IPv6 ||
	    outer_header_removal == OHR_GTP_U_UDP_IP) {
		long result = remove_gtp_header(ctx, outer_header_removal);
		if (result) {
			PROFILE_END(PROF_N3_GTP_MANIP);
			upf_printk(
				"upf: handle_gtp_packet: can't remove gtp header: %d",
				result);
			return abort_reported(ctx, UPF_DROP_INTERNAL_DECAP_FAILED);
		}

		/* Before anything reads ports. Not in parse_ip4, which the
		 * tunnel transport also uses. */
		frag_resolve4(ctx);

		/* For match_sdf_filters. */
		if (ctx->ip4 || ctx->ip6)
			parse_l4(ctx->l4_proto, ctx);

		/* The RA is built in Go and injected through the veth path.
		 *
		 * At l3_hdr_len from ctx->ip6: an egress VLAN tag and a chain
		 * both move the ICMPv6 header. */
		if (ctx->ip6 && ctx->l4_proto == IPPROTO_ICMPV6 &&
		    !ctx->l4_unavailable) {
			const __u32 ip6_off =
				ctx_frame_offset(ctx->ctx_buff, ctx->ip6);
			const __u32 icmp6_off = ip6_off + ctx->l3_hdr_len;
			__u8 icmp6_type;

			if (ctx_load_bytes(ctx->ctx_buff, icmp6_off,
					   &icmp6_type, sizeof(icmp6_type)) ==
				    0 &&
			    icmp6_type == ICMPV6_TYPE_ROUTER_SOLICITATION) {
				const __s32 icmp_len =
					rs_icmp_len(ctx->ip6, ctx->l3_hdr_len);
				__u8 icmp6_code;

				if (rs_has_frag_hdr(ctx, ip6_off) ||
				    ctx->ip6->hop_limit != RS_HOP_LIMIT ||
				    icmp_len < RS_HDR_LEN ||
				    icmp_len > RS_MSG_MAX ||
				    ctx_load_bytes(ctx->ctx_buff, icmp6_off + 1,
						   &icmp6_code,
						   sizeof(icmp6_code)) < 0 ||
				    icmp6_code != 0 ||
				    rs_event_submit(ctx->ctx_buff, teid,
						    ip6_off, icmp6_off,
						    (__u32)icmp_len) < 0) {
					upf_printk(
						"upf: invalid RS for teid:%d",
						teid);
					PROFILE_END(PROF_N3_GTP_MANIP);
					return drop_with(ctx,
							 UPF_DROP_RS_INVALID);
				}
				upf_printk("upf: RS detected for teid:%d",
					   teid);
				PROFILE_END(PROF_N3_GTP_MANIP);
				return drop_with(ctx,
						 UPF_DROP_RS_INTERCEPTED);
			}
		}

		/* after RS interception, inside the decap branch — both load-bearing */
		if (!source_allowed(ctx, pdr)) {
			upf_printk("upf: uplink source spoof drop teid:%d",
				   teid);
			PROFILE_END(PROF_N3_GTP_MANIP);
			return drop_with(ctx, ctx->ip6 ?
						      UPF_DROP_SOURCE_SPOOF_IPV6 :
						      UPF_DROP_SOURCE_SPOOF_IPV4);
		}

		/* Deferred from the MTU check above, which ran before
		 * decapsulation. The subscriber's packet is in the context now,
		 * so DF and the family are its own.
		 *
		 * The packet is dropped either way — the datapath does not
		 * fragment. DF clear keeps its own reason because a router that
		 * did fragment would have delivered it, which is worth telling
		 * apart from a packet whose sender asked for this. No ICMP is
		 * generated: reaching the UE means building the error from this
		 * header and encapsulating it into the session's downlink
		 * tunnel, which this path cannot do. */
		if (inner_exceeds_n6_mtu) {
			upf_printk("upf: n3 inner packet exceeds n6 mtu");

			if (ctx->ip4 &&
			    (ctx->ip4->frag_off & bpf_htons(0x4000)) == 0)
				return drop_with(ctx, UPF_DROP_DF_NOT_SET);

			return drop_with(ctx, UPF_DROP_MTU_EXCEEDED);
		}

		/* After source_allowed: a spoofed address must not be able to
		 * plant an entry. Uplink is not translated until routing, so
		 * the header still holds the addresses the next fragment will
		 * carry. */
		if (ctx->is_fragment && ctx->ip4 && !ctx->l4_unavailable &&
		    !ctx->frag_recovered)
			frag_record4(ctx->ip4, ctx->ip4->saddr, ctx->ip4->daddr,
				     ctx->l4_sport, ctx->l4_dport);

		frag_record6(ctx);
	}
	PROFILE_END(PROF_N3_GTP_MANIP);

	const __u64 billed_bytes = urr_packet_len(ctx);
	if (!billed_bytes)
		return drop_with(ctx, UPF_DROP_MALFORMED_HEADER);

	/* Without decapsulation the context still holds the tunnel headers,
	 * whose addresses and ports are the UPF's and its peer's. */
	if (!ctx->gtp) {
		/* No policy is evaluable against an unwalkable chain, and the
		 * session is known by now (RFC 7112 §5). */
		if (ctx->exthdr_invalid) {
			upf_printk("upf: uplink unparsable exthdr chain teid:%d",
				   teid);
			account_flow(ctx, ctx_n6_ifindex(ctx), pdr->imsi, IPV6, FLOW_UPLINK, DROP);
			return drop_with(ctx, UPF_DROP_EXTHDR_INVALID);
		}

		PROFILE_START(PROF_N3_SDF_FILTER);
		enum ctx_action sdf_verdict =
			match_sdf_filters(ctx, pdr->filter_map_index);
		const bool classified =
			pdr->flags & (PDR_F_SDF | PDR_F_FALLBACK);
		if (sdf_verdict != CTX_ACT_DROP && !classified &&
		    pdr->qfi && pdr->qfi != ctx->qfi) {
			set_drop_reason(ctx, UPF_DROP_BEARER_BINDING);
			sdf_verdict = CTX_ACT_DROP;
		} else if (sdf_verdict != CTX_ACT_DROP && classified) {
			const struct classifier_query *sel =
				select_uplink(ctx, pdr, teid);
			if (!sel) {
				sdf_verdict = CTX_ACT_DROP;
			} else if (sel->target.pdr_id) {
				rule_pdr_id = sel->target.pdr_id;
				qer_id = sel->target.qer_id;
				urr_id = sel->target.urr_id;
				traffic_class_reclass(sel->target.qer.class_id);

				enum ctx_action qer_verdict = enforce_uplink_qer(
					ctx, pdr->local_seid, qer_id,
					&sel->target.qer, billed_bytes);
				if (qer_verdict != CTX_ACT_OK) {
					PROFILE_END(PROF_N3_SDF_FILTER);
					return qer_verdict;
				}
			}
		}
		PROFILE_END(PROF_N3_SDF_FILTER);
		if (sdf_verdict == CTX_ACT_DROP) {
			upf_printk("upf: uplink SDF drop teid:%d", teid);
			account_flow(ctx, ctx_n6_ifindex(ctx), pdr->imsi, ctx->ip4 ? IPV4 : IPV6, FLOW_UPLINK, DROP);
			return drop_reported(ctx, UPF_DROP_SDF_FILTER);
		}
	}

	if (!rule_pdr_id) {
		PROFILE_START(PROF_N3_QER_RATELIMIT);
		enum ctx_action qer_verdict =
			enforce_uplink_qer(ctx, pdr->local_seid, pdr->qer_id,
					   &pdr->qer, billed_bytes);
		PROFILE_END(PROF_N3_QER_RATELIMIT);
		if (qer_verdict != CTX_ACT_OK)
			return qer_verdict;
	}

	if ((pdr->flags & PDR_F_LOCAL_SWITCH) && (ctx->ip4 || ctx->ip6) &&
	    !ctx->gtp) {
		struct pdr_info *dl_pdr = try_local_switch(ctx);
		if (dl_pdr && (!(dl_pdr->flags & PDR_F_LOCAL_SWITCH) ||
			       dl_pdr->dn_tag != pdr->dn_tag))
			dl_pdr = NULL;
		if (dl_pdr) {
			upf_printk("upf: local switch teid:%d", teid);
			account_flow(ctx, n3_ifindex, pdr->imsi, ctx->ip4 ? IPV4 : IPV6, FLOW_UPLINK, ALLOW);
			const __u32 lskey = 0;
			struct pdr_info *ul_stash =
				bpf_map_lookup_elem(&local_switch_ul_pdr, &lskey);
			if (ul_stash) {
				*ul_stash = *pdr;
				if (rule_pdr_id) {
					ul_stash->pdr_id = rule_pdr_id;
					ul_stash->qer_id = qer_id;
					ul_stash->urr_id = urr_id;
					ul_stash->qer.class_id =
						traffic_class_marked();
				}
			}
			return local_switch_tail_call(ctx);
		}
	}

	/* Before routing resizes the frame. */
	const __u64 frame_bytes = ctx_full_len(ctx->ctx_buff);

	const __u32 key = 0;
	struct route_stat *route_statistic =
		bpf_map_lookup_elem(&uplink_route_stats, &key);
	if (!route_statistic)
		return abort_with(ctx, UPF_DROP_INTERNAL_MAP_LOOKUP_FAILED);

	/* After routing: the subscriber is billed on this, and every FIB failure
	 * is reachable from here — fib_no_neigh is ordinary while a neighbour
	 * resolves. The counter and flow record stay ahead of it because the
	 * inner tuple does not survive encapsulation. */
	if (ctx->ip4) {
		account_flow(ctx, ctx_n6_ifindex(ctx), pdr->imsi, IPV4, FLOW_UPLINK, ALLOW);
		ctx->nat_exempt = !!(pdr->flags & PDR_F_NAT_EXEMPT);
		PROFILE_START(PROF_N3_FIB_ROUTING);
		enum ctx_action fib_ret =
			route_ipv4(ctx, route_statistic, false, false);
		PROFILE_END(PROF_N3_FIB_ROUTING);

		if (ctx_action_forwards(fib_ret)) {
			ctx->statistics->byte_counter.bytes += frame_bytes;
			update_urr_bytes(ctx, pdr->local_seid, urr_id,
					 billed_bytes, bpf_ktime_get_boot_ns(),
					 URR_UPLINK);
			traffic_class_bill(billed_bytes);
		}

		return fib_ret;
	} else if (ctx->ip6) {
		account_flow(ctx, ctx_n6_ifindex(ctx), pdr->imsi, IPV6, FLOW_UPLINK, ALLOW);
		PROFILE_START(PROF_N3_FIB_ROUTING);
		enum ctx_action fib_ret =
			route_ipv6(ctx, route_statistic, false, false);
		PROFILE_END(PROF_N3_FIB_ROUTING);

		if (ctx_action_forwards(fib_ret)) {
			ctx->statistics->byte_counter.bytes += frame_bytes;
			update_urr_bytes(ctx, pdr->local_seid, urr_id,
					 billed_bytes, bpf_ktime_get_boot_ns(),
					 URR_UPLINK);
			traffic_class_bill(billed_bytes);
		}

		return fib_ret;
	} else {
		return abort_with(ctx, UPF_DROP_MALFORMED_HEADER);
	}
}

static __always_inline enum ctx_action handle_gtpu(struct packet_context *ctx)
{
	int pdu_type = parse_gtp(ctx);
	if (pdu_type != GTPU_G_PDU && frame_is_reassembled(ctx->ctx_buff))
		return drop_with(ctx, UPF_DROP_REINJECT_UNOWNED);

	switch (pdu_type) {
	case GTPU_G_PDU:
		return handle_gtp_packet(ctx);
	case GTPU_ECHO_REQUEST:
		if (ctx->ip4)
			upf_printk("upf: gtp echo request [ %pI4 -> %pI4 ]",
				   &ctx->ip4->saddr, &ctx->ip4->daddr);
		return gtpu_control_tail_call(ctx);
	case GTPU_ECHO_RESPONSE:
		return CTX_ACT_OK;
	case GTPU_END_MARKER: {
		__u32 em_teid = bpf_htonl(ctx->gtp->teid);
		struct pdr_info *em_pdr =
			bpf_map_lookup_elem(&pdrs_uplink, &em_teid);
		if (!em_pdr || !em_pdr->forwarding)
			return DEFAULT_CTX_ACTION;

		return relay_forwarded_gtp(ctx, em_pdr);
	}
	case GTPU_ERROR_INDICATION:
		return gtpu_control_tail_call(ctx);
	case GTPU_SUPPORTED_EXTENSION_HEADERS_NOTIFICATION:
		return DEFAULT_CTX_ACTION;
	default:
		upf_printk("upf: unexpected gtp message: type=%d", pdu_type);
		return DEFAULT_CTX_ACTION;
	}
}
