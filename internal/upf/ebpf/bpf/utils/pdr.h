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
#include <bpf/bpf_helpers.h>
#include <linux/ipv6.h>

#define MAX_PDU_SESSIONS 2000
#define PDR_MAP_UPLINK_SIZE MAX_PDU_SESSIONS
#define PDR_MAP_DOWNLINK_IPV4_SIZE MAX_PDU_SESSIONS
#define PDR_MAP_DOWNLINK_IPV6_SIZE MAX_PDU_SESSIONS

/* Framed routing (TS 23.501 §5.6.14, TS 29.244 §5.16): operator-provisioned
 * prefixes routed toward a session on the downlink, matched by longest-prefix.
 * Capped per family; NO_PREALLOC means entries allocate lazily. */
#define MAX_FRAMED_ROUTES_PER_FAMILY 8
#define FRAMED_MAP_IPV4_SIZE (MAX_PDU_SESSIONS * MAX_FRAMED_ROUTES_PER_FAMILY)
#define FRAMED_MAP_IPV6_SIZE (MAX_PDU_SESSIONS * MAX_FRAMED_ROUTES_PER_FAMILY)

#define MAX_RULES_PER_FILTER 12 /* max rules per policy-direction entry */
#define MAX_POLICIES 144 /* max policies per profile (12) * max profiles (12) */
#define MAX_SDF_FILTERS \
	(2 * MAX_POLICIES) /* one slot per policy-direction pair */
#define SDF_PROTO_ANY 255 /* wildcard protocol */
#define SDF_PORT_ANY 0 /* wildcard port (low == high == 0 means any) */

enum outer_header_removal_values {
	OHR_GTP_U_UDP_IPv4 = 0,
	OHR_GTP_U_UDP_IPv6 = 1,
	OHR_UDP_IPv4 = 2,
	OHR_UDP_IPv6 = 3,
	OHR_IPv4 = 4,
	OHR_IPv6 = 5,
	OHR_GTP_U_UDP_IP = 6,
	OHR_VLAN_S_TAG = 7,
	OHR_S_TAG_C_TAG = 8,
};

enum far_action_mask {
	FAR_DROP = 0x01,
	FAR_FORW = 0x02,
	FAR_BUFF = 0x04,
	FAR_NOCP = 0x08,
	FAR_DUPL = 0x10,
	FAR_IPMA = 0x20,
	FAR_IPMD = 0x40,
	FAR_DFRT = 0x80,
};

enum outer_header_creation_values {
	OHC_GTP_U_UDP_IPv4 = 0x01,
	OHC_GTP_U_UDP_IPv6 = 0x02,
	OHC_UDP_IPv4 = 0x04,
	OHC_UDP_IPv6 = 0x08,
	/* Modifier bit ORed onto a GTP-U creation value: emit a plain G-PDU with
	 * no PDU Session Container (4G S1-U), since that container is N3/N9-only. */
	OHC_NO_PSC = 0x10,
	OHC_TO_CP = 0x20,
};

#define PDR_F_SDF 0x01
#define PDR_F_LOCAL_SWITCH 0x02
#define PDR_F_FALLBACK 0x04
#define PDR_F_NAT_EXEMPT 0x08

struct sdf_rule {
	struct in6_addr
		remote_ip; /* ::ffff:x.x.x.x for IPv4, native for IPv6; all zeros = wildcard */
	__u8 prefix_len; /* 0 = wildcard (matches all); 0-32 for IPv4, 0-128 for IPv6 */
	/* Inclusive. Only low == high == 0 is the wildcard (SDF_PORT_ANY). */
	__u16 port_low;
	__u16 port_high;
	__u8 protocol; /* IP protocol; SDF_PROTO_ANY (255) = wildcard */
	__u8 action; /* 0 = allow, 1 = deny */
	__u8 pad[7]; /* padding to 32 bytes for verifier-friendly array indexing */
};

struct sdf_filter_list {
	__u8 num_rules; /* number of valid entries in rules[] */
	__u8 pad[3];
	struct sdf_rule rules[MAX_RULES_PER_FILTER];
};

struct far_info {
	__u8 action;
	__u8 outer_header_creation; /* OHC_GTP_U_UDP_IPv4 or OHC_GTP_U_UDP_IPv6 */
	__u32 teid;
	struct in6_addr
		remoteip; /* IPv6 native or IPv4 stored as ::ffff:x.x.x.x */
	struct in6_addr
		localip; /* IPv6 native or IPv4 stored as ::ffff:x.x.x.x */
	/* first octet DSCP value in the Type-of-Service, second octet shall contain the ToS/Traffic Class mask field, which shall be set to "0xFC". */
	__u16 transport_level_marking;
	__u16 radio_id;
};

#define TOS_ECN_MASK 0x03
#define TOS_DSCP_MASK 0xFC

static __always_inline __u8 tlm_dscp(const struct far_info *far)
{
	return (far->transport_level_marking >> 8) & TOS_DSCP_MASK;
}

enum gate_status {
	GATE_STATUS_OPEN = 0,
	GATE_STATUS_CLOSED = 1,
	GATE_STATUS_RESERVED1 = 2,
	GATE_STATUS_RESERVED2 = 3,
};

/* The rate limiter's window lives in qer_windows, keyed by (SEID, QER ID). */
struct qer_info {
	__u8 ul_gate_status;
	__u8 dl_gate_status;
	__u8 qfi;
	__u8 pad;
	__u32 averaging_window_ms;
	__u64 ul_maximum_bitrate;
	__u64 dl_maximum_bitrate;
	__u16 class_id;
	__u8 pad2[6];
};

struct pdr_info {
	__u64 local_seid;
	__u64 imsi;
	__u32 pdr_id;
	__u32 urr_id;
	/* With local_seid, the key into qer_windows. */
	__u32 qer_id;
	__u8 outer_header_removal;
	__u8 forwarding;
	__u8 flags;
	__u8 qfi;
	struct far_info far;
	struct qer_info qer;
	__u32 filter_map_index; /* 0 = no SDF filtering for this PDR */
	/* Authorized uplink source: ue_ipv4 ::ffff-mapped, ue_ipv6 the /64 base
	 * (low 64 zero); all-zero = family absent (fail closed). Uplink PDR only. */
	struct in6_addr ue_ipv4;
	struct in6_addr ue_ipv6;
	__u16 radio_id;
	__u16 dn_tag;
	__u8 ni_id;
};
