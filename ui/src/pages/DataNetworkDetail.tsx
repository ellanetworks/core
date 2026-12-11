// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  Box,
  Button,
  Card,
  CardContent,
  Chip,
  IconButton,
  LinearProgress,
  Skeleton,
  Table,
  TableBody,
  TableCell,
  TableRow,
  Tooltip,
  Typography,
} from "@mui/material";
import {
  Add as AddIcon,
  Edit as EditIcon,
  Delete as DeleteIcon,
} from "@mui/icons-material";
import { Link as RouterLink, useNavigate, useParams } from "react-router-dom";
import { useTheme } from "@mui/material/styles";
import {
  type GridColDef,
  type GridPaginationModel,
  type GridRenderCellParams,
} from "@mui/x-data-grid";
import GridLink from "@/components/grid/GridLink";
import EntityGrid, { EMBEDDED_GRID_HEIGHT } from "@/components/grid/EntityGrid";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getDataNetwork,
  deleteDataNetwork,
  listIPv4Allocations,
  listIPv6Allocations,
  deleteStaticIp,
  listFramedRoutes,
  deleteFramedRoute,
  type FramedRoute,
  type APIDataNetwork,
  type APIIPAllocation,
} from "@/queries/data_networks";
import { listRoamerPartners } from "@/queries/roamers";
import { useAuth } from "@/contexts/AuthContext";
import { useSnackbar } from "@/contexts/SnackbarContext";
import EditDataNetworkModal from "@/components/EditDataNetworkModal";
import DataNetworkSlices from "@/components/DataNetworkSlices";
import { useSliceDataNetworks } from "@/hooks/useSliceDataNetworks";
import { getInterfaces } from "@/queries/interfaces";
import CreateStaticIpModal from "@/components/CreateStaticIpModal";
import CreateFramedRouteModal from "@/components/CreateFramedRouteModal";
import DeleteConfirmationModal from "@/components/DeleteConfirmationModal";
import QueryState from "@/components/QueryState";
import {
  MAX_WIDTH,
  PAGE_PADDING_X,
  columnsMinWidth,
  splitGridColumns,
} from "@/utils/layout";
import PageTitle from "@/components/PageTitle";

const labelCellSx = { fontWeight: 600, width: "35%" } as const;
const valueCellSx = { width: "65%" } as const;

const DataNetworkDetail: React.FC = () => {
  const { name } = useParams<{ name: string }>();
  const navigate = useNavigate();
  const { role, accessToken, authReady } = useAuth();
  const { showSnackbar } = useSnackbar();
  const theme = useTheme();
  const canEdit = role === "Admin" || role === "Network Manager";

  const queryClient = useQueryClient();
  const [isEditModalOpen, setEditModalOpen] = useState(false);
  const [isDeleteConfirmOpen, setDeleteConfirmOpen] = useState(false);
  const [staticModal, setStaticModal] = useState<
    | { mode: "create" }
    | {
        mode: "edit";
        imsi: string;
        ipVersion: string;
        address: string;
        active: boolean;
      }
    | null
  >(null);
  const [deleteStatic, setDeleteStatic] = useState<{
    imsi: string;
    ipVersion: string;
    address: string;
    active: boolean;
  } | null>(null);
  const [framedModal, setFramedModal] = useState<
    | { mode: "create" }
    | { mode: "edit"; imsi: string; ipv4: string[]; ipv6: string[] }
    | null
  >(null);
  const [deleteFramed, setDeleteFramed] = useState<{ imsi: string } | null>(
    null,
  );

  useEffect(() => {
    if (authReady && !accessToken) navigate("/login");
  }, [authReady, accessToken, navigate]);

  const dataNetworkQuery = useQuery<APIDataNetwork>({
    queryKey: ["data-network", name],
    queryFn: () => getDataNetwork(accessToken!, name!),
    enabled: authReady && !!accessToken && !!name,
    refetchInterval: 5000,
    retry: false,
  });

  const [allocPaginationModel, setAllocPaginationModel] =
    useState<GridPaginationModel>({ page: 0, pageSize: 10 });

  const allocPage = allocPaginationModel.page + 1;
  const allocPerPage = allocPaginationModel.pageSize;

  const allocationsQuery = useQuery({
    queryKey: ["ipv4-allocations", name, allocPage, allocPerPage],
    queryFn: () =>
      listIPv4Allocations(accessToken!, name!, allocPage, allocPerPage),
    enabled:
      authReady &&
      !!accessToken &&
      !!name &&
      !!dataNetworkQuery.data?.ipv4_pool,
    refetchInterval: 5000,
    retry: false,
  });

  const [ipv6AllocPaginationModel, setIpv6AllocPaginationModel] =
    useState<GridPaginationModel>({ page: 0, pageSize: 10 });

  const ipv6AllocPage = ipv6AllocPaginationModel.page + 1;
  const ipv6AllocPerPage = ipv6AllocPaginationModel.pageSize;

  const ipv6AllocationsQuery = useQuery({
    queryKey: ["ipv6-allocations", name, ipv6AllocPage, ipv6AllocPerPage],
    queryFn: () =>
      listIPv6Allocations(accessToken!, name!, ipv6AllocPage, ipv6AllocPerPage),
    enabled:
      authReady &&
      !!accessToken &&
      !!name &&
      !!dataNetworkQuery.data?.ipv6_pool,
    refetchInterval: 5000,
    retry: false,
  });

  const handleDeleteConfirm = async () => {
    if (!name || !accessToken) return;

    try {
      await deleteDataNetwork(accessToken, name);
      setDeleteConfirmOpen(false);
      showSnackbar(`Data network "${name}" deleted successfully.`, "success");
      navigate("/networking/data-networks");
    } catch (err) {
      setDeleteConfirmOpen(false);
      showSnackbar(
        `Failed to delete data network: ${err instanceof Error ? err.message : "Unknown error"}`,
        "error",
      );
    }
  };

  const framedRoutesQuery = useQuery({
    queryKey: ["framed-routes", name],
    queryFn: () => listFramedRoutes(accessToken!, name!),
    enabled: authReady && !!accessToken && !!name,
  });

  const interfacesQuery = useQuery({
    queryKey: ["interfaces"],
    queryFn: () => getInterfaces(accessToken!),
    enabled: authReady && !!accessToken,
  });
  const sliceDataNetworks = useSliceDataNetworks(
    accessToken,
    authReady && !!name,
  );
  const isNATEnabled = sliceDataNetworks.pairs.some(
    (p) => p.data_network === name && p.nat,
  );

  const { data: roamerPartners } = useQuery<Record<string, string>>({
    queryKey: ["roamerPartners"],
    queryFn: () => listRoamerPartners(accessToken || ""),
    enabled: authReady && !!accessToken,
    refetchInterval: 30000,
  });

  const invalidateFramed = () => {
    queryClient.invalidateQueries({ queryKey: ["framed-routes", name] });
  };

  const handleFramedDeleteConfirm = async () => {
    if (!deleteFramed || !accessToken || !name) return;

    try {
      await deleteFramedRoute(accessToken, name, deleteFramed.imsi);
      setDeleteFramed(null);
      invalidateFramed();
      showSnackbar("Framed routes deleted successfully.", "success");
    } catch (err) {
      setDeleteFramed(null);
      showSnackbar(
        `Failed to delete framed routes: ${err instanceof Error ? err.message : "Unknown error"}`,
        "error",
      );
    }
  };

  const renderPrefixChips = (prefixes?: string[]) =>
    prefixes && prefixes.length > 0 ? (
      prefixes.map((p) => (
        <Chip key={p} label={p} size="small" sx={{ mr: 0.5, mb: 0.5 }} />
      ))
    ) : (
      <Typography variant="body2" color="textSecondary" component="span">
        —
      </Typography>
    );

  const framedColumns: GridColDef<FramedRoute>[] = [
    {
      field: "imsi",
      headerName: "Subscriber",
      flex: 1,
      minWidth: 160,
      renderCell: (params: GridRenderCellParams<FramedRoute>) => (
        <GridLink to={`/subscribers/${params.row.imsi}`}>
          {params.row.imsi}
        </GridLink>
      ),
    },
    {
      field: "ipv4",
      headerName: "IPv4 prefixes",
      flex: 1,
      minWidth: 160,
      sortable: false,
      renderCell: (params: GridRenderCellParams<FramedRoute>) => (
        <Box sx={{ py: 1 }}>{renderPrefixChips(params.row.ipv4)}</Box>
      ),
    },
    {
      field: "ipv6",
      headerName: "IPv6 prefixes",
      flex: 1,
      minWidth: 160,
      sortable: false,
      renderCell: (params: GridRenderCellParams<FramedRoute>) => (
        <Box sx={{ py: 1 }}>{renderPrefixChips(params.row.ipv6)}</Box>
      ),
    },
    ...(canEdit
      ? [
          {
            field: "actions",
            headerName: "Actions",
            width: 100,
            sortable: false,
            renderCell: (params: GridRenderCellParams<FramedRoute>) => (
              <Box
                sx={{ display: "flex", alignItems: "center", height: "100%" }}
              >
                <IconButton
                  color="primary"
                  size="small"
                  aria-label="Edit framed routes"
                  onClick={() =>
                    setFramedModal({
                      mode: "edit",
                      imsi: params.row.imsi,
                      ipv4: params.row.ipv4 ?? [],
                      ipv6: params.row.ipv6 ?? [],
                    })
                  }
                >
                  <EditIcon fontSize="small" />
                </IconButton>
                <IconButton
                  color="primary"
                  size="small"
                  aria-label="Delete framed routes"
                  onClick={() => setDeleteFramed({ imsi: params.row.imsi })}
                >
                  <DeleteIcon fontSize="small" />
                </IconButton>
              </Box>
            ),
          } as GridColDef<FramedRoute>,
        ]
      : []),
  ];

  const invalidateStaticIps = () => {
    queryClient.invalidateQueries({ queryKey: ["ipv4-allocations", name] });
    queryClient.invalidateQueries({ queryKey: ["ipv6-allocations", name] });
    dataNetworkQuery.refetch();
  };

  const handleStaticDeleteConfirm = async () => {
    if (!deleteStatic || !accessToken || !name) return;

    try {
      await deleteStaticIp(
        accessToken,
        name,
        deleteStatic.imsi,
        deleteStatic.ipVersion,
      );
      setDeleteStatic(null);
      invalidateStaticIps();
      showSnackbar("Static IP deleted successfully.", "success");
    } catch (err) {
      setDeleteStatic(null);
      showSnackbar(
        `Failed to delete static IP: ${err instanceof Error ? err.message : "Unknown error"}`,
        "error",
      );
    }
  };

  const staticActionsColumn = useCallback(
    (ipVersion: string): GridColDef<APIIPAllocation> => ({
      field: "actions",
      headerName: "Actions",
      width: 100,
      renderCell: (params: GridRenderCellParams<APIIPAllocation>) => {
        const dynamic = params.row.type !== "static";

        return (
          <Box sx={{ display: "flex", alignItems: "center", height: "100%" }}>
            <Tooltip title={dynamic ? "Dynamic allocation" : ""}>
              <Box component="span" sx={{ display: "flex" }}>
                <IconButton
                  color="primary"
                  size="small"
                  aria-label="Edit static IP"
                  disabled={dynamic}
                  onClick={(e: React.MouseEvent) => {
                    e.stopPropagation();
                    setStaticModal({
                      mode: "edit",
                      imsi: params.row.imsi,
                      ipVersion,
                      address: params.row.address,
                      active: params.row.session_id != null,
                    });
                  }}
                >
                  <EditIcon fontSize="small" />
                </IconButton>
                <IconButton
                  size="small"
                  color="primary"
                  aria-label="Delete static IP"
                  disabled={dynamic}
                  onClick={(e: React.MouseEvent) => {
                    e.stopPropagation();
                    setDeleteStatic({
                      imsi: params.row.imsi,
                      ipVersion,
                      address: params.row.address,
                      active: params.row.session_id != null,
                    });
                  }}
                >
                  <DeleteIcon fontSize="small" />
                </IconButton>
              </Box>
            </Tooltip>
          </Box>
        );
      },
    }),
    [],
  );

  const allocationColumns: GridColDef<APIIPAllocation>[] = useMemo(() => {
    const cols: GridColDef<APIIPAllocation>[] = [
      {
        field: "address",
        headerName: "Address",
        flex: 1,
        minWidth: 140,
        renderCell: (params: GridRenderCellParams<APIIPAllocation>) => (
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              width: "100%",
              height: "100%",
            }}
          >
            <Typography variant="body2">{params.row.address}</Typography>
          </Box>
        ),
      },
      {
        field: "imsi",
        headerName: "Subscriber",
        flex: 1,
        minWidth: 140,
        renderCell: (params: GridRenderCellParams<APIIPAllocation>) => (
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              width: "100%",
              height: "100%",
            }}
          >
            <RouterLink
              to={`/subscribers/${roamerPartners?.[params.row.imsi] === undefined ? "" : "roamers/"}${params.row.imsi}`}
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
        field: "type",
        headerName: "Type",
        width: 120,
        renderCell: (params: GridRenderCellParams<APIIPAllocation>) => (
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              width: "100%",
              height: "100%",
            }}
          >
            <Chip
              size="small"
              label={params.row.type}
              color={params.row.type === "static" ? "primary" : "default"}
              variant="outlined"
            />
          </Box>
        ),
      },
      {
        field: "session_id",
        headerName: "Session ID",
        flex: 0.5,
        minWidth: 100,
        renderCell: (params: GridRenderCellParams<APIIPAllocation>) => (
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
              sx={
                params.row.session_id != null ? {} : { color: "text.secondary" }
              }
            >
              {params.row.session_id != null ? params.row.session_id : "—"}
            </Typography>
          </Box>
        ),
      },
    ];

    if (canEdit) {
      cols.push(staticActionsColumn("ipv4"));
    }

    return cols;
  }, [theme, canEdit, staticActionsColumn, roamerPartners]);

  const ipv6AllocationColumns: GridColDef<APIIPAllocation>[] = useMemo(() => {
    const cols: GridColDef<APIIPAllocation>[] = [
      {
        field: "address",
        headerName: "Prefix",
        flex: 1,
        minWidth: 180,
        renderCell: (params: GridRenderCellParams<APIIPAllocation>) => (
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              width: "100%",
              height: "100%",
            }}
          >
            <Typography variant="body2">
              {params.row.address.includes(":")
                ? `${params.row.address}/64`
                : params.row.address}
            </Typography>
          </Box>
        ),
      },
      {
        field: "imsi",
        headerName: "Subscriber",
        flex: 1,
        minWidth: 140,
        renderCell: (params: GridRenderCellParams<APIIPAllocation>) => (
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              width: "100%",
              height: "100%",
            }}
          >
            <RouterLink
              to={`/subscribers/${roamerPartners?.[params.row.imsi] === undefined ? "" : "roamers/"}${params.row.imsi}`}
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
        field: "type",
        headerName: "Type",
        width: 120,
        renderCell: (params: GridRenderCellParams<APIIPAllocation>) => (
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              width: "100%",
              height: "100%",
            }}
          >
            <Chip
              size="small"
              label={params.row.type}
              color={params.row.type === "static" ? "primary" : "default"}
              variant="outlined"
            />
          </Box>
        ),
      },
      {
        field: "session_id",
        headerName: "Session ID",
        flex: 0.5,
        minWidth: 100,
        renderCell: (params: GridRenderCellParams<APIIPAllocation>) => (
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
              sx={
                params.row.session_id != null ? {} : { color: "text.secondary" }
              }
            >
              {params.row.session_id != null ? params.row.session_id : "—"}
            </Typography>
          </Box>
        ),
      },
    ];

    if (canEdit) {
      cols.push(staticActionsColumn("ipv6"));
    }

    return cols;
  }, [theme, canEdit, staticActionsColumn, roamerPartners]);

  const allocationRowCount = allocationsQuery.data?.total_count;
  const ipv6AllocationRowCount = ipv6AllocationsQuery.data?.total_count;

  const allocationsGridTemplateColumns = useMemo(
    () =>
      splitGridColumns(
        columnsMinWidth(allocationColumns),
        columnsMinWidth(ipv6AllocationColumns),
      ),
    [allocationColumns, ipv6AllocationColumns],
  );

  const dataNetworkLoading = (
    <>
      <Box
        sx={{
          display: "grid",
          gridTemplateColumns: { xs: "1fr", md: "1fr 1fr" },
          gap: 3,
        }}
      >
        <Skeleton variant="rounded" height={220} />
        <Skeleton variant="rounded" height={220} />
      </Box>
      <Skeleton variant="rounded" height={300} sx={{ mt: 3 }} />
    </>
  );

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
            parent={{ label: "Data Networks", to: "/networking/data-networks" }}
            title={name ?? ""}
          />
        </Box>
        {canEdit && (
          <Box sx={{ display: "flex", gap: 1 }}>
            <Button
              variant="outlined"
              color="error"
              onClick={() => setDeleteConfirmOpen(true)}
            >
              Delete
            </Button>
          </Box>
        )}
      </Box>

      <QueryState
        query={dataNetworkQuery}
        resource="this data network"
        loading={dataNetworkLoading}
      >
        {(dataNetwork) => {
          const hasIpv4Pool = !!dataNetwork.ipv4_pool;
          const hasIpv6Pool = !!dataNetwork.ipv6_pool;
          const ipAlloc = dataNetwork.ip_allocation;
          const poolSize = ipAlloc?.pool_size ?? 0;
          const allocated = ipAlloc?.allocated ?? 0;
          const utilPercent = poolSize > 0 ? (allocated / poolSize) * 100 : 0;
          const ipv6Alloc = dataNetwork.ipv6_allocation;
          const ipv6PoolSize = ipv6Alloc?.pool_size ?? 0;
          const ipv6Allocated = ipv6Alloc?.allocated ?? 0;
          const ipv6UtilPercent =
            ipv6PoolSize > 0 ? (ipv6Allocated / ipv6PoolSize) * 100 : 0;

          return (
            <>
              <Box
                sx={{
                  display: "grid",
                  gridTemplateColumns: { xs: "1fr", md: "1fr 1fr" },
                  gap: 3,
                  alignItems: "stretch",
                }}
              >
                <Card
                  variant="outlined"
                  sx={{
                    height: "100%",
                    display: "flex",
                    flexDirection: "column",
                  }}
                >
                  <CardContent
                    sx={{ flex: 1, display: "flex", flexDirection: "column" }}
                  >
                    <Box
                      sx={{
                        display: "flex",
                        alignItems: "center",
                        justifyContent: "space-between",
                        mb: 1.5,
                      }}
                    >
                      <Typography variant="h6">Configuration</Typography>
                      {canEdit && (
                        <IconButton
                          size="small"
                          color="primary"
                          onClick={() => setEditModalOpen(true)}
                          aria-label="Edit configuration"
                        >
                          <EditIcon fontSize="small" />
                        </IconButton>
                      )}
                    </Box>
                    <Table
                      size="small"
                      sx={{
                        "& tr:last-child td": { borderBottom: "none" },
                      }}
                    >
                      <TableBody>
                        <TableRow>
                          <TableCell sx={labelCellSx}>IPv4 Pool</TableCell>
                          <TableCell sx={valueCellSx}>
                            <Typography variant="body2">
                              {dataNetwork.ipv4_pool || "—"}
                            </Typography>
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>IPv6 Pool</TableCell>
                          <TableCell sx={valueCellSx}>
                            <Typography variant="body2">
                              {dataNetwork.ipv6_pool || "—"}
                            </Typography>
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>DNS</TableCell>
                          <TableCell sx={valueCellSx}>
                            <Typography variant="body2">
                              {dataNetwork.dns || "—"}
                            </Typography>
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>MTU</TableCell>
                          <TableCell sx={valueCellSx}>
                            {dataNetwork.mtu || "—"}
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>IMS</TableCell>
                          <TableCell sx={valueCellSx}>
                            {dataNetwork.ims ? "Yes" : "No"}
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>
                            Emergency calls
                          </TableCell>
                          <TableCell sx={valueCellSx}>
                            {dataNetwork.emergency ? "Yes" : "No"}
                          </TableCell>
                        </TableRow>
                      </TableBody>
                    </Table>
                  </CardContent>
                </Card>

                <Card
                  variant="outlined"
                  sx={{
                    height: "100%",
                    display: "flex",
                    flexDirection: "column",
                  }}
                >
                  <CardContent
                    sx={{ flex: 1, display: "flex", flexDirection: "column" }}
                  >
                    <Typography variant="h6" sx={{ mb: 1.5 }}>
                      Status
                    </Typography>
                    <Table
                      size="small"
                      sx={{
                        "& tr:last-child td": { borderBottom: "none" },
                      }}
                    >
                      <TableBody>
                        <TableRow>
                          <TableCell sx={labelCellSx}>
                            Active Sessions
                          </TableCell>
                          <TableCell sx={valueCellSx}>
                            <Chip
                              size="small"
                              label={dataNetwork.status?.sessions ?? 0}
                              variant="outlined"
                            />
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>
                            IPv4 Pool Utilization
                          </TableCell>
                          <TableCell sx={valueCellSx}>
                            {hasIpv4Pool ? (
                              <Box
                                sx={{
                                  display: "flex",
                                  alignItems: "center",
                                  gap: 1,
                                }}
                              >
                                <LinearProgress
                                  variant="determinate"
                                  value={Math.min(utilPercent, 100)}
                                  sx={{ flex: 1, height: 8, borderRadius: 4 }}
                                />
                                <Typography
                                  variant="body2"
                                  sx={{ whiteSpace: "nowrap" }}
                                >
                                  {allocated.toLocaleString()} /{" "}
                                  {poolSize.toLocaleString()}
                                </Typography>
                              </Box>
                            ) : (
                              <Typography variant="body2">—</Typography>
                            )}
                          </TableCell>
                        </TableRow>
                        <TableRow>
                          <TableCell sx={labelCellSx}>
                            IPv6 Pool Utilization
                          </TableCell>
                          <TableCell sx={valueCellSx}>
                            {hasIpv6Pool ? (
                              <Box
                                sx={{
                                  display: "flex",
                                  alignItems: "center",
                                  gap: 1,
                                }}
                              >
                                <LinearProgress
                                  variant="determinate"
                                  value={Math.min(ipv6UtilPercent, 100)}
                                  sx={{ flex: 1, height: 8, borderRadius: 4 }}
                                />
                                <Typography
                                  variant="body2"
                                  sx={{ whiteSpace: "nowrap" }}
                                >
                                  {ipv6Allocated.toLocaleString()} /{" "}
                                  {ipv6PoolSize.toLocaleString()}
                                </Typography>
                              </Box>
                            ) : (
                              <Typography variant="body2">—</Typography>
                            )}
                          </TableCell>
                        </TableRow>
                      </TableBody>
                    </Table>
                  </CardContent>
                </Card>
              </Box>

              {accessToken && name && (
                <DataNetworkSlices
                  accessToken={accessToken}
                  dataNetwork={name}
                  ims={dataNetwork.ims}
                  emergency={dataNetwork.emergency}
                  slices={sliceDataNetworks.slices}
                  snssais={sliceDataNetworks.snssais}
                  pairs={sliceDataNetworks.pairs}
                  networkInstances={(
                    interfacesQuery.data?.network_instances ?? []
                  ).map((ni) => ni.name)}
                  canEdit={canEdit}
                  onError={(message) => showSnackbar(message, "error")}
                />
              )}

              <Box sx={{ mt: 3 }}>
                <Box
                  sx={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    mb: 1.5,
                  }}
                >
                  <Typography variant="h6">IP Allocations</Typography>
                  {canEdit && (
                    <Tooltip
                      title={
                        hasIpv4Pool || hasIpv6Pool
                          ? ""
                          : "This data network has no IP pool."
                      }
                    >
                      <span>
                        <Button
                          variant="outlined"
                          size="small"
                          startIcon={<AddIcon />}
                          onClick={() => setStaticModal({ mode: "create" })}
                          disabled={!hasIpv4Pool && !hasIpv6Pool}
                        >
                          Add static IP
                        </Button>
                      </span>
                    </Tooltip>
                  )}
                </Box>
                <Box
                  sx={{
                    display: "grid",
                    gridTemplateColumns: allocationsGridTemplateColumns,
                    gap: 2,
                    alignItems: "start",
                  }}
                >
                  {hasIpv4Pool && (
                    <Box>
                      <Typography variant="subtitle1" sx={{ mb: 1 }}>
                        {allocationRowCount === undefined
                          ? "IPv4 Allocations"
                          : `IPv4 Allocations (${allocationRowCount.toLocaleString()})`}
                      </Typography>
                      <QueryState
                        query={allocationsQuery}
                        resource="IPv4 allocations"
                        loading={
                          <Skeleton
                            variant="rounded"
                            height={EMBEDDED_GRID_HEIGHT}
                          />
                        }
                      >
                        {(data) => (
                          <EntityGrid<APIIPAllocation>
                            rows={data.items ?? []}
                            columns={allocationColumns}
                            getRowId={(row) => row.address}
                            paginationMode="server"
                            rowCount={data.total_count ?? 0}
                            paginationModel={allocPaginationModel}
                            onPaginationModelChange={setAllocPaginationModel}
                            variant="embedded"
                            height={
                              (data.total_count ?? 0) === 0
                                ? undefined
                                : EMBEDDED_GRID_HEIGHT
                            }
                          />
                        )}
                      </QueryState>
                    </Box>
                  )}
                  {hasIpv6Pool && (
                    <Box>
                      <Typography variant="subtitle1" sx={{ mb: 1 }}>
                        {ipv6AllocationRowCount === undefined
                          ? "IPv6 Allocations"
                          : `IPv6 Allocations (${ipv6AllocationRowCount.toLocaleString()})`}
                      </Typography>
                      <QueryState
                        query={ipv6AllocationsQuery}
                        resource="IPv6 allocations"
                        loading={
                          <Skeleton
                            variant="rounded"
                            height={EMBEDDED_GRID_HEIGHT}
                          />
                        }
                      >
                        {(data) => (
                          <EntityGrid<APIIPAllocation>
                            rows={data.items ?? []}
                            columns={ipv6AllocationColumns}
                            getRowId={(row) => row.address}
                            paginationMode="server"
                            rowCount={data.total_count ?? 0}
                            paginationModel={ipv6AllocPaginationModel}
                            onPaginationModelChange={
                              setIpv6AllocPaginationModel
                            }
                            variant="embedded"
                            height={
                              (data.total_count ?? 0) === 0
                                ? undefined
                                : EMBEDDED_GRID_HEIGHT
                            }
                          />
                        )}
                      </QueryState>
                    </Box>
                  )}
                </Box>
              </Box>

              <Box sx={{ mt: 4 }}>
                <Box
                  sx={{
                    display: "flex",
                    justifyContent: "space-between",
                    alignItems: "center",
                    mb: 1.5,
                  }}
                >
                  <Typography variant="h6">Framed Routes</Typography>
                  {canEdit && (
                    <Tooltip
                      title={
                        isNATEnabled
                          ? "Framed routes require NAT to be disabled."
                          : ""
                      }
                    >
                      <span>
                        <Button
                          variant="outlined"
                          size="small"
                          startIcon={<AddIcon />}
                          onClick={() => setFramedModal({ mode: "create" })}
                          disabled={isNATEnabled}
                        >
                          Add framed route
                        </Button>
                      </span>
                    </Tooltip>
                  )}
                </Box>
                <QueryState query={framedRoutesQuery} resource="framed routes">
                  {(framedRoutes) => (
                    <EntityGrid<FramedRoute>
                      rows={framedRoutes}
                      columns={framedColumns}
                      getRowId={(row) => row.imsi}
                      getRowHeight={() => "auto"}
                      hideFooter
                      variant="embedded"
                    />
                  )}
                </QueryState>
              </Box>

              {isEditModalOpen && (
                <EditDataNetworkModal
                  open
                  onClose={() => setEditModalOpen(false)}
                  onSuccess={() => {
                    dataNetworkQuery.refetch();
                    showSnackbar(
                      "Data network updated successfully.",
                      "success",
                    );
                  }}
                  initialData={dataNetwork}
                />
              )}
              {staticModal && (
                <CreateStaticIpModal
                  open
                  onClose={() => setStaticModal(null)}
                  onSuccess={() => {
                    invalidateStaticIps();
                    showSnackbar(
                      staticModal.mode === "edit"
                        ? "Static IP updated successfully."
                        : "Static IP created successfully.",
                      "success",
                    );
                  }}
                  dataNetwork={name!}
                  ipv4Pool={dataNetwork.ipv4_pool}
                  ipv6Pool={dataNetwork.ipv6_pool}
                  edit={
                    staticModal.mode === "edit"
                      ? {
                          imsi: staticModal.imsi,
                          ipVersion: staticModal.ipVersion,
                          address: staticModal.address,
                        }
                      : undefined
                  }
                />
              )}
            </>
          );
        }}
      </QueryState>

      {isDeleteConfirmOpen && (
        <DeleteConfirmationModal
          open
          onClose={() => setDeleteConfirmOpen(false)}
          onConfirm={handleDeleteConfirm}
          title="Confirm Deletion"
          description={`Are you sure you want to delete the data network "${name}"? This action cannot be undone.`}
        />
      )}
      {deleteStatic && (
        <DeleteConfirmationModal
          open
          onClose={() => setDeleteStatic(null)}
          onConfirm={handleStaticDeleteConfirm}
          title="Confirm Deletion"
          description={
            deleteStatic.active
              ? `Remove the static IP ${deleteStatic.address} (${deleteStatic.ipVersion}) for subscriber ${deleteStatic.imsi}? This subscriber has an active session, which will be released; they will reconnect with a dynamic address.`
              : `Remove the static IP ${deleteStatic.address} (${deleteStatic.ipVersion}) for subscriber ${deleteStatic.imsi}? They will be assigned a dynamic address on their next attach.`
          }
        />
      )}
      {framedModal && (
        <CreateFramedRouteModal
          open
          onClose={() => setFramedModal(null)}
          onSuccess={() => {
            invalidateFramed();
            showSnackbar(
              framedModal.mode === "edit"
                ? "Framed routes updated successfully."
                : "Framed routes created successfully.",
              "success",
            );
          }}
          dataNetwork={name!}
          edit={
            framedModal.mode === "edit"
              ? {
                  imsi: framedModal.imsi,
                  ipv4: framedModal.ipv4,
                  ipv6: framedModal.ipv6,
                }
              : undefined
          }
        />
      )}
      {deleteFramed && (
        <DeleteConfirmationModal
          open
          onClose={() => setDeleteFramed(null)}
          onConfirm={handleFramedDeleteConfirm}
          title="Confirm Deletion"
          description={`Remove all framed routes for subscriber ${deleteFramed.imsi}? This releases the subscriber's active session so it re-establishes without them.`}
        />
      )}
    </Box>
  );
};

export default DataNetworkDetail;
