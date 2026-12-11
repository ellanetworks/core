// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React from "react";
import {
  Box,
  Button,
  Card,
  CardContent,
  Chip,
  Tooltip,
  Typography,
} from "@mui/material";
import { InfoRow } from "@/components/SubscriberConnectionCard";
import type { IMSRegistrationSet } from "@/queries/ims";
import type { IMSSettings, IMSVoiceStatus } from "@/queries/integrations";
import type {
  IMSSubscription,
  IMSUserState,
  IPSMGW,
  SubscriberDetailStatus,
} from "@/queries/subscribers";
import { IMS_DATA_NETWORK } from "@/utils/voice";

interface SubscriberIMSCardProps {
  status: SubscriberDetailStatus;
  ims?: IMSSubscription;
  ipSMGW?: IPSMGW;
  network?: IMSSettings;
  onDeregister?: () => void;
}

interface SetState {
  label: string;
  color: "success" | "default";
  detail?: string;
}

const userStates: Record<IMSUserState, SetState> = {
  registered: { label: "Registered", color: "success" },
  registered_unreg_services: {
    label: "Not registered",
    color: "default",
    detail: "An S-CSCF serves the identity for unregistered services",
  },
  authentication_pending: { label: "Authenticating", color: "default" },
  not_registered: { label: "Not registered", color: "default" },
};

const networkReasons: Record<Exclude<IMSVoiceStatus, "enabled">, string> = {
  no_pcscf: "No P-CSCF address is set in Integrations › IMS",
  no_ims_data_network: `There is no IMS data network named ${IMS_DATA_NETWORK}`,
  ip_family_mismatch: `No P-CSCF address matches the ${IMS_DATA_NETWORK} data network's IP family`,
};

const blockedState = (
  network: IMSSettings,
  ims?: IMSSubscription,
): SetState | undefined => {
  if (network.voiceStatus !== "enabled") {
    return {
      label: "Off",
      color: "default",
      detail: networkReasons[network.voiceStatus],
    };
  }

  if (!ims) {
    return {
      label: "Off",
      color: "default",
      detail: `The profile has no policy on the ${IMS_DATA_NETWORK} data network`,
    };
  }

  if (ims.public_identities.every((identity) => identity.barred)) {
    return {
      label: "Off",
      color: "default",
      detail: "The subscriber has no MSISDN",
    };
  }

  return undefined;
};

const setUserState = (
  ims: IMSSubscription,
  set: IMSRegistrationSet,
): IMSUserState | undefined =>
  ims.public_identities.find((identity) => identity.registration_set === set)
    ?.user_state;

const mmtelState = (
  status: SubscriberDetailStatus,
  ims: IMSSubscription,
  network: IMSSettings,
): SetState => {
  if (network.advertiseVoice === false) {
    return {
      label: "Off",
      color: "default",
      detail: "Advertise IMS Voice is off in Integrations › IMS",
    };
  }

  if (status.registered && status.ims_voice_over_ps === false) {
    return {
      label: "Off",
      color: "default",
      detail: "Changes reach the phone at its next registration",
    };
  }

  return userStates[setUserState(ims, "mmtel") ?? "not_registered"];
};

const mcpttState = (ims: IMSSubscription): SetState => {
  const state = setUserState(ims, "mcptt");

  if (!state) {
    return {
      label: "Off",
      color: "default",
      detail: "The profile has no MCPTT service profile",
    };
  }

  return userStates[state];
};

const smsState = (ipSMGW?: IPSMGW): SetState =>
  ipSMGW
    ? {
        label: "Registered",
        color: "success",
        detail: `Through the IP-SM-GW ${ipSMGW.number} (${ipSMGW.diameter_host})`,
      }
    : {
        label: "Not registered",
        color: "default",
        detail: "No IP-SM-GW is registered for the subscriber",
      };

export const hasIMSRegistration = (
  ims?: IMSSubscription,
  ipSMGW?: IPSMGW,
): boolean =>
  !!ipSMGW ||
  !!ims?.public_identities.some(
    (identity) => identity.user_state !== "not_registered",
  );

const stateChip = (state?: SetState): React.ReactNode => {
  if (!state) return undefined;

  const chip = (
    <Chip
      label={state.label}
      color={state.color}
      size="small"
      variant="filled"
    />
  );

  if (!state.detail) return chip;

  return (
    <Tooltip title={state.detail} arrow describeChild>
      {chip}
    </Tooltip>
  );
};

const identityText = (identity: string) => (
  <Typography variant="body2" sx={{ wordBreak: "break-all" }}>
    {identity}
  </Typography>
);

const userIdentities = (ims?: IMSSubscription): React.ReactNode => {
  if (!ims) return undefined;
  const usable = ims.public_identities.filter((identity) => !identity.barred);

  return (
    <Box
      sx={{
        display: "grid",
        gridTemplateColumns: "auto 1fr",
        columnGap: 2,
        rowGap: 0.5,
        py: 0.25,
      }}
    >
      <Typography variant="body2" color="textSecondary">
        Private
      </Typography>
      {identityText(ims.private_identity || "—")}
      <Typography variant="body2" color="textSecondary">
        Public
      </Typography>
      <Box sx={{ display: "flex", flexDirection: "column", gap: 0.5 }}>
        {usable.length
          ? usable.map((identity) => (
              <React.Fragment key={identity.identity}>
                {identityText(identity.identity)}
              </React.Fragment>
            ))
          : identityText("—")}
      </Box>
    </Box>
  );
};

const SubscriberIMSCard: React.FC<SubscriberIMSCardProps> = ({
  status,
  ims,
  ipSMGW,
  network,
  onDeregister,
}) => {
  const blocked = network && blockedState(network, ims);
  const active = network && ims && !blocked;

  return (
    <Card variant="outlined">
      <CardContent>
        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            mb: 1.5,
          }}
        >
          <Typography variant="h6">IMS</Typography>
          <Button
            variant="text"
            size="small"
            onClick={onDeregister}
            disabled={!onDeregister || !hasIMSRegistration(ims, ipSMGW)}
          >
            Deregister
          </Button>
        </Box>
        <InfoRow
          label="Registration"
          help="The subscriber's IMS registrations: MMTel for voice, MCPTT for push-to-talk, and SMS for SMS over IMS through an IP-SM-GW"
          value={
            network && (
              <Box
                sx={{
                  display: "flex",
                  alignItems: "center",
                  flexWrap: "wrap",
                  columnGap: 2,
                  rowGap: 1,
                }}
              >
                {(
                  [
                    [
                      "MMTel",
                      active ? mmtelState(status, ims, network) : blocked,
                    ],
                    ["MCPTT", active ? mcpttState(ims) : blocked],
                    ["SMS", active ? smsState(ipSMGW) : blocked],
                  ] as const
                ).map(([set, state]) => (
                  <Box
                    key={set}
                    sx={{ display: "flex", alignItems: "center", gap: 1 }}
                  >
                    <Typography variant="body2" color="textSecondary">
                      {set}
                    </Typography>
                    {stateChip(state)}
                  </Box>
                ))}
              </Box>
            )
          }
        />
        <InfoRow
          label="Serving IMS"
          help="The S-CSCF serving the subscriber. In an Ella IMS cluster, it names the node holding the registration."
          value={ims?.scscf_name}
        />
        <InfoRow
          label="User Identity"
          help="The identities the IMS knows the subscriber by: one private identity, used to authenticate, and the public identities others reach it at"
          value={userIdentities(ims)}
        />
      </CardContent>
    </Card>
  );
};

export default SubscriberIMSCard;
