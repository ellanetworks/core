// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { apiFetch, apiFetchVoid } from "@/queries/utils";

export type VlanInfo = {
  master_interface?: string;
  vlan_id?: number;
};

export type N6Info = {
  name?: string;
  addresses?: string[];
  vlan?: VlanInfo;
  vrf?: string;
};

export type InterfacesInfo = {
  n2?: {
    addresses?: string[];
    ngap_port?: number;
    s1ap_port?: number;
    interface?: string;
  };
  n3?: {
    name?: string;
    addresses?: string[];
    external_address?: string;
    vlan?: VlanInfo;
  };
  n6?: N6Info;
  network_instances?: { name: string; n6?: N6Info }[];
  api?: { addresses?: string[]; port?: number };
  diameter?: { addresses?: string[]; port?: number; interface?: string };
  n32?: {
    addresses?: string[];
    port?: number;
    interface?: string;
  };
};

export const getInterfaces = async (
  authToken: string,
): Promise<InterfacesInfo> => {
  return apiFetch<InterfacesInfo>(`/api/v1/networking/interfaces`, {
    authToken,
  });
};

export const updateN3Settings = async (
  authToken: string,
  externalAddress: string,
): Promise<void> => {
  await apiFetchVoid(`/api/v1/networking/interfaces/n3`, {
    method: "PUT",
    authToken,
    body: { external_address: externalAddress },
  });
};
