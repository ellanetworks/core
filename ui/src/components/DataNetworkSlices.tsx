// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useState } from "react";
import { Box, Button, IconButton, Tooltip, Typography } from "@mui/material";
import AddIcon from "@mui/icons-material/Add";
import DeleteIcon from "@mui/icons-material/Delete";
import EditIcon from "@mui/icons-material/Edit";
import { useQueryClient } from "@tanstack/react-query";
import { type GridColDef, type GridRenderCellParams } from "@mui/x-data-grid";
import EntityGrid from "@/components/grid/EntityGrid";
import ServeOnSliceModal from "@/components/ServeOnSliceModal";
import DeleteConfirmationModal from "@/components/DeleteConfirmationModal";
import { deleteSliceDataNetwork } from "@/queries/slice_data_networks";
import {
  sliceDataNetworksKey,
  type SliceDataNetwork,
} from "@/hooks/useSliceDataNetworks";

interface DataNetworkSlicesProps {
  accessToken: string;
  dataNetwork: string;
  ims: boolean;
  emergency: boolean;
  slices: string[];
  snssais?: Record<string, { sst: number; sd: string }>;
  pairs: SliceDataNetwork[];
  networkInstances: string[];
  canEdit: boolean;
  onError: (message: string) => void;
}

const DataNetworkSlices: React.FC<DataNetworkSlicesProps> = ({
  accessToken,
  dataNetwork,
  ims,
  emergency,
  slices,
  snssais = {},
  pairs,
  networkInstances,
  canEdit,
  onError,
}) => {
  const queryClient = useQueryClient();
  const served = pairs.filter((p) => p.data_network === dataNetwork);

  const enabled = (value: boolean) => (value ? "Enabled" : "Disabled");
  const columns: GridColDef<SliceDataNetwork>[] = [
    {
      field: "slice",
      headerName: "Slice",
      flex: 1,
      minWidth: 140,
      renderCell: (params: GridRenderCellParams<SliceDataNetwork>) => {
        const snssai = snssais[params.row.slice];
        return (
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              height: "100%",
              gap: 1,
            }}
          >
            <Typography variant="body2">{params.row.slice}</Typography>
            {snssai && (
              <Typography variant="caption" color="textSecondary">
                {`SST ${snssai.sst}`}
                {snssai.sd && ` · SD ${snssai.sd}`}
              </Typography>
            )}
          </Box>
        );
      },
    },
    {
      field: "nat",
      headerName: "NAT",
      flex: 0.6,
      minWidth: 90,
      valueGetter: (_v, row) => enabled(row.nat),
    },
    {
      field: "local_switch",
      headerName: "Local switch",
      flex: 0.6,
      minWidth: 110,
      valueGetter: (_v, row) => enabled(row.local_switch),
    },
    {
      field: "network_instance",
      headerName: "Network instance",
      flex: 0.8,
      minWidth: 140,
      valueGetter: (_v, row) => row.network_instance || "default",
    },
    ...(canEdit
      ? [
          {
            field: "actions",
            headerName: "Actions",
            width: 100,
            sortable: false,
            renderCell: (params: GridRenderCellParams<SliceDataNetwork>) => (
              <Box
                sx={{ display: "flex", alignItems: "center", height: "100%" }}
              >
                <IconButton
                  color="primary"
                  size="small"
                  aria-label={`Edit ${params.row.slice}`}
                  onClick={() => setEditing(params.row)}
                >
                  <EditIcon fontSize="small" />
                </IconButton>
                <Tooltip title="Stop serving on this slice">
                  <IconButton
                    color="primary"
                    size="small"
                    aria-label={`Stop serving on ${params.row.slice}`}
                    onClick={() => setRemoving(params.row.slice)}
                  >
                    <DeleteIcon fontSize="small" />
                  </IconButton>
                </Tooltip>
              </Box>
            ),
          } as GridColDef<SliceDataNetwork>,
        ]
      : []),
  ];
  const unserved = slices.filter((s) => !served.some((p) => p.slice === s));
  const serveBlocked =
    emergency && served.length > 0
      ? "Emergency data networks are served by one slice."
      : unserved.length === 0
        ? "Every slice already serves this data network."
        : "";
  const [serving, setServing] = useState(false);
  const [editing, setEditing] = useState<SliceDataNetwork | null>(null);
  const [removing, setRemoving] = useState<string | null>(null);

  const run = async (action: () => Promise<void>, failure: string) => {
    try {
      await action();
    } catch (error) {
      onError(`${failure}: ${String(error)}`);
    } finally {
      await queryClient.invalidateQueries({ queryKey: sliceDataNetworksKey });
    }
  };

  const remove = (slice: string) =>
    run(
      () => deleteSliceDataNetwork(accessToken, slice, dataNetwork),
      `Failed to stop serving ${dataNetwork} on slice ${slice}`,
    );

  return (
    <Box sx={{ mt: 4 }}>
      <Box
        sx={{
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          mb: 0.5,
        }}
      >
        <Typography variant="h6">Slices</Typography>
        {canEdit && (
          <Tooltip title={serveBlocked}>
            <span>
              <Button
                variant="outlined"
                size="small"
                startIcon={<AddIcon />}
                disabled={!!serveBlocked}
                onClick={() => setServing(true)}
              >
                Serve on slice
              </Button>
            </span>
          </Tooltip>
        )}
      </Box>
      <Typography variant="body2" color="textSecondary" sx={{ mb: 1.5 }}>
        The slices on which phones can use this data network.
      </Typography>
      <EntityGrid<SliceDataNetwork>
        rows={served}
        columns={columns}
        getRowId={(row) => row.slice}
        hideFooter
        variant="embedded"
      />
      {removing && (
        <DeleteConfirmationModal
          open
          onClose={() => setRemoving(null)}
          onConfirm={async () => {
            await remove(removing);
            setRemoving(null);
          }}
          title="Stop Serving on Slice"
          description={`Stop serving ${dataNetwork} on slice ${removing}? Its sessions on this slice end.`}
        />
      )}
      {editing && (
        <ServeOnSliceModal
          open
          onClose={() => setEditing(null)}
          onSuccess={() =>
            queryClient.invalidateQueries({ queryKey: sliceDataNetworksKey })
          }
          dataNetwork={dataNetwork}
          ims={ims}
          emergency={emergency}
          slices={[editing.slice]}
          networkInstances={networkInstances}
          initial={editing}
        />
      )}
      {serving && (
        <ServeOnSliceModal
          open
          onClose={() => setServing(false)}
          onSuccess={() =>
            queryClient.invalidateQueries({ queryKey: sliceDataNetworksKey })
          }
          dataNetwork={dataNetwork}
          ims={ims}
          emergency={emergency}
          slices={unserved}
          networkInstances={networkInstances}
        />
      )}
    </Box>
  );
};

export default DataNetworkSlices;
