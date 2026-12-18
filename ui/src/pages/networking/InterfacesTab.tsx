// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useState } from "react";
import {
  Alert,
  Box,
  Typography,
  Chip,
  Stack,
  IconButton,
  Tooltip,
  Link as MuiLink,
} from "@mui/material";
import { Edit as EditIcon } from "@mui/icons-material";
import { useQuery } from "@tanstack/react-query";
import { Link as RouterLink } from "react-router-dom";
import { getInterfaces, type InterfacesInfo } from "@/queries/interfaces";
import EditInterfaceN3Modal from "@/components/EditInterfaceN3Modal";
import QueryState from "@/components/QueryState";
import { useSliceDataNetworks } from "@/hooks/useSliceDataNetworks";
import { useNetworkingContext } from "./types";
import { PRODUCT } from "@/utils/product";
import NotListening from "@/components/NotListening";

const IntegrationsLink: React.FC<{ tab: string; label: string }> = ({
  tab,
  label,
}) => (
  <MuiLink
    component={RouterLink}
    to={`/integrations/${tab}`}
    sx={{ color: (theme) => theme.palette.link }}
  >
    {label}
  </MuiLink>
);

export default function InterfacesTab() {
  const { accessToken, canEdit, showSnackbar } = useNetworkingContext();
  const { pairs } = useSliceDataNetworks(accessToken);
  const usersByInstance: Record<string, string[]> = {};
  for (const p of pairs) {
    const ni = p.network_instance || "default";
    (usersByInstance[ni] ??= []).push(`${p.data_network} on ${p.slice}`);
  }
  const interfacesQuery = useQuery<InterfacesInfo>({
    queryKey: ["interfaces"],
    queryFn: () => getInterfaces(accessToken || ""),
    enabled: !!accessToken,
    refetchOnWindowFocus: true,
  });

  const [isEditN3Open, setEditN3Open] = useState(false);

  const description = `View the network interfaces used by ${PRODUCT.name} for control plane (N2), user plane (N3), external networks (N6), the API endpoint, and the Diameter and N32 (SEPP) listeners. Interfaces are primarily configured in the ${PRODUCT.name} configuration file; this page reflects that configuration, with N3's external address as the only editable field.`;

  return (
    <Box sx={{ width: "100%", mt: 2 }}>
      <Box sx={{ mb: 2 }}>
        <Typography variant="h5" component="h2" sx={{ mb: 0.5 }}>
          Network Interfaces
        </Typography>
        <Typography variant="body2" color="textSecondary">
          {description}
        </Typography>
      </Box>

      <QueryState query={interfacesQuery} resource="network interfaces">
        {(interfacesInfo) => (
          <Box
            sx={{
              display: "grid",
              gridTemplateColumns: { xs: "1fr", sm: "1fr 1fr" },
              gap: 2,
              mt: 1,
            }}
          >
            <Box
              sx={{
                border: 1,
                borderColor: "divider",
                borderRadius: 2,
                p: 2,
              }}
            >
              <Stack
                direction="row"
                spacing={1}
                sx={{
                  alignItems: "center",
                  justifyContent: "space-between",
                  mb: 1,
                }}
              >
                <Typography variant="subtitle1">N2 (NGAP / S1AP)</Typography>
                <Chip label="Control Plane" size="small" />
              </Stack>
              {interfacesInfo.n2?.addresses &&
              interfacesInfo.n2.addresses.length > 0 ? (
                interfacesInfo.n2.addresses.map((addr) => (
                  <Typography key={addr} variant="body2" color="textSecondary">
                    Address: <strong>{addr}</strong>
                  </Typography>
                ))
              ) : (
                <Typography variant="body2" color="textSecondary">
                  Address: <strong>—</strong>
                </Typography>
              )}
              <Typography variant="body2" color="textSecondary">
                NGAP Port:{" "}
                <strong>{interfacesInfo.n2?.ngap_port ?? "—"}</strong>
              </Typography>
              <Typography variant="body2" color="textSecondary">
                S1AP Port:{" "}
                <strong>{interfacesInfo.n2?.s1ap_port ?? "—"}</strong>
              </Typography>
            </Box>

            <Box
              sx={{
                border: 1,
                borderColor: "divider",
                borderRadius: 2,
                p: 2,
              }}
            >
              <Stack
                direction="row"
                spacing={1}
                sx={{
                  alignItems: "center",
                  justifyContent: "space-between",
                  mb: 1,
                }}
              >
                <Typography variant="subtitle1">N3 (GTP-U)</Typography>
                <Stack
                  direction="row"
                  spacing={0.5}
                  sx={{ alignItems: "center" }}
                >
                  <Chip label="User Plane" size="small" />
                  {canEdit && (
                    <Tooltip title="Edit external address">
                      <IconButton
                        size="small"
                        onClick={() => setEditN3Open(true)}
                        color="primary"
                      >
                        <EditIcon fontSize="small" />
                      </IconButton>
                    </Tooltip>
                  )}
                </Stack>
              </Stack>
              <Typography variant="body2" color="textSecondary">
                Interface name:{" "}
                <strong>{interfacesInfo.n3?.name ?? "—"}</strong>
              </Typography>
              {interfacesInfo.n3?.addresses &&
              interfacesInfo.n3.addresses.length > 0 ? (
                interfacesInfo.n3.addresses.map((addr) => (
                  <Typography key={addr} variant="body2" color="text.secondary">
                    Address: <strong>{addr}</strong>
                  </Typography>
                ))
              ) : (
                <Typography variant="body2" color="textSecondary">
                  Address: <strong>—</strong>
                </Typography>
              )}
              <Typography variant="body2" color="text.secondary">
                External address:{" "}
                <strong>{interfacesInfo.n3?.external_address || "—"}</strong>
              </Typography>
              <Typography variant="body2" color="textSecondary">
                VLAN:{" "}
                <strong>
                  {interfacesInfo.n3?.vlan?.vlan_id ?? "—"}
                  {interfacesInfo.n3?.vlan?.master_interface
                    ? ` on ${interfacesInfo.n3.vlan.master_interface}`
                    : ""}
                </strong>
              </Typography>
            </Box>

            {(
              interfacesInfo.network_instances ?? [
                { name: "default", n6: interfacesInfo.n6 },
              ]
            ).map((ni) => (
              <Box
                key={ni.name}
                sx={{
                  border: 1,
                  borderColor: "divider",
                  borderRadius: 2,
                  p: 2,
                }}
              >
                <Stack
                  direction="row"
                  spacing={1}
                  sx={{
                    alignItems: "center",
                    justifyContent: "space-between",
                    mb: 1,
                  }}
                >
                  <Typography variant="subtitle1">
                    N6 (External) · {ni.name}
                  </Typography>
                  <Chip label="Network instance" size="small" />
                </Stack>
                <Typography variant="body2" color="textSecondary">
                  Interface name: <strong>{ni.n6?.name ?? "—"}</strong>
                </Typography>
                {ni.n6?.addresses && ni.n6.addresses.length > 0 ? (
                  ni.n6.addresses.map((addr) => (
                    <Typography
                      key={addr}
                      variant="body2"
                      color="textSecondary"
                    >
                      Address: <strong>{addr}</strong>
                    </Typography>
                  ))
                ) : (
                  <>
                    <Typography variant="body2" color="textSecondary">
                      Address: <strong>—</strong>
                    </Typography>
                    <Alert severity="warning" sx={{ my: 1 }}>
                      No IP address on this interface. Its user plane is
                      degraded until the interface has an address.
                    </Alert>
                  </>
                )}
                <Typography variant="body2" color="textSecondary">
                  VLAN:{" "}
                  <strong>
                    {ni.n6?.vlan?.vlan_id ?? "—"}
                    {ni.n6?.vlan?.master_interface
                      ? ` on ${ni.n6.vlan.master_interface}`
                      : ""}
                  </strong>
                </Typography>
                <Typography variant="body2" color="textSecondary">
                  VRF: <strong>{ni.n6?.vrf || "—"}</strong>
                </Typography>
                <Typography variant="body2" color="textSecondary">
                  Used by:{" "}
                  <strong>
                    {(usersByInstance[ni.name] ?? []).join(", ") || "—"}
                  </strong>
                </Typography>
              </Box>
            ))}

            <Box
              sx={{
                border: 1,
                borderColor: "divider",
                borderRadius: 2,
                p: 2,
              }}
            >
              <Stack
                direction="row"
                spacing={1}
                sx={{
                  alignItems: "center",
                  justifyContent: "space-between",
                  mb: 1,
                }}
              >
                <Typography variant="subtitle1">API</Typography>
                <Chip label="Management" size="small" />
              </Stack>
              {interfacesInfo.api?.addresses &&
              interfacesInfo.api.addresses.length > 0 ? (
                interfacesInfo.api.addresses.map((addr) => (
                  <Typography key={addr} variant="body2" color="textSecondary">
                    Address: <strong>{addr}</strong>
                  </Typography>
                ))
              ) : (
                <Typography variant="body2" color="textSecondary">
                  Address: <strong>—</strong>
                </Typography>
              )}
              <Typography variant="body2" color="textSecondary">
                Port: <strong>{interfacesInfo.api?.port ?? "—"}</strong>
              </Typography>
            </Box>

            <Box
              sx={{
                border: 1,
                borderColor: "divider",
                borderRadius: 2,
                p: 2,
              }}
            >
              <Stack
                direction="row"
                spacing={1}
                sx={{
                  alignItems: "center",
                  justifyContent: "space-between",
                  mb: 1,
                }}
              >
                <Typography variant="subtitle1">Diameter</Typography>
                <Chip label="Control Plane" size="small" />
              </Stack>
              {interfacesInfo.diameter ? (
                <>
                  {interfacesInfo.diameter.addresses &&
                  interfacesInfo.diameter.addresses.length > 0 ? (
                    interfacesInfo.diameter.addresses.map((addr) => (
                      <Typography
                        key={addr}
                        variant="body2"
                        color="textSecondary"
                      >
                        Address: <strong>{addr}</strong>
                      </Typography>
                    ))
                  ) : (
                    <Typography variant="body2" color="textSecondary">
                      Address: <strong>—</strong>
                    </Typography>
                  )}
                  <Typography variant="body2" color="textSecondary">
                    Port: <strong>{interfacesInfo.diameter.port ?? "—"}</strong>
                  </Typography>
                </>
              ) : (
                <NotListening setting="interfaces.diameter" />
              )}
              <Typography variant="body2" color="textSecondary" sx={{ mt: 1 }}>
                See <IntegrationsLink tab="ims" label="IMS" />,{" "}
                <IntegrationsLink tab="sms" label="SMS" /> and{" "}
                <IntegrationsLink tab="roaming" label="Roaming" /> under
                Integrations for Ella Core&apos;s Diameter identity and the
                peers it connects to.
              </Typography>
            </Box>

            <Box
              sx={{
                border: 1,
                borderColor: "divider",
                borderRadius: 2,
                p: 2,
              }}
            >
              <Stack
                direction="row"
                spacing={1}
                sx={{
                  alignItems: "center",
                  justifyContent: "space-between",
                  mb: 1,
                }}
              >
                <Typography variant="subtitle1">N32 (SEPP)</Typography>
                <Chip label="Roaming" size="small" />
              </Stack>
              {interfacesInfo.n32 ? (
                <>
                  <Typography variant="body2" color="textSecondary">
                    Interface name:{" "}
                    <strong>{interfacesInfo.n32.interface || "—"}</strong>
                  </Typography>
                  {interfacesInfo.n32.addresses &&
                  interfacesInfo.n32.addresses.length > 0 ? (
                    interfacesInfo.n32.addresses.map((addr) => (
                      <Typography
                        key={addr}
                        variant="body2"
                        color="textSecondary"
                      >
                        Address: <strong>{addr}</strong>
                      </Typography>
                    ))
                  ) : (
                    <Typography variant="body2" color="textSecondary">
                      Address: <strong>—</strong>
                    </Typography>
                  )}
                  <Typography variant="body2" color="textSecondary">
                    Port: <strong>{interfacesInfo.n32.port ?? "—"}</strong>
                  </Typography>
                </>
              ) : (
                <NotListening setting="interfaces.n32" />
              )}
              <Typography variant="body2" color="textSecondary" sx={{ mt: 1 }}>
                See{" "}
                <IntegrationsLink
                  tab="roaming"
                  label="Integrations › Roaming"
                />{" "}
                for the SEPP certificate and roaming partners.
              </Typography>
            </Box>
          </Box>
        )}
      </QueryState>

      {isEditN3Open && (
        <EditInterfaceN3Modal
          open
          onClose={() => setEditN3Open(false)}
          onSuccess={() => {
            showSnackbar(
              "N3 external address updated successfully.",
              "success",
            );
            void interfacesQuery.refetch();
          }}
          initialData={{
            externalAddress: interfacesQuery.data?.n3?.external_address ?? "",
          }}
        />
      )}
    </Box>
  );
}
