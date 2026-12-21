// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useEffect } from "react";
import {
  Box,
  Typography,
  Button,
  Alert,
  IconButton,
  Divider,
  CircularProgress,
  Collapse,
  Stack,
  Tooltip,
} from "@mui/material";
import {
  ContentCopy as CopyIcon,
  Refresh as RefreshIcon,
  WarningAmberRounded as WarningAmberRoundedIcon,
  ExpandMore as ExpandMoreIcon,
  ChevronRight as ChevronRightIcon,
} from "@mui/icons-material";
import { useQuery } from "@tanstack/react-query";
import { getRadioEvent, type RadioEventContent } from "@/queries/radio_events";
import { useCopyToClipboard } from "@/hooks/useCopyToClipboard";
import { useNavigate, Link as RouterLink } from "react-router-dom";
import { useAuth } from "@/contexts/AuthContext";
import { NGAPMessageView } from "@/components/NGAPMessageRender";
import { radioDisplayName, radioPath } from "@/queries/radios";
import { subscriberPath } from "@/utils/subscriberPath";

function formatHexDump(base64: string): string {
  let bin: string;
  try {
    bin = atob(base64);
  } catch {
    return "(invalid base64)";
  }
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);

  const lines: string[] = [];
  for (let off = 0; off < bytes.length; off += 16) {
    const chunk = bytes.slice(off, off + 16);
    const offset = off.toString(16).padStart(4, "0");
    const hexParts: string[] = [];
    const asciiParts: string[] = [];
    for (let i = 0; i < 16; i++) {
      if (i === 8) hexParts.push("");
      if (i < chunk.length) {
        hexParts.push(chunk[i].toString(16).padStart(2, "0"));
        asciiParts.push(
          chunk[i] >= 0x20 && chunk[i] <= 0x7e
            ? String.fromCharCode(chunk[i])
            : ".",
        );
      } else {
        hexParts.push("  ");
        asciiParts.push(" ");
      }
    }
    lines.push(`${offset}  ${hexParts.join(" ")}  ${asciiParts.join("")}`);
  }
  return lines.join("\n");
}

export interface LogRow {
  id: string;
  timestamp: string;
  protocol: string;
  radio: string;
  radioRef: string;
  address: string;
  messageType: string;
  direction: string;
  subscriberId?: string;
  roamingPartner?: string;
}

const MetaRow: React.FC<{
  label: string;
  value?: string | null;
  full?: boolean;
}> = ({ label, value }) => (
  <Box
    sx={{
      display: "grid",
      gridTemplateColumns: "180px 1fr",
      alignItems: "baseline",
      gap: 1,
    }}
  >
    <Typography variant="caption" sx={{ color: "text.secondary" }}>
      {label}
    </Typography>
    <Typography variant="subtitle2">{value ?? "—"}</Typography>
  </Box>
);

const RawHexSection: React.FC<{
  hexDump: string;
  onCopy: (text: string) => void;
}> = ({ hexDump, onCopy }) => {
  const [open, setOpen] = React.useState(false);

  return (
    <Box sx={{ flexShrink: 0 }}>
      <Box
        sx={{
          mt: 1,
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
        }}
      >
        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            cursor: hexDump ? "pointer" : "default",
          }}
          onClick={() => hexDump && setOpen((s) => !s)}
        >
          {hexDump &&
            (open ? (
              <ExpandMoreIcon fontSize="small" sx={{ mr: 0.5 }} />
            ) : (
              <ChevronRightIcon fontSize="small" sx={{ mr: 0.5 }} />
            ))}
          <Typography variant="subtitle2">Raw</Typography>
        </Box>
        <Tooltip title="Copy raw hex dump">
          <span>
            <IconButton
              size="small"
              onClick={() => onCopy(hexDump)}
              aria-label="Copy raw hex dump"
              disabled={!hexDump}
            >
              <CopyIcon fontSize="small" />
            </IconButton>
          </span>
        </Tooltip>
      </Box>
      <Collapse in={open}>
        {hexDump ? (
          <Box
            component="pre"
            sx={{
              fontSize: 12,
              lineHeight: 1.4,
              color: "text.secondary",
              overflow: "auto",
              maxHeight: 200,
              m: 0,
              mt: 0.5,
            }}
          >
            {hexDump}
          </Box>
        ) : (
          <Typography variant="body2" sx={{ color: "text.secondary", mt: 0.5 }}>
            —
          </Typography>
        )}
      </Collapse>
    </Box>
  );
};

export default function EventDetails({
  open,
  log,
}: {
  open: boolean;
  log: LogRow | null;
}) {
  const copy = useCopyToClipboard();
  const navigate = useNavigate();
  const { accessToken, authReady } = useAuth();

  useEffect(() => {
    if (authReady && !accessToken) navigate("/login");
  }, [authReady, accessToken, navigate]);

  const {
    data: decodedData,
    isLoading: isRetrieving,
    isError: isRetrieveError,
    error: retrieveError,
    refetch: refetchRadioEvent,
    isFetching: isRadioEventFetching,
  } = useQuery<RadioEventContent>({
    queryKey: ["decoded-log", log?.id],
    queryFn: async () => getRadioEvent(accessToken!, log!.id),
    enabled: open && !!log?.id && !!accessToken,
    staleTime: 60_000,
    gcTime: 5 * 60_000,
  });

  if (!authReady || !accessToken) return null;

  const stringify = (v: unknown): string => {
    if (v == null) return "";
    if (typeof v === "string") return v;
    try {
      return JSON.stringify(v, null, 2);
    } catch {
      return String(v);
    }
  };

  const decoded = decodedData?.decoded;
  const raw = decodedData?.raw;
  const rawString = raw == null ? "" : typeof raw === "string" ? raw : "";
  const hexDump = rawString ? formatHexDump(rawString) : "";

  const decodedContent = (() => {
    if (isRetrieving || isRadioEventFetching) {
      return (
        <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
          <CircularProgress size={18} />
          <Typography variant="body2">Decoding…</Typography>
        </Box>
      );
    }
    if (isRetrieveError) {
      return (
        <Alert
          severity="error"
          action={
            <Button
              size="small"
              startIcon={<RefreshIcon fontSize="small" />}
              onClick={() => refetchRadioEvent()}
            >
              Retry
            </Button>
          }
          sx={{ mt: 0.5 }}
        >
          {retrieveError instanceof Error
            ? retrieveError.message
            : "Failed to decode message."}
        </Alert>
      );
    }
    if (!decodedData || !decoded)
      return <Typography variant="body2">No decoded content.</Typography>;

    return (
      <>
        <NGAPMessageView decoded={decoded} />
        <Box sx={{ display: "flex", alignItems: "center", gap: 1, mt: 0.75 }}>
          <WarningAmberRoundedIcon
            fontSize="small"
            sx={{ color: (t) => t.palette.warning.main }}
            aria-hidden
          />
          <Typography variant="caption" sx={{ color: "text.secondary" }}>
            {log?.protocol ?? "Protocol"} decoding is partial, some Information
            Elements may appear as raw values
          </Typography>
        </Box>
      </>
    );
  })();

  return (
    <Box
      sx={{
        flex: 1,
        minHeight: 0,
        display: "flex",
        flexDirection: "column",
        px: 2,
        pb: 2,
      }}
    >
      <Stack spacing={1.25} sx={{ my: 1.25, flexShrink: 0 }}>
        <MetaRow label="Timestamp" value={log?.timestamp} />
        <MetaRow label="Protocol" value={log?.protocol || null} />
        <Box
          sx={{
            display: "grid",
            gridTemplateColumns: "180px 1fr",
            alignItems: "baseline",
            gap: 1,
          }}
        >
          <Typography variant="caption" sx={{ color: "text.secondary" }}>
            Radio
          </Typography>
          <Box>
            {log?.radioRef ? (
              <Typography
                variant="subtitle2"
                component={RouterLink}
                to={`/radios/${radioPath(log.radioRef)}`}
                sx={{
                  color: "link",
                  textDecoration: "underline",
                  "&:hover": { textDecoration: "underline" },
                }}
              >
                {radioDisplayName(log.radio, log.radioRef)}
              </Typography>
            ) : (
              <Typography variant="subtitle2" component="span">
                {log?.radio || "\u2014"}
              </Typography>
            )}
            {log?.address && (
              <Typography
                variant="subtitle2"
                component="span"
                sx={{ ml: 0.5, color: "text.secondary", fontWeight: 400 }}
              >
                ({log.address})
              </Typography>
            )}
          </Box>
        </Box>
        <Box
          sx={{
            display: "grid",
            gridTemplateColumns: "180px 1fr",
            alignItems: "baseline",
            gap: 1,
          }}
        >
          <Typography variant="caption" sx={{ color: "text.secondary" }}>
            Subscriber
          </Typography>
          <Box>
            {log?.subscriberId ? (
              <Typography
                variant="subtitle2"
                component={RouterLink}
                to={subscriberPath(log.subscriberId, !!log.roamingPartner)}
                sx={{
                  color: "link",
                  textDecoration: "underline",
                  "&:hover": { textDecoration: "underline" },
                }}
              >
                {log.subscriberId}
              </Typography>
            ) : (
              <Typography variant="subtitle2" component="span">
                {"\u2014"}
              </Typography>
            )}
          </Box>
        </Box>
        <MetaRow label="Direction" value={log?.direction} />
      </Stack>

      <Divider sx={{ flexShrink: 0 }} />

      <Box
        sx={{
          flexShrink: 0,
          mt: 1.5,
          mb: 0.5,
          display: "flex",
          justifyContent: "space-between",
        }}
      >
        <Typography variant="subtitle2">Decoded</Typography>
        <Tooltip title="Copy decoded content">
          <span>
            <IconButton
              size="small"
              onClick={() => copy(stringify(decoded))}
              aria-label="Copy decoded content"
              disabled={decoded == null}
            >
              <CopyIcon fontSize="small" />
            </IconButton>
          </span>
        </Tooltip>
      </Box>
      <Box sx={{ flex: 1, minHeight: 0, overflow: "auto" }}>
        {decodedContent}
      </Box>

      <Divider sx={{ flexShrink: 0, mt: 1.5 }} />
      <RawHexSection hexDump={hexDump} onCopy={(text) => void copy(text)} />
    </Box>
  );
}
