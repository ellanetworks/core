// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useEffect, useMemo, useState } from "react";
import {
  Box,
  Button,
  Chip,
  Skeleton,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableRow,
  Typography,
} from "@mui/material";
import { Link as RouterLink, useNavigate, useParams } from "react-router-dom";
import { useTheme } from "@mui/material/styles";
import {
  type GridColDef,
  type GridPaginationModel,
  type GridRenderCellParams,
} from "@mui/x-data-grid";
import EntityGrid, { EMBEDDED_GRID_HEIGHT } from "@/components/grid/EntityGrid";
import { useQuery } from "@tanstack/react-query";
import {
  forgetRadio,
  getRadio,
  type APIRadioDetail,
  type Snssai,
} from "@/queries/radios";
import {
  listSubscribersByRadio,
  type APISubscriberSummary,
} from "@/queries/subscribers";
import { listRoamersByRadio } from "@/queries/roamers";
import { listRadioEvents, type APIRadioEvent } from "@/queries/radio_events";
import DeleteConfirmationModal from "@/components/DeleteConfirmationModal";
import QueryState from "@/components/QueryState";
import RadioStatusChip from "@/components/RadioStatusChip";
import RoamersSection from "@/components/RoamersSection";
import RanNodeTypeChip from "@/components/RanNodeTypeChip";
import TacValue from "@/components/TacValue";
import { useAuth } from "@/contexts/AuthContext";
import { useSnackbar } from "@/contexts/SnackbarContext";
import { formatDateTime } from "@/utils/formatters";
import EastIcon from "@mui/icons-material/East";
import WestIcon from "@mui/icons-material/West";
import { Tooltip } from "@mui/material";
import {
  MAX_WIDTH,
  PAGE_PADDING_X,
  TABLE_CONTAINER_SX,
  columnsMinWidth,
  splitGridColumns,
} from "@/utils/layout";
import PageTitle from "@/components/PageTitle";

const labelCellSx = { fontWeight: 600, width: "35%" } as const;
const valueCellSx = { width: "65%" } as const;

const RadioDetail: React.FC = () => {
  const { ref } = useParams<{ ref: string }>();
  const navigate = useNavigate();
  const { accessToken, authReady, role } = useAuth();
  const canViewEventDetails = role === "Admin" || role === "Network Manager";
  const { showSnackbar } = useSnackbar();

  const theme = useTheme();

  const [isForgetConfirmOpen, setForgetConfirmOpen] = useState(false);

  useEffect(() => {
    if (authReady && !accessToken) navigate("/login");
  }, [authReady, accessToken, navigate]);

  const radioQuery = useQuery<APIRadioDetail>({
    queryKey: ["radio", ref],
    queryFn: () => getRadio(accessToken!, ref!),
    enabled: authReady && !!accessToken && !!ref,
    refetchInterval: 5000,
    retry: false,
  });

  const radioName = radioQuery.data?.name;
  const radioLabel =
    radioName ||
    (radioQuery.data
      ? `${radioQuery.data.type} ${radioQuery.data.id}`
      : (ref ?? ""));

  const canForget = radioQuery.data?.status === "offline";

  const handleForgetConfirm = async () => {
    if (!ref || !accessToken) return;

    try {
      await forgetRadio(accessToken, ref);
      setForgetConfirmOpen(false);
      showSnackbar(`Radio "${radioLabel}" forgotten.`, "success");
      navigate("/radios");
    } catch (err) {
      setForgetConfirmOpen(false);
      showSnackbar(
        `Failed to forget radio: ${err instanceof Error ? err.message : "Unknown error"}`,
        "error",
      );
    }
  };

  const [subsPaginationModel, setSubsPaginationModel] =
    useState<GridPaginationModel>({ page: 0, pageSize: 10 });

  const subsPage = subsPaginationModel.page + 1;
  const subsPerPage = subsPaginationModel.pageSize;

  const subscribersQuery = useQuery({
    queryKey: ["subscribers-by-radio", ref, subsPage, subsPerPage],
    queryFn: () =>
      listSubscribersByRadio(accessToken!, ref!, subsPage, subsPerPage),
    enabled: authReady && !!accessToken && !!ref,
    refetchInterval: 5000,
    retry: false,
  });

  const eventsQuery = useQuery({
    queryKey: ["radio-events", ref],
    queryFn: () =>
      listRadioEvents(accessToken!, 1, 12, {
        radio: ref!,
      }),
    enabled: authReady && !!accessToken && !!ref,
    refetchInterval: 5000,
    retry: false,
  });

  const subscriberColumns: GridColDef<APISubscriberSummary>[] = useMemo(
    () => [
      {
        field: "imsi",
        headerName: "IMSI",
        flex: 1,
        minWidth: 140,
        renderCell: (params: GridRenderCellParams<APISubscriberSummary>) => (
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              width: "100%",
              height: "100%",
            }}
          >
            <RouterLink
              to={`/subscribers/${params.row.imsi}`}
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
                {params.row.imsi}
              </Typography>
            </RouterLink>
          </Box>
        ),
      },
      {
        field: "sessions",
        headerName: "Sessions",
        flex: 0.5,
        minWidth: 100,
        valueGetter: (_v, row: APISubscriberSummary) =>
          row?.status?.num_sessions ?? 0,
        renderCell: (params: GridRenderCellParams<APISubscriberSummary>) => {
          const count = params.row?.status?.num_sessions ?? 0;
          return (
            <Chip
              size="small"
              label={count}
              color={count > 0 ? "success" : "default"}
              variant="filled"
              sx={{ fontSize: "0.75rem" }}
            />
          );
        },
      },
      {
        field: "lastSeenAt",
        headerName: "Last Seen",
        flex: 0.8,
        minWidth: 120,
        valueGetter: (_v, row: APISubscriberSummary) =>
          row?.status?.last_seen_at ?? "",
        renderCell: (params: GridRenderCellParams<APISubscriberSummary>) => {
          const ts = params.row?.status?.last_seen_at;
          return (
            <Box
              sx={{
                display: "flex",
                alignItems: "center",
                width: "100%",
                height: "100%",
              }}
            >
              <Typography
                variant="body2"
                sx={ts ? {} : { color: "text.secondary" }}
              >
                {ts ? formatDateTime(ts) : "—"}
              </Typography>
            </Box>
          );
        },
      },
    ],
    [theme],
  );

  const eventColumns: GridColDef<APIRadioEvent>[] = useMemo(
    () => [
      {
        field: "timestamp",
        headerName: "Timestamp",
        flex: 1,
        minWidth: 140,
        sortable: false,
        renderCell: (p) => {
          const ts = p.row.timestamp;
          return (
            <Box
              sx={{
                display: "flex",
                alignItems: "center",
                width: "100%",
                height: "100%",
              }}
            >
              <Typography variant="body2">
                {ts ? formatDateTime(ts, { seconds: true }) : "—"}
              </Typography>
            </Box>
          );
        },
      },
      {
        field: "message_type",
        headerName: "Message Type",
        flex: 1,
        minWidth: 160,
        sortable: false,
      },
      {
        field: "direction",
        headerName: "Direction",
        width: 110,
        sortable: false,
        renderCell: (p) => {
          const val = p.row.direction;
          if (!val) return "—";
          const Icon = val === "outbound" ? EastIcon : WestIcon;
          const title =
            val === "inbound" ? "Receive (inbound)" : "Send (outbound)";
          const color =
            val === "inbound"
              ? theme.palette.success.main
              : theme.palette.info.main;
          return (
            <Tooltip title={title}>
              <Box
                sx={{
                  width: "100%",
                  height: "100%",
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "center",
                  lineHeight: 0,
                  "& svg": { display: "block" },
                }}
              >
                <Icon fontSize="small" sx={{ color }} aria-label={title} />
              </Box>
            </Tooltip>
          );
        },
      },
    ],
    [theme],
  );

  const infoGridTemplateColumns = useMemo(
    () => splitGridColumns(columnsMinWidth(subscriberColumns)),
    [subscriberColumns],
  );

  const loadingBody = (
    <>
      <Box
        sx={{
          display: "grid",
          gridTemplateColumns: infoGridTemplateColumns,
          gap: 3,
        }}
      >
        <Skeleton variant="rounded" height={320} />
        <Skeleton variant="rounded" height={320} />
      </Box>
      <Skeleton variant="rounded" height={200} sx={{ mt: 3 }} />
    </>
  );

  const subscriberRowCount = subscribersQuery.data?.total_count ?? 0;

  return (
    <Box
      sx={{ pt: 6, pb: 4, maxWidth: MAX_WIDTH, mx: "auto", px: PAGE_PADDING_X }}
    >
      <Box
        sx={{
          display: "flex",
          flexDirection: { xs: "column", sm: "row" },
          alignItems: { xs: "flex-start", sm: "center" },
          gap: 2,
          mb: 3,
        }}
      >
        <Box sx={{ flex: 1 }}>
          <PageTitle
            parent={{ label: "Radios", to: "/radios" }}
            title={radioLabel}
          />
        </Box>
        {role === "Admin" && (
          <Box sx={{ display: "flex", gap: 1 }}>
            <Tooltip
              title={
                canForget ? "" : "Only a disconnected radio can be forgotten"
              }
            >
              <span>
                <Button
                  variant="outlined"
                  color="error"
                  disabled={!canForget}
                  onClick={() => setForgetConfirmOpen(true)}
                >
                  Forget
                </Button>
              </span>
            </Tooltip>
          </Box>
        )}
      </Box>

      <QueryState
        query={radioQuery}
        resource="this radio"
        loading={loadingBody}
      >
        {(radio) => {
          const tais = radio.supported_tais ?? [];
          return (
            <>
              <Box
                sx={{
                  display: "grid",
                  gridTemplateColumns: infoGridTemplateColumns,
                  gap: 3,
                  alignItems: "start",
                }}
              >
                <Box>
                  <Typography variant="h6" sx={{ mb: 1 }}>
                    Radio Info
                  </Typography>
                  <TableContainer
                    sx={{
                      ...TABLE_CONTAINER_SX,
                      height: EMBEDDED_GRID_HEIGHT,
                      overflow: "auto",
                    }}
                  >
                    <Table size="small">
                      <TableBody>
                        <TableRow>
                          <TableCell sx={labelCellSx}>Name</TableCell>
                          <TableCell sx={valueCellSx}>{radio.name}</TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>ID</TableCell>
                          <TableCell sx={valueCellSx}>
                            {radio.id || "—"}
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>Address</TableCell>
                          <TableCell sx={valueCellSx}>
                            {radio.address || "—"}
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>Type</TableCell>
                          <TableCell sx={valueCellSx}>
                            <RanNodeTypeChip type={radio.type} />
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>Status</TableCell>
                          <TableCell sx={valueCellSx}>
                            <RadioStatusChip status={radio.status} />
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>Connected At</TableCell>
                          <TableCell sx={valueCellSx}>
                            {radio.connected_at
                              ? formatDateTime(radio.connected_at)
                              : "—"}
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>Last Seen At</TableCell>
                          <TableCell sx={valueCellSx}>
                            {radio.last_seen_at
                              ? formatDateTime(radio.last_seen_at)
                              : "—"}
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>
                            Disconnected At
                          </TableCell>
                          <TableCell sx={valueCellSx}>
                            {radio.disconnected_at
                              ? formatDateTime(radio.disconnected_at)
                              : "—"}
                          </TableCell>
                        </TableRow>
                        <TableRow sx={{ "& td": { borderBottom: "none" } }}>
                          <TableCell sx={labelCellSx}>Supported TAIs</TableCell>
                          <TableCell sx={valueCellSx}>
                            {tais.length === 0 ? (
                              "—"
                            ) : (
                              <Table size="small" sx={{ m: -1 }}>
                                <TableHead>
                                  <TableRow
                                    sx={{
                                      "& th": {
                                        py: 0.5,
                                        fontWeight: 600,
                                        fontSize: "0.75rem",
                                        color: "text.secondary",
                                      },
                                    }}
                                  >
                                    <TableCell sx={{ pl: 0, width: "30%" }}>
                                      PLMN ID
                                    </TableCell>
                                    <TableCell sx={{ width: "20%" }}>
                                      <Tooltip
                                        title="Tracking Area Code, in hex with the decimal in brackets"
                                        arrow
                                      >
                                        <span>TAC</span>
                                      </Tooltip>
                                    </TableCell>
                                    <TableCell sx={{ pr: 0 }}>
                                      S-NSSAIs
                                    </TableCell>
                                  </TableRow>
                                </TableHead>
                                <TableBody>
                                  {tais.map((tai, idx) => (
                                    <TableRow
                                      key={idx}
                                      sx={{
                                        "& td": {
                                          borderBottom:
                                            idx < tais.length - 1
                                              ? undefined
                                              : "none",
                                          py: 0.5,
                                        },
                                      }}
                                    >
                                      <TableCell sx={{ pl: 0, width: "30%" }}>
                                        {tai.tai.plmnID.mcc}-
                                        {tai.tai.plmnID.mnc}
                                      </TableCell>
                                      <TableCell sx={{ width: "20%" }}>
                                        <TacValue tac={tai.tai.tac} />
                                      </TableCell>
                                      <TableCell sx={{ pr: 0 }}>
                                        <Box
                                          sx={{
                                            display: "flex",
                                            gap: 0.5,
                                            flexWrap: "wrap",
                                          }}
                                        >
                                          {(tai.snssais ?? []).map(
                                            (s: Snssai, i: number) => (
                                              <Chip
                                                key={i}
                                                size="small"
                                                label={
                                                  s.sd
                                                    ? `SST: ${s.sst} / SD: ${s.sd}`
                                                    : `SST: ${s.sst}`
                                                }
                                              />
                                            ),
                                          )}
                                        </Box>
                                      </TableCell>
                                    </TableRow>
                                  ))}
                                </TableBody>
                              </Table>
                            )}
                          </TableCell>
                        </TableRow>
                      </TableBody>
                    </Table>
                  </TableContainer>
                </Box>

                <Box>
                  <Typography variant="h6" sx={{ mb: 1 }}>
                    Connected Subscribers ({subscriberRowCount})
                  </Typography>
                  <QueryState
                    query={subscribersQuery}
                    resource="connected subscribers"
                    isEmpty={(data) => (data.total_count ?? 0) === 0}
                    empty={
                      <TableContainer
                        sx={{
                          ...TABLE_CONTAINER_SX,
                          height: EMBEDDED_GRID_HEIGHT,
                        }}
                      >
                        <Box sx={{ p: 3, textAlign: "center" }}>
                          <Typography variant="body2" color="textSecondary">
                            No subscribers are currently connected to this
                            radio.
                          </Typography>
                        </Box>
                      </TableContainer>
                    }
                  >
                    {(data) => (
                      <EntityGrid<APISubscriberSummary>
                        rows={data.items ?? []}
                        columns={subscriberColumns}
                        getRowId={(row) => row.imsi}
                        paginationMode="server"
                        rowCount={data.total_count ?? 0}
                        paginationModel={subsPaginationModel}
                        onPaginationModelChange={setSubsPaginationModel}
                        variant="embedded"
                        height={EMBEDDED_GRID_HEIGHT}
                      />
                    )}
                  </QueryState>
                </Box>
              </Box>

              <RoamersSection
                title="Connected Roamers"
                queryKey={["roamers-by-radio", radio.ref]}
                fetchPage={(page, perPage) =>
                  listRoamersByRadio(accessToken!, radio.ref, page, perPage)
                }
                enabled={authReady && !!accessToken}
              />

              <Box sx={{ mt: 3 }}>
                <Box
                  sx={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    mb: 1,
                  }}
                >
                  <Typography variant="h6">Recent Network Events</Typography>
                  <Button
                    component={RouterLink}
                    to={`/radios/events?radio=${encodeURIComponent(radio.ref)}`}
                    size="small"
                    sx={{
                      color: theme.palette.link,
                      textDecoration: "underline",
                      "&:hover": { textDecoration: "underline" },
                    }}
                  >
                    View all events for {radioLabel} →
                  </Button>
                </Box>
                <QueryState
                  query={eventsQuery}
                  resource="recent events for this radio"
                  isEmpty={(data) => (data.items ?? []).length === 0}
                  empty={
                    <TableContainer sx={TABLE_CONTAINER_SX}>
                      <Box sx={{ p: 3, textAlign: "center" }}>
                        <Typography variant="body2" color="textSecondary">
                          No recent events for this radio.
                        </Typography>
                      </Box>
                    </TableContainer>
                  }
                >
                  {(data) => (
                    <EntityGrid
                      rows={data.items ?? []}
                      columns={eventColumns}
                      getRowId={(row) => row.id}
                      hideFooter
                      defaultPageSize={100}
                      onRowClick={
                        canViewEventDetails
                          ? (params) => {
                              navigate(
                                `/radios/events?radio=${encodeURIComponent(radio.ref)}&event=${params.row.id}`,
                              );
                            }
                          : undefined
                      }
                      variant="embedded"
                      sx={{
                        "& .MuiDataGrid-row": {
                          cursor: canViewEventDetails ? "pointer" : "default",
                        },
                      }}
                    />
                  )}
                </QueryState>
              </Box>
            </>
          );
        }}
      </QueryState>
      {isForgetConfirmOpen && (
        <DeleteConfirmationModal
          open
          onClose={() => setForgetConfirmOpen(false)}
          onConfirm={handleForgetConfirm}
          title="Forget radio"
          description={`Are you sure you want to forget the radio "${radioLabel}"? It will be listed again if it reconnects.`}
        />
      )}
    </Box>
  );
};

export default RadioDetail;
