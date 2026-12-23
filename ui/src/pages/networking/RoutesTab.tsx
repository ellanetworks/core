// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { useState, useMemo, useCallback } from "react";
import { Box, Button, Chip, IconButton, Tooltip } from "@mui/material";
import { Delete as DeleteIcon } from "@mui/icons-material";
import { useQuery } from "@tanstack/react-query";
import {
  type GridColDef,
  type GridRenderCellParams,
  type GridPaginationModel,
} from "@mui/x-data-grid";
import EntityGrid from "@/components/grid/EntityGrid";
import {
  listRoutes,
  deleteRoute,
  type ListRoutesResponse,
  type APIRoute,
} from "@/queries/routes";
import CreateRouteModal from "@/components/CreateRouteModal";
import DeleteConfirmationModal from "@/components/DeleteConfirmationModal";
import EmptyState from "@/components/EmptyState";
import QueryState from "@/components/QueryState";
import ListPageHeader from "@/components/ListPageHeader";
import { useNetworkingContext } from "./types";
import { PRODUCT } from "@/utils/product";

export default function RoutesTab() {
  const { accessToken, canEdit, showSnackbar } = useNetworkingContext();
  const [pagination, setPagination] = useState<GridPaginationModel>({
    page: 0,
    pageSize: 25,
  });

  const routesQuery = useQuery<ListRoutesResponse>({
    queryKey: ["routes", pagination.page, pagination.pageSize],
    queryFn: () =>
      listRoutes(accessToken || "", pagination.page + 1, pagination.pageSize),
    enabled: !!accessToken,
    refetchOnWindowFocus: true,
    placeholderData: (prev) => prev,
  });

  const refetch = () => void routesQuery.refetch();

  const [isCreateOpen, setCreateOpen] = useState(false);
  const [isDeleteOpen, setDeleteOpen] = useState(false);
  const [selectedRouteId, setSelectedRouteId] = useState<number | null>(null);

  const handleRequestDelete = useCallback((routeID: number) => {
    setSelectedRouteId(routeID);
    setDeleteOpen(true);
  }, []);

  const handleConfirmDelete = async () => {
    if (selectedRouteId == null || !accessToken) return;
    try {
      await deleteRoute(accessToken, selectedRouteId);
      setDeleteOpen(false);
      showSnackbar(
        `Route "${selectedRouteId}" deleted successfully.`,
        "success",
      );
      refetch();
    } catch (error: unknown) {
      setDeleteOpen(false);
      showSnackbar(
        `Failed to delete route "${selectedRouteId}": ${String(error)}`,
        "error",
      );
    } finally {
      setSelectedRouteId(null);
    }
  };

  const description = `Manage the routing table for subscriber traffic. Created routes are applied as kernel routes on the node running ${PRODUCT.name}.`;

  const columns: GridColDef<APIRoute>[] = useMemo(() => {
    return [
      { field: "id", headerName: "ID", width: 70 },
      {
        field: "destination",
        headerName: "Destination",
        flex: 1,
        minWidth: 120,
      },
      { field: "gateway", headerName: "Gateway", flex: 1, minWidth: 120 },
      { field: "interface", headerName: "Interface", flex: 1, minWidth: 100 },
      { field: "metric", headerName: "Metric", width: 80 },
      {
        field: "source",
        headerName: "Source",
        flex: 0.5,
        minWidth: 80,
        renderCell: (params: GridRenderCellParams<APIRoute>) => {
          const source = params.row.source;
          return (
            <Chip
              size="small"
              label={source === "bgp" ? "BGP" : "Static"}
              color={source === "bgp" ? "info" : "default"}
              variant="outlined"
            />
          );
        },
      },
      ...(canEdit
        ? [
            {
              field: "actions",
              headerName: "Actions",
              width: 100,
              sortable: false,
              disableColumnMenu: true,
              renderCell: (p: GridRenderCellParams<APIRoute>) => (
                <Box
                  sx={{ display: "flex", alignItems: "center", height: "100%" }}
                >
                  <Tooltip
                    title={p.row.source === "bgp" ? "Learned via BGP" : ""}
                  >
                    <span>
                      <IconButton
                        color="primary"
                        size="small"
                        aria-label="Delete"
                        disabled={p.row.source === "bgp"}
                        onClick={() => handleRequestDelete(p.row.id)}
                      >
                        <DeleteIcon fontSize="small" />
                      </IconButton>
                    </span>
                  </Tooltip>
                </Box>
              ),
            } as GridColDef<APIRoute>,
          ]
        : []),
    ];
  }, [canEdit, handleRequestDelete]);

  const knownCount = routesQuery.data?.total_count;

  return (
    <Box sx={{ width: "100%", mt: 2 }}>
      <ListPageHeader
        title="Routes"
        count={knownCount}
        description={description}
        variant="section"
        action={
          canEdit && (
            <Button
              variant="contained"
              color="success"
              onClick={() => setCreateOpen(true)}
            >
              Create
            </Button>
          )
        }
      />

      <QueryState
        query={routesQuery}
        resource="routes"
        isEmpty={(data) => (data.total_count ?? 0) === 0}
        empty={
          <EmptyState
            primaryText="No routes yet"
            secondaryText={
              canEdit
                ? "Create a route so UEs can reach external networks."
                : "Ask an administrator to create a route."
            }
          />
        }
      >
        {(data) => (
          <EntityGrid<APIRoute>
            rows={data.items ?? []}
            columns={columns}
            getRowId={(row) =>
              row.source === "bgp"
                ? `bgp-${row.destination}-${row.gateway}`
                : row.id
            }
            paginationMode="server"
            rowCount={data.total_count ?? 0}
            paginationModel={pagination}
            onPaginationModelChange={setPagination}
          />
        )}
      </QueryState>

      {isCreateOpen && (
        <CreateRouteModal
          open
          onClose={() => setCreateOpen(false)}
          onSuccess={() => {
            refetch();
            showSnackbar("Route created successfully.", "success");
          }}
        />
      )}
      {isDeleteOpen && (
        <DeleteConfirmationModal
          open
          onClose={() => setDeleteOpen(false)}
          onConfirm={handleConfirmDelete}
          title="Confirm Deletion"
          description={`Are you sure you want to delete the route "${selectedRouteId}"? This action cannot be undone.`}
        />
      )}
    </Box>
  );
}
