// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useState } from "react";
import {
  Alert,
  Box,
  Button,
  IconButton,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  Tooltip,
  Typography,
} from "@mui/material";
import AddIcon from "@mui/icons-material/Add";
import DeleteIcon from "@mui/icons-material/Delete";
import EditIcon from "@mui/icons-material/Edit";
import { useQueryClient } from "@tanstack/react-query";
import ServeOnSliceModal from "@/components/ServeOnSliceModal";
import DeleteConfirmationModal from "@/components/DeleteConfirmationModal";
import { deleteSliceDataNetwork } from "@/queries/slice_data_networks";
import {
  sliceDataNetworksKey,
  type SliceDataNetwork,
} from "@/hooks/useSliceDataNetworks";

const readyUPFCount = (n: number) => `${n} ready UPF${n === 1 ? "" : "s"}`;

interface DataNetworkSlicesProps {
  accessToken: string;
  dataNetwork: string;
  ims: boolean;
  emergency: boolean;
  slices: string[];
  snssais?: Record<string, { sst: number; sd: string }>;
  pairs: SliceDataNetwork[];
  networkInstances: string[];
  readyUPFs?: { networkInstances: string[] }[];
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
  readyUPFs,
  canEdit,
  onError,
}) => {
  const queryClient = useQueryClient();
  const served = pairs.filter((p) => p.data_network === dataNetwork);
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
      {served.length === 0 && (
        <Alert severity="info" sx={{ mb: 2 }}>
          No slice serves this data network yet, so no policy can use it.
        </Alert>
      )}
      {served.length > 0 && (
        <Table size="small" sx={{ mb: 2 }}>
          <TableHead>
            <TableRow>
              <TableCell>Slice</TableCell>
              <TableCell>NAT</TableCell>
              <TableCell>Local switch</TableCell>
              <TableCell>Network instance</TableCell>
              {canEdit && <TableCell align="right">Actions</TableCell>}
            </TableRow>
          </TableHead>
          <TableBody>
            {served.map((p) => (
              <TableRow key={p.slice}>
                <TableCell>
                  {p.slice}
                  {snssais[p.slice] && (
                    <Typography
                      variant="caption"
                      color="textSecondary"
                      component="div"
                    >
                      {`SST ${snssais[p.slice].sst}`}
                      {snssais[p.slice].sd && ` · SD ${snssais[p.slice].sd}`}
                    </Typography>
                  )}
                </TableCell>
                <TableCell>{p.nat ? "Enabled" : "Disabled"}</TableCell>
                <TableCell>{p.local_switch ? "Enabled" : "Disabled"}</TableCell>
                <TableCell>
                  {p.network_instance || "default"}
                  {readyUPFs && (
                    <Typography
                      variant="caption"
                      color="textSecondary"
                      component="div"
                    >
                      {readyUPFCount(
                        readyUPFs.filter((upf) =>
                          upf.networkInstances.includes(
                            p.network_instance || "default",
                          ),
                        ).length,
                      )}
                    </Typography>
                  )}
                </TableCell>
                {canEdit && (
                  <TableCell align="right">
                    <IconButton
                      color="primary"
                      size="small"
                      aria-label={`Edit ${p.slice}`}
                      onClick={() => setEditing(p)}
                    >
                      <EditIcon fontSize="small" />
                    </IconButton>
                    <Tooltip title="Stop serving on this slice">
                      <IconButton
                        color="primary"
                        size="small"
                        aria-label={`Stop serving on ${p.slice}`}
                        onClick={() => setRemoving(p.slice)}
                      >
                        <DeleteIcon fontSize="small" />
                      </IconButton>
                    </Tooltip>
                  </TableCell>
                )}
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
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
