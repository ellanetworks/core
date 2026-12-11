// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useEffect, useMemo, useState } from "react";
import {
  Box,
  Button,
  Card,
  CardContent,
  IconButton,
  Link,
  Skeleton,
  Table,
  TableBody,
  TableCell,
  TableRow,
  Tooltip,
  Typography,
} from "@mui/material";
import AccessChip from "@/components/AccessChip";
import {
  Edit as EditIcon,
  North as NorthIcon,
  South as SouthIcon,
} from "@mui/icons-material";
import { Link as RouterLink, useNavigate, useParams } from "react-router-dom";
import { useTheme } from "@mui/material/styles";
import { type GridColDef, type GridRenderCellParams } from "@mui/x-data-grid";
import GridLink from "@/components/grid/GridLink";
import EntityGrid from "@/components/grid/EntityGrid";
import BitratePair from "@/components/BitratePair";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getProfile, deleteProfile, type APIProfile } from "@/queries/profiles";
import {
  listPolicies,
  type APIPolicy,
  type ListPoliciesResponse,
} from "@/queries/policies";
import { useAuth } from "@/contexts/AuthContext";
import { useSnackbar } from "@/contexts/SnackbarContext";
import EditProfileModal from "@/components/EditProfileModal";
import {
  getProfileIMSServiceProfiles,
  imsRegistrationSetLabels,
  imsRegistrationSets,
  imsUnassignedHelp,
  type IMSRegistrationSet,
  type ProfileIMSServiceProfiles,
} from "@/queries/ims";
import CreatePolicyModal from "@/components/CreatePolicyModal";
import DeleteConfirmationModal from "@/components/DeleteConfirmationModal";
import QueryState from "@/components/QueryState";
import { MAX_WIDTH, PAGE_PADDING_X } from "@/utils/layout";
import PageTitle from "@/components/PageTitle";
import { PRODUCT } from "@/utils/product";

const labelCellSx = {
  fontWeight: 600,
  width: "35%",
  verticalAlign: "middle",
} as const;
const valueCellSx = {
  width: "65%",
  textAlign: "right",
  verticalAlign: "middle",
} as const;

const ProfileDetail: React.FC = () => {
  const { name } = useParams<{ name: string }>();
  const navigate = useNavigate();
  const { role, accessToken, authReady } = useAuth();
  const { showSnackbar } = useSnackbar();
  const theme = useTheme();
  const canEdit = role === "Admin" || role === "Network Manager";
  const queryClient = useQueryClient();

  const [isEditModalOpen, setEditModalOpen] = useState(false);
  const [isDeleteConfirmOpen, setDeleteConfirmOpen] = useState(false);
  const [isCreatePolicyOpen, setCreatePolicyOpen] = useState(false);

  useEffect(() => {
    if (authReady && !accessToken) navigate("/login");
  }, [authReady, accessToken, navigate]);

  const profileQuery = useQuery<APIProfile>({
    queryKey: ["profile", name],
    queryFn: () => getProfile(accessToken!, name!),
    enabled: authReady && !!accessToken && !!name,
    refetchInterval: 5000,
    retry: false,
  });

  const policiesQuery = useQuery<ListPoliciesResponse>({
    queryKey: ["policies", "profile", name],
    queryFn: () => listPolicies(accessToken!, 1, 100, name!),
    enabled: authReady && !!accessToken && !!name,
    refetchInterval: 5000,
    retry: false,
  });

  const imsServiceProfilesQuery = useQuery<ProfileIMSServiceProfiles>({
    queryKey: ["profile-ims-service-profiles", name],
    queryFn: () => getProfileIMSServiceProfiles(accessToken!, name!),
    enabled: authReady && !!accessToken && !!name,
    refetchInterval: 5000,
    retry: false,
  });

  const policyCount = policiesQuery.data?.items?.length;

  const serviceProfileValue = (set: IMSRegistrationSet) => {
    if (!imsServiceProfilesQuery.isSuccess) {
      return <Typography variant="body2">—</Typography>;
    }

    const assigned = imsServiceProfilesQuery.data[set];

    if (assigned) {
      return (
        <Link component={RouterLink} to="/integrations/ims" variant="body2">
          {assigned}
        </Link>
      );
    }

    return (
      <Tooltip title={imsUnassignedHelp[set]} arrow describeChild>
        <Typography variant="body2" component="span">
          None
        </Typography>
      </Tooltip>
    );
  };

  const handleDeleteConfirm = async () => {
    if (!name || !accessToken) return;
    try {
      await deleteProfile(accessToken, name);
      setDeleteConfirmOpen(false);
      showSnackbar(`Profile "${name}" deleted successfully.`, "success");
      navigate("/profiles");
    } catch (err) {
      setDeleteConfirmOpen(false);
      showSnackbar(
        `Failed to delete profile: ${err instanceof Error ? err.message : "Unknown error"}`,
        "error",
      );
    }
  };

  const policyColumns: GridColDef<APIPolicy>[] = useMemo(
    () => [
      {
        field: "name",
        headerName: "Name",
        flex: 1,
        minWidth: 100,
        renderCell: (params: GridRenderCellParams<APIPolicy>) => (
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              width: "100%",
              height: "100%",
            }}
          >
            <RouterLink
              to={`/profiles/${name}/policies/${params.row.name}`}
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
                {params.row.name}
              </Typography>
            </RouterLink>
          </Box>
        ),
      },
      {
        field: "data_network_name",
        headerName: "Data Network",
        flex: 1,
        minWidth: 100,
        renderCell: (params: GridRenderCellParams<APIPolicy>) => (
          <GridLink
            to={`/networking/data-networks/${encodeURIComponent(params.row.data_network_name)}`}
          >
            {params.row.data_network_name}
          </GridLink>
        ),
      },
      {
        field: "slice_name",
        headerName: "Slice",
        flex: 1,
        minWidth: 100,
        renderCell: (params: GridRenderCellParams<APIPolicy>) => (
          <GridLink to="/networking/slices">{params.row.slice_name}</GridLink>
        ),
      },
      {
        field: "session_ambr_uplink",
        headerName: "Session Bitrate",
        description: `Per-session uplink and downlink bitrate caps (Session AMBR). Enforced by ${PRODUCT.name}.`,
        flex: 1.2,
        minWidth: 180,
        sortable: false,
        renderCell: (params: GridRenderCellParams<APIPolicy>) => (
          <BitratePair
            uplink={params.row.session_ambr_uplink}
            downlink={params.row.session_ambr_downlink}
          />
        ),
      },
      {
        field: "var5qi",
        headerName: "5QI",
        description: "5G QoS Identifier, the radio scheduling class",
        width: 70,
      },
      {
        field: "arp",
        headerName: "ARP",
        description:
          "Allocation and Retention Priority, for admission control at session setup (1 = highest)",
        width: 70,
      },
    ],
    [name, theme],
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
            parent={{ label: "Profiles", to: "/profiles" }}
            title={name ?? ""}
          />
          <Typography variant="body2" color="textSecondary" sx={{ mt: 0.5 }}>
            A profile defines the aggregate bitrate limits for a subscriber and
            groups the QoS policies applied to their sessions.
          </Typography>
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
        query={profileQuery}
        resource="this profile"
        loading={<Skeleton variant="rounded" height={220} />}
      >
        {(profile) => (
          <>
            <Card
              variant="outlined"
              sx={{ display: "flex", flexDirection: "column" }}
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
                      disabled={imsServiceProfilesQuery.isLoading}
                    >
                      <EditIcon fontSize="small" />
                    </IconButton>
                  )}
                </Box>
                <Table
                  size="small"
                  sx={{ "& tr:last-child td": { borderBottom: "none" } }}
                >
                  <TableBody>
                    <TableRow>
                      <TableCell sx={labelCellSx}>
                        <Tooltip
                          title="Aggregate uplink and downlink caps across all of this subscriber's sessions (UE-AMBR). Enforced by the radio."
                          arrow
                          placement="top"
                        >
                          <span>Bitrate</span>
                        </Tooltip>
                      </TableCell>
                      <TableCell sx={valueCellSx}>
                        <Box
                          sx={{
                            display: "flex",
                            alignItems: "center",
                            justifyContent: "flex-end",
                            gap: 2,
                          }}
                        >
                          <Box
                            sx={{
                              display: "flex",
                              alignItems: "center",
                              gap: 0.5,
                            }}
                          >
                            <NorthIcon
                              sx={{
                                fontSize: 16,
                                color: (t) => t.palette.chart.uplink,
                              }}
                            />
                            <Typography variant="body2">
                              {profile.ue_ambr_uplink}
                            </Typography>
                          </Box>
                          <Box
                            sx={{
                              display: "flex",
                              alignItems: "center",
                              gap: 0.5,
                            }}
                          >
                            <SouthIcon
                              sx={{
                                fontSize: 16,
                                color: (t) => t.palette.chart.downlink,
                              }}
                            />
                            <Typography variant="body2">
                              {profile.ue_ambr_downlink}
                            </Typography>
                          </Box>
                        </Box>
                      </TableCell>
                    </TableRow>
                    <TableRow>
                      <TableCell sx={labelCellSx}>
                        <Tooltip
                          title="Systems subscribers on this profile may use."
                          arrow
                          placement="top"
                        >
                          <span>Systems</span>
                        </Tooltip>
                      </TableCell>
                      <TableCell sx={valueCellSx}>
                        <Box
                          sx={{
                            display: "flex",
                            alignItems: "center",
                            justifyContent: "flex-end",
                            gap: 0.5,
                          }}
                        >
                          <AccessChip label="4G" active={profile.allow_4g} />
                          <AccessChip label="5G" active={profile.allow_5g} />
                        </Box>
                      </TableCell>
                    </TableRow>
                    <TableRow>
                      <TableCell sx={labelCellSx}>
                        <Tooltip
                          title="IMS services subscribers on this profile get, for voice and for MCPTT."
                          arrow
                          placement="top"
                        >
                          <span>IMS Service Profiles</span>
                        </Tooltip>
                      </TableCell>
                      <TableCell sx={valueCellSx}>
                        <Box
                          sx={{
                            display: "flex",
                            alignItems: "center",
                            justifyContent: "flex-end",
                            gap: 1,
                            flexWrap: "wrap",
                          }}
                        >
                          {imsRegistrationSets.map((set) => (
                            <Box
                              key={set}
                              sx={{
                                display: "flex",
                                alignItems: "center",
                                gap: 1,
                                ml: 2,
                              }}
                            >
                              <Typography variant="body2" color="textSecondary">
                                {imsRegistrationSetLabels[set]}
                              </Typography>
                              {serviceProfileValue(set)}
                            </Box>
                          ))}
                        </Box>
                      </TableCell>
                    </TableRow>
                  </TableBody>
                </Table>
              </CardContent>
            </Card>

            {isEditModalOpen && (
              <EditProfileModal
                open
                onClose={() => setEditModalOpen(false)}
                onSuccess={() => {
                  profileQuery.refetch();
                  imsServiceProfilesQuery.refetch();
                  showSnackbar("Profile updated successfully.", "success");
                }}
                initialData={profile}
                imsServiceProfiles={imsServiceProfilesQuery.data}
              />
            )}
          </>
        )}
      </QueryState>

      <Box sx={{ mt: 4 }}>
        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            mb: 2,
          }}
        >
          <Box>
            <Typography variant="h6">
              {policyCount === undefined
                ? "Policies"
                : `Policies (${policyCount})`}
            </Typography>
            <Typography variant="body2" color="textSecondary">
              QoS policies applied to subscriber sessions on each data network.
            </Typography>
          </Box>
          {canEdit && (
            <Button
              variant="contained"
              color="success"
              size="small"
              onClick={() => setCreatePolicyOpen(true)}
            >
              Add Policy
            </Button>
          )}
        </Box>
        <QueryState
          query={policiesQuery}
          resource="policies for this profile"
          loading={<Skeleton variant="rounded" height={300} />}
        >
          {(data) => (
            <EntityGrid<APIPolicy>
              rows={data.items ?? []}
              columns={policyColumns}
              getRowId={(row) => row.name}
              hideFooter={(data.items?.length ?? 0) <= 25}
            />
          )}
        </QueryState>
      </Box>

      {isCreatePolicyOpen && (
        <CreatePolicyModal
          open
          profileName={name!}
          policyCount={policyCount ?? 0}
          onClose={() => setCreatePolicyOpen(false)}
          onSuccess={() => {
            queryClient.invalidateQueries({
              queryKey: ["policies", "profile", name],
            });
            showSnackbar("Policy created successfully.", "success");
          }}
        />
      )}
      {isDeleteConfirmOpen && (
        <DeleteConfirmationModal
          open
          onClose={() => setDeleteConfirmOpen(false)}
          onConfirm={handleDeleteConfirm}
          title="Confirm Deletion"
          description={`Are you sure you want to delete the profile "${name}"? This action cannot be undone.`}
        />
      )}
    </Box>
  );
};

export default ProfileDetail;
