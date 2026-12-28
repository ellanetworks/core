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
import WarningAmberIcon from "@mui/icons-material/WarningAmber";
import { Link as RouterLink } from "react-router-dom";
import AccessChip from "@/components/AccessChip";
import type {
  ConnectionState,
  SubscriberDetailStatus,
} from "@/queries/subscribers";
import { formatRelativeTime } from "@/utils/formatters";
import { radioDisplayName, radioPath } from "@/queries/radios";

interface SubscriberConnectionCardProps {
  status: SubscriberDetailStatus;
  eventsFor?: string;
}

export const InfoRow: React.FC<{
  label: string;
  value?: React.ReactNode;
  linkTo?: string;
  help?: string;
}> = ({ label, value, linkTo, help }) => {
  const isEmpty =
    value === undefined || value === "" || value === null || value === false;
  const display = isEmpty ? "—" : value;

  return (
    <Box
      sx={{
        display: "flex",
        alignItems: "center",
        py: 0.75,
        minHeight: 40,
        "&:not(:last-child)": {
          borderBottom: "1px solid",
          borderColor: "divider",
        },
      }}
    >
      <Typography
        variant="body2"
        sx={{ color: "text.secondary", minWidth: 180, flexShrink: 0, mr: 2 }}
      >
        {help ? (
          <Tooltip title={help} arrow placement="top">
            <span>{label}</span>
          </Tooltip>
        ) : (
          label
        )}
      </Typography>
      {linkTo && !isEmpty ? (
        <Typography
          variant="body2"
          component={RouterLink}
          to={linkTo}
          sx={{
            color: "primary.main",
            textDecoration: "none",
            "&:hover": { textDecoration: "underline" },
          }}
        >
          {display}
        </Typography>
      ) : typeof display === "string" || typeof display === "number" ? (
        <Typography variant="body2">{display}</Typography>
      ) : (
        display
      )}
    </Box>
  );
};

/** NEA0/NIA0 (5G) and EEA0/EIA0 (4G) are null ciphering/integrity. */
const INSECURE_ALGS = new Set(["NEA0", "NIA0", "EEA0", "EIA0"]);

const AlgorithmChip: React.FC<{
  kind: string;
  alg?: string;
}> = ({ kind, alg }) => {
  if (!alg) return null;

  const isInsecure = INSECURE_ALGS.has(alg);

  return (
    <Chip
      size="small"
      icon={isInsecure ? <WarningAmberIcon sx={{ fontSize: 14 }} /> : undefined}
      label={
        <Box component="span" sx={{ display: "inline-flex", gap: 0.5 }}>
          <Box component="span" sx={{ opacity: 0.85, fontWeight: 400 }}>
            {kind}:
          </Box>
          <Box component="span">{alg}</Box>
        </Box>
      }
      sx={{
        fontWeight: 600,
        fontSize: "0.75rem",
        height: 22,
        ...(isInsecure
          ? {
              backgroundColor: "warning.main",
              color: "common.black",
              "& .MuiChip-icon": { color: "common.black" },
            }
          : {
              backgroundColor: "success.main",
              color: "success.contrastText",
            }),
      }}
    />
  );
};

const StateChip: React.FC<{ registered?: boolean }> = ({ registered }) => {
  const label = registered ? "Registered" : "Deregistered";
  return (
    <Chip
      size="small"
      label={label}
      color={registered ? "success" : "default"}
      variant="filled"
    />
  );
};

const ConnectionChip: React.FC<{ state?: ConnectionState }> = ({ state }) => {
  if (!state) return null;

  const connected = state === "connected";

  return (
    <Chip
      size="small"
      label={connected ? "Connected" : "Idle"}
      color={connected ? "success" : "default"}
      variant="filled"
    />
  );
};

const SystemChips: React.FC<{ systems: string[] }> = ({ systems }) => (
  <Box sx={{ display: "flex", alignItems: "center", gap: 0.5 }}>
    {systems.map((system) => (
      <AccessChip key={system} label={system} />
    ))}
  </Box>
);

const SecurityAlgorithmsValue: React.FC<{
  ciphering?: string;
  integrity?: string;
}> = ({ ciphering, integrity }) => {
  if (!ciphering && !integrity)
    return <Typography variant="body2">—</Typography>;
  return (
    <Box
      sx={{ display: "flex", alignItems: "center", gap: 1, flexWrap: "wrap" }}
    >
      {ciphering && <AlgorithmChip kind="Ciphering" alg={ciphering} />}
      {integrity && <AlgorithmChip kind="Integrity" alg={integrity} />}
    </Box>
  );
};

const SubscriberConnectionCard: React.FC<SubscriberConnectionCardProps> = ({
  status,
  eventsFor,
}) => {
  const systems = status.systems ?? [];

  return (
    <Card
      variant="outlined"
      sx={{ height: "100%", display: "flex", flexDirection: "column" }}
    >
      <CardContent sx={{ flex: 1, display: "flex", flexDirection: "column" }}>
        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 2,
            mb: 1.5,
          }}
        >
          <Typography variant="h6">Status</Typography>
          {eventsFor && (
            <Button
              component={RouterLink}
              to={`/radios/events?subscriber_id=${encodeURIComponent(eventsFor)}`}
              size="small"
              sx={{
                color: (theme) => theme.palette.link,
                textDecoration: "underline",
                "&:hover": { textDecoration: "underline" },
              }}
            >
              View network events →
            </Button>
          )}
        </Box>
        <InfoRow
          label="Registration"
          value={<StateChip registered={status.registered} />}
        />
        <InfoRow
          label="Connection"
          value={
            status.connection_state && (
              <ConnectionChip state={status.connection_state} />
            )
          }
        />
        <InfoRow
          label="Systems"
          value={systems.length > 0 && <SystemChips systems={systems} />}
        />
        <InfoRow label="IMEI" value={status.imei} />
        <InfoRow
          label="Last Seen"
          value={
            status.last_seen_at ? (
              <Box sx={{ display: "flex", alignItems: "center", gap: 0.5 }}>
                <Typography variant="body2">
                  {formatRelativeTime(status.last_seen_at)}
                </Typography>
                {status.last_seen_radio_ref && (
                  <>
                    <Typography
                      variant="body2"
                      sx={{ color: "text.secondary" }}
                    >
                      on
                    </Typography>
                    <Typography
                      variant="body2"
                      component={RouterLink}
                      to={`/radios/${radioPath(status.last_seen_radio_ref)}`}
                      sx={{
                        color: (theme) => theme.palette.link,
                        textDecoration: "underline",
                        "&:hover": { textDecoration: "underline" },
                      }}
                    >
                      {radioDisplayName(
                        status.last_seen_radio,
                        status.last_seen_radio_ref,
                      )}
                    </Typography>
                  </>
                )}
              </Box>
            ) : undefined
          }
        />
        <InfoRow
          label="Security Algorithms"
          value={
            <SecurityAlgorithmsValue
              ciphering={status.ciphering_algorithm}
              integrity={status.integrity_algorithm}
            />
          }
        />
      </CardContent>
    </Card>
  );
};

export default SubscriberConnectionCard;
