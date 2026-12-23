// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { apiFetch, apiFetchVoid } from "@/queries/utils";

export interface IMSApplicationServer {
  name: string;
  serverName: string;
  publicServiceIdentities: string[];
}

const AS_PATH = "/api/v1/integrations/ims/application-servers";

export const listIMSApplicationServers = async (
  authToken: string,
): Promise<IMSApplicationServer[]> => {
  const res = await apiFetch<{ items: IMSApplicationServer[] }>(AS_PATH, {
    authToken,
  });
  return res.items ?? [];
};

export const createIMSApplicationServer = async (
  authToken: string,
  as: IMSApplicationServer,
): Promise<void> => {
  await apiFetchVoid(AS_PATH, { method: "POST", authToken, body: as });
};

export const updateIMSApplicationServer = async (
  authToken: string,
  name: string,
  as: Omit<IMSApplicationServer, "name">,
): Promise<void> => {
  await apiFetchVoid(`${AS_PATH}/${encodeURIComponent(name)}`, {
    method: "PUT",
    authToken,
    body: as,
  });
};

export const deleteIMSApplicationServer = async (
  authToken: string,
  name: string,
): Promise<void> => {
  await apiFetchVoid(`${AS_PATH}/${encodeURIComponent(name)}`, {
    method: "DELETE",
    authToken,
  });
};

export interface IMSServiceProfileServices {
  mcptt?: string;
  smsOverIP?: string;
}

export interface IMSServiceProfile {
  name: string;
  initialFilterCriteria: string;
  applicationServers: string[];
  services: IMSServiceProfileServices | null;
}

export type IMSRegistrationSet = "mmtel" | "mcptt";

export const imsRegistrationSets: IMSRegistrationSet[] = ["mmtel", "mcptt"];

export const imsRegistrationSetLabels: Record<IMSRegistrationSet, string> = {
  mmtel: "MMTel",
  mcptt: "MCPTT",
};

export const imsUnassignedHelp: Record<IMSRegistrationSet, string> = {
  mmtel: "Basic calls only, without an application server",
  mcptt: "MCPTT is off for subscribers on this profile",
};

export type ProfileIMSServiceProfiles = Partial<
  Record<IMSRegistrationSet, string | null>
>;

const SP_PATH = "/api/v1/integrations/ims/service-profiles";

export const listIMSServiceProfiles = async (
  authToken: string,
): Promise<IMSServiceProfile[]> => {
  const res = await apiFetch<{ items: IMSServiceProfile[] }>(SP_PATH, {
    authToken,
  });
  return res.items ?? [];
};

export const createIMSServiceProfile = async (
  authToken: string,
  name: string,
  initialFilterCriteria: string,
): Promise<void> => {
  await apiFetchVoid(SP_PATH, {
    method: "POST",
    authToken,
    body: { name, initialFilterCriteria },
  });
};

export const updateIMSServiceProfile = async (
  authToken: string,
  name: string,
  initialFilterCriteria: string,
): Promise<void> => {
  await apiFetchVoid(`${SP_PATH}/${encodeURIComponent(name)}`, {
    method: "PUT",
    authToken,
    body: { initialFilterCriteria },
  });
};

export const deleteIMSServiceProfile = async (
  authToken: string,
  name: string,
): Promise<void> => {
  await apiFetchVoid(`${SP_PATH}/${encodeURIComponent(name)}`, {
    method: "DELETE",
    authToken,
  });
};

const profileServiceProfilesPath = (profileName: string) =>
  `/api/v1/profiles/${encodeURIComponent(profileName)}/ims-service-profiles`;

export const getProfileIMSServiceProfiles = async (
  authToken: string,
  profileName: string,
): Promise<ProfileIMSServiceProfiles> =>
  apiFetch<ProfileIMSServiceProfiles>(profileServiceProfilesPath(profileName), {
    authToken,
  });

export const setProfileIMSServiceProfiles = async (
  authToken: string,
  profileName: string,
  assigned: ProfileIMSServiceProfiles,
): Promise<void> => {
  await apiFetchVoid(profileServiceProfilesPath(profileName), {
    method: "PUT",
    authToken,
    body: assigned,
  });
};

export const isSIPURI = (value: string): boolean =>
  /^(sips?|tel):\S+$/i.test(value.trim());
