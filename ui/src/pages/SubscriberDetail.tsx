// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useEffect, useState } from "react";
import {
  Box,
  Button,
  Card,
  CardContent,
  Skeleton,
  Typography,
} from "@mui/material";
import { Link as RouterLink, useNavigate, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import {
  getSubscriber,
  deleteSubscriber,
  deregisterSubscriberIMS,
  mergeRegistrations,
  type APISubscriber,
} from "@/queries/subscribers";
import { getIMSSettings } from "@/queries/integrations";
import { useAuth } from "@/contexts/AuthContext";
import { useSnackbar } from "@/contexts/SnackbarContext";
import EditSubscriberProfileModal from "@/components/EditSubscriberProfileModal";
import EditSubscriberDescriptionModal from "@/components/EditSubscriberDescriptionModal";
import EditSubscriberMSISDNModal from "@/components/EditSubscriberMSISDNModal";
import DeleteConfirmationModal from "@/components/DeleteConfirmationModal";
import ConfirmDialog from "@/components/form/ConfirmDialog";
import SubscriberProvisioningCard from "@/components/SubscriberProvisioningCard";
import SubscriberConnectionCard from "@/components/SubscriberConnectionCard";
import SubscriberIMSCard from "@/components/SubscriberIMSCard";
import SubscriberSessionsCard from "@/components/SubscriberSessionsCard";
import SubscriberUsageChart from "@/components/SubscriberUsageChart";
import SubscriberProtocolChart from "@/components/SubscriberProtocolChart";
import QueryState from "@/components/QueryState";
import { MAX_WIDTH, PAGE_PADDING_X } from "@/utils/layout";
import PageTitle from "@/components/PageTitle";

const SubscriberDetail: React.FC = () => {
  const { imsi } = useParams<{ imsi: string }>();
  const navigate = useNavigate();
  const { role, accessToken, authReady } = useAuth();
  const { showSnackbar } = useSnackbar();
  const canEdit = role === "Admin" || role === "Network Manager";

  const [isEditProfileModalOpen, setEditProfileModalOpen] = useState(false);
  const [isEditDescriptionModalOpen, setEditDescriptionModalOpen] =
    useState(false);
  const [isEditMSISDNModalOpen, setEditMSISDNModalOpen] = useState(false);
  const [isDeleteConfirmOpen, setDeleteConfirmOpen] = useState(false);
  const [isDeregisterIMSOpen, setDeregisterIMSOpen] = useState(false);

  useEffect(() => {
    if (authReady && !accessToken) navigate("/login");
  }, [authReady, accessToken, navigate]);

  const imsSettingsQuery = useQuery({
    queryKey: ["integrations-ims"],
    queryFn: () => getIMSSettings(accessToken!),
    enabled: authReady && !!accessToken,
    retry: false,
  });

  const subscriberQuery = useQuery<APISubscriber>({
    queryKey: ["subscriber", imsi],
    queryFn: () => getSubscriber(accessToken!, imsi!),
    enabled: authReady && !!accessToken && !!imsi,
    refetchInterval: 5000,
    retry: false,
  });

  const handleDeleteConfirm = async () => {
    if (!imsi || !accessToken) return;
    try {
      await deleteSubscriber(accessToken, imsi);
      setDeleteConfirmOpen(false);
      showSnackbar(`Subscriber "${imsi}" deleted successfully.`, "success");
      navigate("/subscribers");
    } catch (err) {
      setDeleteConfirmOpen(false);
      showSnackbar(
        `Failed to delete subscriber: ${err instanceof Error ? err.message : "Unknown error"}`,
        "error",
      );
    }
  };

  const handleDeregisterIMSConfirm = async () => {
    if (!imsi || !accessToken) return;
    const result = await deregisterSubscriberIMS(accessToken, imsi);
    setDeregisterIMSOpen(false);
    subscriberQuery.refetch();
    if (result.acknowledged) {
      showSnackbar("Subscriber deregistered from the IMS.", "success");
    } else {
      showSnackbar(
        "IMS registration cleared. The IMS did not answer, so it may still consider the phone registered.",
        "warning",
      );
    }
  };

  const loadingBody = (
    <>
      <Box
        sx={{
          display: "grid",
          gridTemplateColumns: { xs: "1fr", md: "1fr 1fr" },
          gap: 3,
        }}
      >
        <Skeleton variant="rounded" height={320} />
        <Skeleton variant="rounded" height={320} />
      </Box>
      <Skeleton variant="rounded" height={340} sx={{ mt: 3 }} />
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
          <Box sx={{ display: "flex", alignItems: "center", gap: 2, mb: 0.5 }}>
            <PageTitle
              parent={{ label: "Subscribers", to: "/subscribers" }}
              title={imsi ?? ""}
            />
          </Box>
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
        query={subscriberQuery}
        resource="this subscriber"
        loading={loadingBody}
      >
        {(subscriber) => (
          <>
            <Box
              sx={{
                display: "grid",
                gridTemplateColumns: { xs: "1fr", md: "1fr 1fr" },
                gap: 3,
                alignItems: "stretch",
              }}
            >
              <Box
                sx={{
                  display: "flex",
                  flexDirection: "column",
                  gap: 3,
                }}
              >
                <SubscriberProvisioningCard
                  subscriber={subscriber}
                  onEditProfile={
                    canEdit ? () => setEditProfileModalOpen(true) : undefined
                  }
                  onEditDescription={
                    canEdit
                      ? () => setEditDescriptionModalOpen(true)
                      : undefined
                  }
                  onEditMSISDN={
                    canEdit ? () => setEditMSISDNModalOpen(true) : undefined
                  }
                />
              </Box>

              <Box
                sx={{
                  display: "flex",
                  flexDirection: "column",
                  gap: 3,
                }}
              >
                <SubscriberConnectionCard
                  status={mergeRegistrations(subscriber.registrations)}
                  eventsFor={subscriber.imsi}
                />
              </Box>
            </Box>

            <Box sx={{ mt: 3 }}>
              <SubscriberIMSCard
                status={mergeRegistrations(subscriber.registrations)}
                ims={subscriber.ims}
                ipSMGW={subscriber.ip_sm_gw}
                network={imsSettingsQuery.data}
                onDeregister={
                  canEdit ? () => setDeregisterIMSOpen(true) : undefined
                }
              />
            </Box>

            <SubscriberSessionsCard
              sessions={subscriber.sessions}
              loading={subscriberQuery.isLoading}
            />

            <Card variant="outlined" sx={{ mt: 3 }}>
              <CardContent>
                <Box
                  sx={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    mb: 2,
                  }}
                >
                  <Typography variant="h6">Traffic Summary</Typography>
                  <Button
                    component={RouterLink}
                    to={`/traffic/usage?subscriber_id=${subscriber.imsi}`}
                    size="small"
                    sx={{
                      color: (theme) => theme.palette.link,
                      textDecoration: "underline",
                      "&:hover": { textDecoration: "underline" },
                    }}
                  >
                    View traffic for {subscriber.imsi} →
                  </Button>
                </Box>
                <Box
                  sx={{
                    display: "grid",
                    gridTemplateColumns: { xs: "1fr", md: "1fr 1fr" },
                    gap: 3,
                    alignItems: "start",
                  }}
                >
                  <SubscriberUsageChart imsi={subscriber.imsi} embedded />
                  <SubscriberProtocolChart imsi={subscriber.imsi} />
                </Box>
              </CardContent>
            </Card>

            {isEditProfileModalOpen && (
              <EditSubscriberProfileModal
                open
                onClose={() => setEditProfileModalOpen(false)}
                onSuccess={() => {
                  subscriberQuery.refetch();
                  showSnackbar("Subscriber updated successfully.", "success");
                }}
                initialData={{
                  imsi: subscriber.imsi,
                  profileName: subscriber.profile_name,
                  description: subscriber.description ?? "",
                  msisdn: subscriber.msisdn ?? "",
                }}
              />
            )}

            {isEditDescriptionModalOpen && (
              <EditSubscriberDescriptionModal
                open
                onClose={() => setEditDescriptionModalOpen(false)}
                onSuccess={() => {
                  subscriberQuery.refetch();
                  showSnackbar("Subscriber updated successfully.", "success");
                }}
                initialData={{
                  imsi: subscriber.imsi,
                  profileName: subscriber.profile_name,
                  description: subscriber.description ?? "",
                  msisdn: subscriber.msisdn ?? "",
                }}
              />
            )}

            {isEditMSISDNModalOpen && (
              <EditSubscriberMSISDNModal
                open
                onClose={() => setEditMSISDNModalOpen(false)}
                onSuccess={() => {
                  subscriberQuery.refetch();
                  showSnackbar("Subscriber updated successfully.", "success");
                }}
                initialData={{
                  imsi: subscriber.imsi,
                  profileName: subscriber.profile_name,
                  description: subscriber.description ?? "",
                  msisdn: subscriber.msisdn ?? "",
                }}
              />
            )}
          </>
        )}
      </QueryState>

      {isDeregisterIMSOpen && (
        <ConfirmDialog
          open
          onClose={() => setDeregisterIMSOpen(false)}
          onConfirm={handleDeregisterIMSConfirm}
          title="Deregister from IMS"
          description={`Clear the IMS registration of subscriber "${imsi}"? Ongoing calls end and the phone registers again with the IMS.`}
          confirmLabel="Deregister"
          confirmingLabel="Deregistering…"
          confirmColor="warning"
        />
      )}

      {isDeleteConfirmOpen && (
        <DeleteConfirmationModal
          open
          onClose={() => setDeleteConfirmOpen(false)}
          onConfirm={handleDeleteConfirm}
          title="Confirm Deletion"
          description={`Are you sure you want to delete the subscriber "${imsi}"? This action cannot be undone.`}
        />
      )}
    </Box>
  );
};

export default SubscriberDetail;
