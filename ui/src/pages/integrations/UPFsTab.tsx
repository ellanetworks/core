// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Alert,
  Box,
  Button,
  Chip,
  IconButton,
  Skeleton,
  Stack,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableRow,
  Tooltip,
  Typography,
} from "@mui/material";
import { useTheme } from "@mui/material/styles";
import {
  Add as AddIcon,
  Delete as DeleteIcon,
  PauseCircleOutlined as PauseCircleOutlinedIcon,
  PlayCircleOutlined as PlayCircleOutlinedIcon,
  Visibility as VisibilityIcon,
  VisibilityOff as VisibilityOffIcon,
} from "@mui/icons-material";
import AddUPFDialog from "@/components/AddUPFDialog";
import ConfirmDialog from "@/components/form/ConfirmDialog";
import { useAuth } from "@/contexts/AuthContext";
import { useSnackbar } from "@/contexts/SnackbarContext";
import {
  getUPFInventory,
  revokeUPF,
  setUPFAdmission,
  type UPFStatus,
} from "@/queries/integrations";
import { formatDateTime } from "@/utils/formatters";
import { TABLE_CONTAINER_SX } from "@/utils/layout";
import { useIntegrationsContext } from "./types";

type AdmissionAction = "drain" | "resume" | "enable-flows" | "disable-flows";

const stateLabels: Record<string, { label: string; color: ChipColor }> = {
  ready: { label: "Ready", color: "success" },
  draining: { label: "Draining", color: "warning" },
  synchronizing: { label: "Synchronizing", color: "default" },
  disconnected: { label: "Disconnected", color: "error" },
  "awaiting connection": { label: "Awaiting connection", color: "default" },
};

type ChipColor = "success" | "warning" | "error" | "default";

const StateChip: React.FC<{ state: string }> = ({ state }) => {
  const { label, color } = stateLabels[state] ?? {
    label: state,
    color: "default",
  };

  return <Chip label={label} color={color} size="small" variant="outlined" />;
};

const Muted = () => (
  <Typography variant="body2" color="textSecondary" component="span">
    —
  </Typography>
);

const Value: React.FC<{ values?: string[] }> = ({ values }) =>
  values && values.length > 0 ? (
    <Stack spacing={0.5}>
      {values.map((value) => (
        <span key={value}>{value}</span>
      ))}
    </Stack>
  ) : (
    <Muted />
  );

const errorMessage = (error: unknown) =>
  error instanceof Error ? error.message : "Unknown error occurred.";

export default function UPFsTab() {
  const { accessToken, authReady, role } = useAuth();
  const { canEdit } = useIntegrationsContext();
  const { showSnackbar } = useSnackbar();
  const theme = useTheme();
  const queryClient = useQueryClient();

  const [adding, setAdding] = useState(false);
  const [revoking, setRevoking] = useState<UPFStatus | null>(null);

  const query = useQuery({
    queryKey: ["integrations-upfs"],
    enabled: authReady && !!accessToken && !adding && !revoking,
    refetchInterval: 5000,
    queryFn: () => getUPFInventory(accessToken!),
    placeholderData: (prev) => prev,
  });

  const upfs = query.data?.items ?? [];
  const loading = query.isLoading && !query.data;
  const enrollmentEnabled = !!query.data?.enrollmentEnabled;
  const canInvite = role === "Admin" && enrollmentEnabled;
  const admissionEnabled = !!query.data?.admissionEnabled;

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["integrations-upfs"] });
  };

  const mutation = useMutation({
    mutationFn: ({ name, action }: { name: string; action: AdmissionAction }) =>
      setUPFAdmission(accessToken!, name, action),
    onSuccess: () => refresh(),
  });

  const admit = (upf: UPFStatus, action: AdmissionAction, done: string) => {
    mutation.mutate(
      { name: upf.name, action },
      {
        onSuccess: () => showSnackbar(done, "success"),
        onError: (error) => showSnackbar(errorMessage(error), "error"),
      },
    );
  };

  const handleRevoke = async () => {
    if (!revoking || !accessToken) return;
    try {
      await revokeUPF(accessToken, revoking.name);
      setRevoking(null);
      refresh();
      showSnackbar(`UPF ${revoking.name} revoked.`, "success");
    } catch (error) {
      showSnackbar(errorMessage(error), "error");
    }
  };

  const headerRowSx = {
    "& .MuiTableCell-root": {
      fontWeight: 600,
      backgroundColor: theme.palette.backgroundSubtle,
    },
  };

  const columns = 8 + (canEdit ? 1 : 0);

  return (
    <Box sx={{ mt: 3 }}>
      <Typography variant="body2" color="textSecondary" sx={{ mb: 2 }}>
        User plane functions that forward subscriber traffic between the radio
        and the data network.
      </Typography>

      {role === "Admin" && query.data && !enrollmentEnabled && (
        <Alert severity="info" sx={{ mb: 2 }}>
          Set upf-link.listen in the configuration file to enroll UPFs.
        </Alert>
      )}

      {query.isError && !query.data && (
        <Alert severity="error" sx={{ mb: 2 }}>
          Failed to load UPFs.
        </Alert>
      )}

      <Typography variant="subtitle1" sx={{ fontWeight: 600, mb: 2 }}>
        UPFs
      </Typography>
      <Stack
        direction="row"
        sx={{ alignItems: "center", justifyContent: "space-between", mb: 2 }}
      >
        <Typography variant="body2" color="textSecondary">
          The connection of this core to each UPF. Sessions count every core
          sharing the UPF.
        </Typography>
        {canInvite && (
          <Button
            variant="contained"
            color="success"
            size="small"
            startIcon={<AddIcon />}
            onClick={() => setAdding(true)}
            aria-label="Add UPF"
            sx={{ ml: 2, flexShrink: 0 }}
          >
            Add UPF
          </Button>
        )}
      </Stack>
      <TableContainer sx={{ ...TABLE_CONTAINER_SX, mb: 4 }}>
        <Table
          aria-label="UPFs"
          sx={{
            "& .MuiTableCell-root": { px: { xs: 1, sm: 1.5 } },
            "& .MuiTableCell-body": { overflowWrap: "anywhere" },
          }}
        >
          <TableHead sx={headerRowSx}>
            <TableRow>
              <TableCell>Name</TableCell>
              <TableCell sx={{ minWidth: 148 }}>Control address</TableCell>
              <TableCell sx={{ width: "1%", whiteSpace: "nowrap" }}>
                Sessions /<br />
                capacity
              </TableCell>
              <TableCell>Network instances</TableCell>
              <TableCell sx={{ minWidth: 116 }}>Advertised N3</TableCell>
              <TableCell sx={{ minWidth: 116 }}>Default N6</TableCell>
              <TableCell>Last seen</TableCell>
              <TableCell>Status</TableCell>
              {canEdit && (
                <TableCell align="right" sx={{ width: "1%" }}>
                  Actions
                </TableCell>
              )}
            </TableRow>
          </TableHead>
          <TableBody>
            {loading && (
              <TableRow>
                <TableCell colSpan={columns}>
                  <Skeleton variant="text" width={240} />
                </TableCell>
              </TableRow>
            )}
            {!loading && upfs.length === 0 && (
              <TableRow>
                <TableCell colSpan={columns}>
                  <Typography variant="body2" color="textSecondary">
                    No UPFs configured.
                  </Typography>
                </TableCell>
              </TableRow>
            )}
            {upfs.map((upf) => (
              <TableRow key={upf.name} sx={{ verticalAlign: "top" }}>
                <TableCell sx={{ whiteSpace: "nowrap" }}>{upf.name}</TableCell>
                <TableCell>
                  <Value values={upf.address ? [upf.address] : []} />
                </TableCell>
                <TableCell sx={{ whiteSpace: "nowrap" }}>
                  {upf.capacity ? (
                    <>
                      {upf.sessions} /<br />
                      {upf.capacity}
                    </>
                  ) : (
                    <Muted />
                  )}
                </TableCell>
                <TableCell>
                  <Value values={upf.networkInstances} />
                </TableCell>
                <TableCell>
                  <Value values={upf.advertisedN3} />
                </TableCell>
                <TableCell>
                  <Value values={upf.defaultN6} />
                </TableCell>
                <TableCell>
                  {upf.lastSeen ? formatDateTime(upf.lastSeen) : <Muted />}
                </TableCell>
                <TableCell>
                  <StateChip state={upf.state} />
                </TableCell>
                {canEdit && (
                  <TableCell align="right" sx={{ whiteSpace: "nowrap" }}>
                    {admissionEnabled && upf.capacity > 0 && (
                      <Tooltip
                        title={
                          upf.draining
                            ? "Resume new sessions"
                            : "Drain: stop new sessions"
                        }
                        arrow
                      >
                        <IconButton
                          size="small"
                          disabled={mutation.isPending}
                          onClick={() =>
                            admit(
                              upf,
                              upf.draining ? "resume" : "drain",
                              upf.draining
                                ? `UPF ${upf.name} resumed.`
                                : `UPF ${upf.name} is draining.`,
                            )
                          }
                          aria-label={
                            upf.draining
                              ? `Resume UPF ${upf.name}`
                              : `Drain UPF ${upf.name}`
                          }
                        >
                          {upf.draining ? (
                            <PlayCircleOutlinedIcon
                              fontSize="small"
                              color="primary"
                            />
                          ) : (
                            <PauseCircleOutlinedIcon
                              fontSize="small"
                              color="primary"
                            />
                          )}
                        </IconButton>
                      </Tooltip>
                    )}
                    {admissionEnabled && upf.flowAccounting !== undefined && (
                      <Tooltip
                        title={
                          upf.flowAccounting
                            ? "Disable flow accounting"
                            : "Enable flow accounting"
                        }
                        arrow
                      >
                        <IconButton
                          size="small"
                          disabled={mutation.isPending}
                          onClick={() =>
                            admit(
                              upf,
                              upf.flowAccounting
                                ? "disable-flows"
                                : "enable-flows",
                              upf.flowAccounting
                                ? `Flow accounting disabled for ${upf.name}.`
                                : `Flow accounting enabled for ${upf.name}.`,
                            )
                          }
                          aria-label={
                            upf.flowAccounting
                              ? `Disable flow accounting for ${upf.name}`
                              : `Enable flow accounting for ${upf.name}`
                          }
                        >
                          {upf.flowAccounting ? (
                            <VisibilityOffIcon
                              fontSize="small"
                              color="primary"
                            />
                          ) : (
                            <VisibilityIcon fontSize="small" color="primary" />
                          )}
                        </IconButton>
                      </Tooltip>
                    )}
                    {role === "Admin" && upf.revocable && (
                      <Tooltip title="Revoke enrollment" arrow>
                        <IconButton
                          size="small"
                          onClick={() => setRevoking(upf)}
                          aria-label={`Revoke UPF ${upf.name}`}
                        >
                          <DeleteIcon fontSize="small" color="primary" />
                        </IconButton>
                      </Tooltip>
                    )}
                  </TableCell>
                )}
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </TableContainer>

      {adding && accessToken && (
        <AddUPFDialog
          authToken={accessToken}
          onCreated={() => refresh()}
          onClose={() => setAdding(false)}
        />
      )}
      {revoking && (
        <ConfirmDialog
          open
          title={`Revoke ${revoking.name}?`}
          description="This cancels the invitation or removes the enrolled worker from the cluster. Its sessions end when the worker notices, or after the disconnected forwarding limit."
          confirmLabel="Revoke"
          confirmingLabel="Revoking…"
          onClose={() => setRevoking(null)}
          onConfirm={handleRevoke}
        />
      )}
    </Box>
  );
}
