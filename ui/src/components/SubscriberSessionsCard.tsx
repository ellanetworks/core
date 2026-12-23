// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useMemo } from "react";
import { Box, Chip, CircularProgress, Typography } from "@mui/material";
import { useTheme } from "@mui/material/styles";
import { Link as RouterLink } from "react-router-dom";
import { type GridColDef, type GridRenderCellParams } from "@mui/x-data-grid";
import GridLink from "@/components/grid/GridLink";
import BitratePair from "@/components/BitratePair";
import EntityGrid from "@/components/grid/EntityGrid";
import type { SessionInfo } from "@/queries/subscribers";
import AccessChip from "@/components/AccessChip";

interface SubscriberSessionsCardProps {
  sessions: SessionInfo[];
  loading?: boolean;
}

const SubscriberSessionsCard: React.FC<SubscriberSessionsCardProps> = ({
  sessions,
  loading = false,
}) => {
  const theme = useTheme();

  const columns: GridColDef<SessionInfo>[] = useMemo(
    () => [
      {
        field: "id",
        headerName: "ID",
        width: 60,
      },
      {
        field: "system",
        headerName: "System",
        width: 90,
        valueGetter: (_value, row: SessionInfo) => row.system ?? "",
        renderCell: (params: GridRenderCellParams<SessionInfo>) =>
          params.value ? (
            <Box sx={{ display: "flex", alignItems: "center", height: "100%" }}>
              <AccessChip label={params.value} />
            </Box>
          ) : (
            "—"
          ),
      },
      {
        field: "ipv4_address",
        headerName: "IP Address",
        flex: 0.8,
        minWidth: 120,
        renderCell: (params: GridRenderCellParams<SessionInfo>) => {
          const ipv4Address = params.value;
          const ipv6 = params.row.ipv6_prefix;
          if (!ipv4Address && !ipv6) return "—";
          return (
            <Box
              sx={{
                display: "flex",
                flexDirection: "column",
                alignItems: "flex-start",
                height: "100%",
                gap: 0.5,
                justifyContent: "center",
              }}
            >
              {ipv4Address && (
                <Typography variant="body2" sx={{ fontSize: "0.8rem" }}>
                  {ipv4Address}
                </Typography>
              )}
              {ipv6 && (
                <Typography variant="body2" sx={{ fontSize: "0.8rem" }}>
                  {ipv6}/64
                </Typography>
              )}
            </Box>
          );
        },
      },
      {
        field: "data_network",
        headerName: "Data Network",
        flex: 0.8,
        minWidth: 120,
        renderCell: (params: GridRenderCellParams<SessionInfo>) =>
          params.value ? (
            <Box
              sx={{
                display: "flex",
                alignItems: "center",
                width: "100%",
                height: "100%",
              }}
            >
              <RouterLink
                to={`/networking/data-networks/${encodeURIComponent(params.value)}`}
                style={{ textDecoration: "none" }}
                onClick={(e: React.MouseEvent) => e.stopPropagation()}
              >
                <Typography
                  variant="body2"
                  sx={{
                    color: theme.palette.link,
                    textDecoration: "underline",
                    "&:hover": { textDecoration: "underline" },
                  }}
                >
                  {params.value}
                </Typography>
              </RouterLink>
            </Box>
          ) : (
            "—"
          ),
      },
      {
        field: "slice",
        headerName: "Slice",
        flex: 0.6,
        minWidth: 100,
        renderCell: (params: GridRenderCellParams<SessionInfo>) => {
          const slice = params.row.slice;
          if (!slice) return "—";
          return (
            <GridLink to="/networking/slices">
              {slice.sd
                ? `SST ${slice.sst} / SD ${slice.sd}`
                : `SST ${slice.sst}`}
            </GridLink>
          );
        },
      },
      {
        field: "ambr_uplink",
        headerName: "Session Bitrate",
        description:
          "Per-session uplink and downlink bitrate caps (Session-AMBR / APN-AMBR)",
        flex: 1.2,
        minWidth: 200,
        sortable: false,
        renderCell: (params: GridRenderCellParams<SessionInfo>) => (
          <BitratePair
            uplink={params.row.ambr_uplink ?? "—"}
            downlink={params.row.ambr_downlink ?? "—"}
          />
        ),
      },
      {
        field: "status",
        headerName: "Status",
        width: 100,
        renderCell: (params: GridRenderCellParams<SessionInfo>) => {
          const isActive = params.value?.toLowerCase() === "active";
          return (
            <Box
              sx={{
                display: "flex",
                alignItems: "center",
                height: "100%",
              }}
            >
              <Chip
                size="small"
                label={params.value || "—"}
                color={isActive ? "success" : "default"}
                variant="filled"
              />
            </Box>
          );
        },
      },
    ],
    [theme],
  );

  return (
    <Box sx={{ mt: 4 }}>
      <Typography variant="h6" sx={{ mb: 2 }}>
        Sessions
      </Typography>
      {loading ? (
        <Box sx={{ display: "flex", justifyContent: "center", py: 3 }}>
          <CircularProgress size={24} />
        </Box>
      ) : (
        <EntityGrid<SessionInfo>
          rows={sessions}
          columns={columns}
          getRowId={(row) => `${row.system}-${row.id}`}
          hideFooter={sessions.length <= 25}
        />
      )}
    </Box>
  );
};

export default SubscriberSessionsCard;
