// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { apiFetch, apiFetchVoid } from "@/queries/utils";
import type {
  Registration,
  SessionInfo,
  SubscriberListStatus,
} from "@/queries/subscribers";

export type HomePLMN = { mcc: string; mnc: string };

export type APIRoamerSummary = {
  imsi: string;
  partner: string;
  home_plmn?: HomePLMN;
  msisdn?: string;
  since?: string;
  status: SubscriberListStatus;
};

export type ListRoamersResponse = {
  items: APIRoamerSummary[];
  page: number;
  per_page: number;
  total_count: number;
};

export type APIRoamer = {
  imsi: string;
  partner: string;
  home_plmn?: HomePLMN;
  msisdn?: string;
  since?: string;
  registrations: Registration[];
  sessions: SessionInfo[];
};

export async function listRoamers(
  authToken: string,
  page: number,
  perPage: number,
  search?: string,
  partner?: string,
): Promise<ListRoamersResponse> {
  const params = new URLSearchParams({
    page: String(page),
    per_page: String(perPage),
  });

  if (search) params.set("search", search);
  if (partner) params.set("partner", partner);

  return apiFetch<ListRoamersResponse>(`/api/v1/roamers?${params.toString()}`, {
    authToken,
  });
}

const listRoamersBy = (
  authToken: string,
  filter: "radio" | "data_network",
  value: string,
  page: number,
  perPage: number,
): Promise<ListRoamersResponse> => {
  const params = new URLSearchParams({
    [filter]: value,
    page: String(page),
    per_page: String(perPage),
  });

  return apiFetch<ListRoamersResponse>(`/api/v1/roamers?${params.toString()}`, {
    authToken,
  });
};

export const listRoamersByRadio = (
  authToken: string,
  radioRef: string,
  page: number,
  perPage: number,
): Promise<ListRoamersResponse> =>
  listRoamersBy(authToken, "radio", radioRef, page, perPage);

export const getRoamer = async (
  authToken: string,
  imsi: string,
): Promise<APIRoamer> =>
  apiFetch<APIRoamer>(`/api/v1/roamers/${imsi}`, { authToken });

export const deregisterRoamer = async (
  authToken: string,
  imsi: string,
): Promise<void> => {
  await apiFetchVoid(`/api/v1/roamers/${imsi}`, {
    method: "DELETE",
    authToken,
  });
};
