// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useState, useMemo, useEffect, useCallback } from "react";
import {
  Autocomplete,
  Box,
  Button,
  FormControlLabel,
  Switch,
  Typography,
  Tooltip,
  IconButton,
  TextField,
  MenuItem,
} from "@mui/material";
import { useSnackbar } from "@/contexts/SnackbarContext";
import { useTheme } from "@mui/material/styles";
import {
  type GridColDef,
  type GridRowParams,
  type GridRowId,
  type GridRowSelectionModel,
} from "@mui/x-data-grid";
import EntityGrid from "@/components/grid/EntityGrid";
import { useSearchParams, Link } from "react-router-dom";
import { MAX_WIDTH, PAGE_PADDING_X } from "@/utils/layout";
import EastIcon from "@mui/icons-material/East";
import WestIcon from "@mui/icons-material/West";
import CloseIcon from "@mui/icons-material/Close";
import DragIndicatorIcon from "@mui/icons-material/DragIndicator";
import DeleteOutlineIcon from "@mui/icons-material/DeleteOutlined";
import PauseIcon from "@mui/icons-material/Pause";
import PlayArrowIcon from "@mui/icons-material/PlayArrow";
import { Edit as EditIcon } from "@mui/icons-material";

import {
  listRadios,
  radioDisplayName,
  radioPath,
  type APIRadio,
  type ListRadiosResponse,
} from "@/queries/radios";
import { useAuth } from "@/contexts/AuthContext";
import { useMutation, useQuery, keepPreviousData } from "@tanstack/react-query";
import QueryState from "@/components/QueryState";
import EmptyState from "@/components/EmptyState";

import {
  listRadioEvents,
  clearRadioEvents,
  getRadioEventRetentionPolicy,
  getRadioEventSettings,
  updateRadioEventSettings,
  type RadioEventRetentionPolicy,
  type RadioEventSettings,
  type APIRadioEvent,
  type ListRadioEventsResponse,
} from "@/queries/radio_events";
import DeleteConfirmationModal from "@/components/DeleteConfirmationModal";
import EditRadioEventRetentionPolicyModal from "@/components/EditRadioEventRetentionPolicyModal";
import EventDetails from "@/components/EventDetails";
import type { LogRow } from "@/components/EventDetails";
import ProtocolChip from "@/components/ProtocolChip";
import { formatDateTime } from "@/utils/formatters";
import { useFilteredPagination } from "@/hooks/useFilteredPagination";
import { useSearchParamState } from "@/hooks/useSearchParamState";
import SubscriberSearchField from "@/components/SubscriberSearchField";
import { listRoamerPartners } from "@/queries/roamers";
import PageTitle from "@/components/PageTitle";
import TimeRangePicker, {
  EMPTY_TIME_RANGE,
  timeRangeFilter,
  timeRangeParams,
  type TimeRangeValue,
} from "@/components/TimeRangePicker";
import { PRODUCT } from "@/utils/product";

const NGAP_MESSAGE_TYPES = [
  "AMFConfigurationUpdate",
  "AMFConfigurationUpdateAcknowledge",
  "AMFConfigurationUpdateFailure",
  "AMFStatusIndication",
  "CellTrafficTrace",
  "DeactivateTrace",
  "DownlinkNASTransport",
  "DownlinkNonUEAssociatedNRPPaTransport",
  "DownlinkRANConfigurationTransfer",
  "DownlinkRANStatusTransfer",
  "DownlinkUEAssociatedNRPPaTransport",
  "ErrorIndication",
  "HandoverCancel",
  "HandoverCancelAcknowledge",
  "HandoverCommand",
  "HandoverFailure",
  "HandoverNotify",
  "HandoverPreparationFailure",
  "HandoverRequest",
  "HandoverRequestAcknowledge",
  "HandoverRequired",
  "InitialContextSetupFailure",
  "InitialContextSetupRequest",
  "InitialContextSetupResponse",
  "InitialUEMessage",
  "LocationReport",
  "LocationReportingControl",
  "LocationReportingFailureIndication",
  "NASNonDeliveryIndication",
  "NGReset",
  "NGResetAcknowledge",
  "NGSetupFailure",
  "NGSetupRequest",
  "NGSetupResponse",
  "OverloadStart",
  "OverloadStop",
  "Paging",
  "PathSwitchRequest",
  "PathSwitchRequestAcknowledge",
  "PathSwitchRequestFailure",
  "PDUSessionResourceModifyConfirm",
  "PDUSessionResourceModifyIndication",
  "PDUSessionResourceModifyRequest",
  "PDUSessionResourceModifyResponse",
  "PDUSessionResourceNotify",
  "PDUSessionResourceReleaseCommand",
  "PDUSessionResourceReleaseResponse",
  "PDUSessionResourceSetupRequest",
  "PDUSessionResourceSetupResponse",
  "PrivateMessage",
  "PWSCancelRequest",
  "PWSCancelResponse",
  "PWSFailureIndication",
  "PWSRestartIndication",
  "RANConfigurationUpdate",
  "RANConfigurationUpdateAcknowledge",
  "RANConfigurationUpdateFailure",
  "RerouteNASRequest",
  "RRCInactiveTransitionReport",
  "SecondaryRATDataUsageReport",
  "TraceFailureIndication",
  "TraceStart",
  "UEContextModificationFailure",
  "UEContextModificationRequest",
  "UEContextModificationResponse",
  "UEContextReleaseCommand",
  "UEContextReleaseComplete",
  "UEContextReleaseRequest",
  "UERadioCapabilityCheckRequest",
  "UERadioCapabilityCheckResponse",
  "UERadioCapabilityInfoIndication",
  "UETNLABindingReleaseRequest",
  "UplinkNASTransport",
  "UplinkNonUEAssociatedNRPPaTransport",
  "UplinkRANConfigurationTransfer",
  "UplinkRANStatusTransfer",
  "UplinkUEAssociatedNRPPaTransport",
  "WriteReplaceWarningRequest",
  "WriteReplaceWarningResponse",
];

const S1AP_MESSAGE_TYPES = [
  "DownlinkNASTransport",
  "DownlinkUEAssociatedLPPaTransport",
  "E-RABModificationConfirm",
  "E-RABModificationIndication",
  "E-RABModifyRequest",
  "E-RABModifyResponse",
  "E-RABReleaseCommand",
  "E-RABReleaseResponse",
  "E-RABSetupRequest",
  "E-RABSetupResponse",
  "ENBConfigurationTransfer",
  "ENBConfigurationUpdate",
  "ENBConfigurationUpdateAcknowledge",
  "ENBConfigurationUpdateFailure",
  "ENBStatusTransfer",
  "ErrorIndication",
  "HandoverCancel",
  "HandoverCancelAcknowledge",
  "HandoverCommand",
  "HandoverFailure",
  "HandoverNotify",
  "HandoverPreparationFailure",
  "HandoverRequest",
  "HandoverRequestAcknowledge",
  "HandoverRequired",
  "InitialContextSetupFailure",
  "InitialContextSetupRequest",
  "InitialContextSetupResponse",
  "InitialUEMessage",
  "LocationReport",
  "MMEConfigurationTransfer",
  "MMEStatusTransfer",
  "NASNonDeliveryIndication",
  "Paging",
  "PathSwitchRequest",
  "PathSwitchRequestAcknowledge",
  "PathSwitchRequestFailure",
  "Reset",
  "ResetAcknowledge",
  "S1SetupFailure",
  "S1SetupRequest",
  "S1SetupResponse",
  "UECapabilityInfoIndication",
  "UEContextReleaseCommand",
  "UEContextReleaseComplete",
  "UEContextReleaseRequest",
  "UplinkNASTransport",
  "UplinkUEAssociatedLPPaTransport",
];

const MESSAGE_TYPES_BY_PROTOCOL: Record<string, string[]> = {
  NGAP: NGAP_MESSAGE_TYPES,
  S1AP: S1AP_MESSAGE_TYPES,
};

const NGAP_MESSAGE_TYPE_SET = new Set(NGAP_MESSAGE_TYPES);
const S1AP_MESSAGE_TYPE_SET = new Set(S1AP_MESSAGE_TYPES);

const ALL_MESSAGE_TYPES = [
  ...new Set([...NGAP_MESSAGE_TYPES, ...S1AP_MESSAGE_TYPES]),
].sort((a, b) => a.localeCompare(b));

const messageTypeProtocol = (messageType: string): string => {
  const inNGAP = NGAP_MESSAGE_TYPE_SET.has(messageType);
  const inS1AP = S1AP_MESSAGE_TYPE_SET.has(messageType);
  if (inNGAP === inS1AP) return "";
  return inNGAP ? "NGAP" : "S1AP";
};

const radioOptionName = (radio: APIRadio): string =>
  radio.name || (radio.type ? `${radio.type} ${radio.id}` : radio.ref);

const radioOptionLabel = (radio: APIRadio): string =>
  radio.address
    ? `${radioOptionName(radio)} (${radio.address})`
    : radioOptionName(radio);

const DirectionCell: React.FC<{ value?: string }> = ({ value }) => {
  const theme = useTheme();
  if (!value) return null;
  const Icon = value === "outbound" ? EastIcon : WestIcon;
  const title = value === "inbound" ? "Receive (inbound)" : "Send (outbound)";
  const color =
    value === "inbound" ? theme.palette.success.main : theme.palette.info.main;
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
};

function usePageVisible() {
  const [visible, setVisible] = useState(
    typeof document === "undefined" ? true : !document.hidden,
  );
  useEffect(() => {
    const onVis = () => setVisible(!document.hidden);
    document.addEventListener("visibilitychange", onVis);
    return () => document.removeEventListener("visibilitychange", onVis);
  }, []);
  return visible;
}

const PANEL_DEFAULT_WIDTH = 825;
const PANEL_MIN_WIDTH = 350;
const PANEL_MAX_VW = 0.8;
const TOOLBAR_HEIGHT = 64;

const makeSelection = (ids: GridRowId[] = []): GridRowSelectionModel => ({
  type: "include",
  ids: new Set<GridRowId>(ids),
});

export default function RadioEvents() {
  const { role, accessToken, authReady } = useAuth();
  const canEdit = role === "Admin";
  const canViewDetails = role === "Admin" || role === "Network Manager";
  const theme = useTheme();

  const { showSnackbar } = useSnackbar();
  const [autoRefresh, setAutoRefresh] = useState(true);
  const visible = usePageVisible();

  const [isNetworkEditModalOpen, setNetworkEditModalOpen] = useState(false);
  const [isNetworkClearModalOpen, setNetworkClearModalOpen] = useState(false);

  const [searchParams, setSearchParams] = useSearchParams();
  const radioParam = searchParams.get("radio") ?? "";
  const eventIdParam = searchParams.get("event");

  const [radioFilter, setRadioFilter] = useState(radioParam);
  const [subscriberFilter, setSubscriberFilter] =
    useSearchParamState("subscriber_id");
  const [protocolFilter, setProtocolFilter] = useState("");
  const [directionFilter, setDirectionFilter] = useState("");
  const [messageTypeFilter, setMessageTypeFilter] = useState("");
  const [timeRange, setTimeRange] = useState<TimeRangeValue>(EMPTY_TIME_RANGE);

  const messageTypeOptions = useMemo(
    () => MESSAGE_TYPES_BY_PROTOCOL[protocolFilter] ?? ALL_MESSAGE_TYPES,
    [protocolFilter],
  );

  const effectiveMessageType = messageTypeOptions.includes(messageTypeFilter)
    ? messageTypeFilter
    : "";

  if (messageTypeFilter && !messageTypeOptions.includes(messageTypeFilter)) {
    setMessageTypeFilter("");
  }

  const [prevRadioParam, setPrevRadioParam] = useState(radioParam);
  if (radioParam !== prevRadioParam) {
    setPrevRadioParam(radioParam);
    setRadioFilter(radioParam);
  }

  const { data: roamerPartners } = useQuery<Record<string, string>>({
    queryKey: ["roamerPartners"],
    queryFn: () => listRoamerPartners(accessToken || ""),
    enabled: authReady && !!accessToken,
    refetchInterval: 30000,
  });

  const subscriberPath = useCallback(
    (imsi: string) =>
      `/subscribers/${roamerPartners?.[imsi] === undefined ? "" : "roamers/"}${imsi}`,
    [roamerPartners],
  );

  const radiosQuery = useQuery<ListRadiosResponse>({
    queryKey: ["radios-for-filter"],
    queryFn: () => listRadios(accessToken!, 1, 100),
    enabled: authReady && !!accessToken,
    refetchInterval: 10_000,
  });
  const radioOptions: APIRadio[] = useMemo(() => {
    const radios = radiosQuery.data?.items ?? [];
    return radioFilter && !radios.some((r) => r.ref === radioFilter)
      ? [
          {
            name: "",
            ref: radioFilter,
            id: radioFilter,
            address: "",
            type: "",
            status: "offline" as const,
            connected_at: "",
            last_seen_at: "",
            disconnected_at: "",
          },
          ...radios,
        ]
      : radios;
  }, [radiosQuery.data, radioFilter]);

  const retentionQuery = useQuery<RadioEventRetentionPolicy>({
    queryKey: ["networkLogRetention"],
    enabled: authReady && !!accessToken && !isNetworkEditModalOpen,
    queryFn: () => getRadioEventRetentionPolicy(accessToken!),
  });

  const settingsQuery = useQuery<RadioEventSettings>({
    queryKey: ["radioEventSettings"],
    enabled: authReady && !!accessToken,
    queryFn: () => getRadioEventSettings(accessToken!),
  });
  const storingEvents = settingsQuery.data?.enabled ?? true;

  const { mutate: setStoringEvents, isPending: updatingSettings } = useMutation<
    void,
    unknown,
    boolean
  >({
    mutationFn: (enabled: boolean) =>
      updateRadioEventSettings(accessToken || "", enabled),
    onSuccess: (_data, enabled) => {
      showSnackbar(
        enabled
          ? "Radio events will be stored."
          : "Radio events will no longer be stored.",
        "success",
      );
      void settingsQuery.refetch();
    },
    onError: (error: unknown) => {
      const message =
        error instanceof Error
          ? error.message
          : "An unexpected error occurred.";
      showSnackbar(
        `Failed to update radio event settings: ${message}`,
        "error",
      );
    },
  });

  const timeFilter = useMemo(() => timeRangeFilter(timeRange), [timeRange]);

  const filterParams = useMemo(() => {
    const params: Record<string, string> = {};
    if (radioFilter) params.radio = radioFilter;
    if (subscriberFilter) params.subscriber_id = subscriberFilter;
    if (protocolFilter) params.protocol = protocolFilter;
    if (directionFilter) params.direction = directionFilter;
    if (effectiveMessageType) params.message_type = effectiveMessageType;
    return params;
  }, [
    radioFilter,
    subscriberFilter,
    protocolFilter,
    directionFilter,
    effectiveMessageType,
  ]);

  const queryFilters = useMemo(
    () => ({ ...filterParams, ...timeFilter }),
    [filterParams, timeFilter],
  );

  const [paginationModel, setPaginationModel] =
    useFilteredPagination(queryFilters);
  const pageOneBased = paginationModel.page + 1;
  const perPage = paginationModel.pageSize;

  const networkLogsQuery = useQuery<ListRadioEventsResponse>({
    queryKey: ["networkLogs", pageOneBased, perPage, queryFilters],
    enabled: authReady && !!accessToken,
    refetchInterval: autoRefresh && visible ? 3000 : false,
    placeholderData: keepPreviousData,
    queryFn: () =>
      listRadioEvents(accessToken!, pageOneBased, perPage, {
        ...filterParams,
        ...timeRangeParams(timeFilter),
      }),
  });

  const networkRows = networkLogsQuery.data?.items ?? [];

  const subRowCount = networkLogsQuery.data?.total_count ?? 0;

  const hasActiveFilters = Object.keys(queryFilters).length > 0;

  const eventRow = useMemo<LogRow | null>(() => {
    if (!eventIdParam) return null;
    const match = networkLogsQuery.data?.items?.find(
      (r) => r.id === Number(eventIdParam),
    );
    return match
      ? {
          id: String(match.id),
          timestamp: match.timestamp,
          protocol: match.protocol,
          messageType: match.message_type,
          direction: match.direction,
          radio: match.radio,
          radioRef: match.radio_ref,
          address: match.address,
          subscriberId: match.subscriber_id,
        }
      : null;
  }, [eventIdParam, networkLogsQuery.data?.items]);

  const [selectedRow, setSelectedRow] = useState<LogRow | null>(eventRow);
  if (eventRow && eventRow.id !== selectedRow?.id) {
    setSelectedRow(eventRow);
  }

  const viewEventDrawerOpen =
    canViewDetails && !!eventIdParam && selectedRow?.id === eventIdParam;

  const selectionModel = useMemo(
    () => makeSelection(viewEventDrawerOpen ? [Number(eventIdParam)] : []),
    [viewEventDrawerOpen, eventIdParam],
  );

  const handleConfirmDeleteRadioEvents = async () => {
    if (!accessToken) return;
    try {
      await clearRadioEvents(accessToken);
      setNetworkClearModalOpen(false);
      showSnackbar("All radio events cleared successfully.", "success");
      networkLogsQuery.refetch();
    } catch (error: unknown) {
      setNetworkClearModalOpen(false);
      showSnackbar(`Failed to clear radio events: ${String(error)}`, "error");
    }
  };

  const networkColumns: GridColDef<APIRadioEvent>[] = useMemo(() => {
    return [
      {
        field: "timestamp",
        headerName: "Timestamp",
        flex: 1,
        minWidth: 140,
        filterable: false,
        renderCell: (p) => {
          const ts = p.row.timestamp;
          return ts ? formatDateTime(ts, { seconds: true }) : "";
        },
      },
      {
        field: "radio",
        headerName: "Radio",
        flex: 1,
        minWidth: 120,
        filterable: false,
        renderCell: (p) => {
          const radioRef = p.row.radio_ref;
          const radioName = radioDisplayName(p.row.radio, radioRef);
          const address = p.row.address || "";
          if (!radioRef) {
            return (
              <Typography variant="body2">
                {radioName || address || "—"}
              </Typography>
            );
          }
          return (
            <Box
              sx={{
                display: "flex",
                alignItems: "center",
                width: "100%",
                height: "100%",
              }}
            >
              <Link
                to={`/radios/${radioPath(radioRef)}`}
                style={{ textDecoration: "none" }}
                onClick={(e: React.MouseEvent) => e.stopPropagation()}
              >
                <Typography
                  component="span"
                  variant="body2"
                  sx={{
                    color: theme.palette.link,
                    textDecoration: "underline",
                    "&:hover": { textDecoration: "underline" },
                  }}
                >
                  {radioName}
                </Typography>
              </Link>
              {address && (
                <Typography
                  component="span"
                  variant="body2"
                  sx={{ ml: 0.5, color: "text.secondary" }}
                >
                  ({address})
                </Typography>
              )}
            </Box>
          );
        },
      },
      {
        field: "subscriber_id",
        headerName: "Subscriber",
        flex: 1,
        minWidth: 150,
        filterable: false,
        renderCell: (p) => {
          const imsi = p.row.subscriber_id;
          if (!imsi) {
            return <Typography variant="body2">—</Typography>;
          }
          return (
            <Box
              sx={{
                display: "flex",
                alignItems: "center",
                width: "100%",
                height: "100%",
              }}
            >
              <Link
                to={subscriberPath(imsi)}
                style={{ textDecoration: "none" }}
                onClick={(e: React.MouseEvent) => e.stopPropagation()}
              >
                <Typography
                  component="span"
                  variant="body2"
                  sx={{
                    color: theme.palette.link,
                    textDecoration: "underline",
                    "&:hover": { textDecoration: "underline" },
                  }}
                >
                  {imsi}
                </Typography>
              </Link>
            </Box>
          );
        },
      },
      {
        field: "protocol",
        headerName: "Protocol",
        width: 110,
        filterable: false,
        renderCell: (p) => <ProtocolChip protocol={p.row.protocol} />,
      },
      {
        field: "message_type",
        headerName: "Message Type",
        flex: 1,
        minWidth: 160,
        filterable: false,
      },
      {
        field: "direction",
        headerName: "Direction",
        width: 110,
        align: "center",
        headerAlign: "center",
        filterable: false,
        renderCell: (p) => <DirectionCell value={p.row.direction} />,
      },
    ];
  }, [theme, subscriberPath]);

  const handleRowClick = useCallback(
    (params: GridRowParams<APIRadioEvent>) => {
      const r = params.row;
      setSelectedRow({
        id: String(r.id),
        timestamp: r.timestamp,
        protocol: r.protocol,
        messageType: r.message_type,
        direction: r.direction,
        radio: r.radio,
        radioRef: r.radio_ref,
        address: r.address,
        subscriberId: r.subscriber_id,
      });
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.set("event", String(r.id));
          return next;
        },
        { replace: true },
      );
    },
    [setSearchParams],
  );

  const subDescription = `Review NGAP (5G) and S1AP (4G) control-plane messages exchanged between ${PRODUCT.name} and connected radios. These logs are useful for auditing and troubleshooting purposes.`;

  const handleSelectionChange = useCallback(
    (model: GridRowSelectionModel) => {
      const [id] = [...model.ids];
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          if (id == null) next.delete("event");
          else next.set("event", String(id));
          return next;
        },
        { replace: true },
      );
    },
    [setSearchParams],
  );

  const closePanel = useCallback(() => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete("event");
        return next;
      },
      { replace: true },
    );
  }, [setSearchParams]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") closePanel();
    };
    if (viewEventDrawerOpen) window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [viewEventDrawerOpen, closePanel]);

  const [panelWidth, setPanelWidth] = useState(PANEL_DEFAULT_WIDTH);
  const [dragging, setDragging] = useState(false);

  const onResizeMouseDown = useCallback((e: React.MouseEvent) => {
    e.preventDefault();
    setDragging(true);

    const onMouseMove = (ev: MouseEvent) => {
      const maxPx = window.innerWidth * PANEL_MAX_VW;
      const next = window.innerWidth - ev.clientX;
      setPanelWidth(Math.max(PANEL_MIN_WIDTH, Math.min(maxPx, next)));
    };
    const onMouseUp = () => {
      setDragging(false);
      document.removeEventListener("mousemove", onMouseMove);
      document.removeEventListener("mouseup", onMouseUp);
    };
    document.addEventListener("mousemove", onMouseMove);
    document.addEventListener("mouseup", onMouseUp);
  }, []);

  return (
    <Box
      sx={{ pt: 6, pb: 4, maxWidth: MAX_WIDTH, mx: "auto", px: PAGE_PADDING_X }}
    >
      <Box
        sx={{
          display: "flex",
          flexDirection: "column",
          gap: 2,
        }}
      >
        <Box>
          <PageTitle
            parent={{ label: "Radios", to: "/radios" }}
            title="Network Events"
          />
          <Typography variant="body1" color="textSecondary">
            {subDescription}
          </Typography>
        </Box>

        <Box
          sx={{
            display: "flex",
            flexWrap: "wrap",
            gap: 2,
            alignItems: "center",
          }}
        >
          <TimeRangePicker value={timeRange} onChange={setTimeRange} />
          <Autocomplete
            options={radioOptions}
            value={radioOptions.find((r) => r.ref === radioFilter) ?? null}
            onChange={(_event, value) => setRadioFilter(value?.ref ?? "")}
            getOptionLabel={radioOptionLabel}
            isOptionEqualToValue={(option, value) => option.ref === value.ref}
            size="small"
            sx={{ flex: "1 1 200px", minWidth: 180 }}
            renderInput={(params) => (
              <TextField {...params} label="Radio" placeholder="All radios" />
            )}
          />
          <SubscriberSearchField
            value={subscriberFilter}
            onChange={setSubscriberFilter}
            acceptTypedIMSI
            placeholder="All subscribers"
            size="small"
            sx={{ flex: "1 1 240px", minWidth: 230 }}
          />
          <Autocomplete
            options={messageTypeOptions}
            value={effectiveMessageType || null}
            onChange={(_event, value) => setMessageTypeFilter(value ?? "")}
            size="small"
            slotProps={{
              popper: {
                placement: "bottom-start",
                sx: { minWidth: "max-content" },
              },
            }}
            sx={{ flex: "1 1 220px", minWidth: 200 }}
            renderOption={({ key, ...optionProps }, option) => {
              const protocol = protocolFilter
                ? ""
                : messageTypeProtocol(option);
              return (
                <Box
                  component="li"
                  key={key}
                  {...optionProps}
                  sx={{
                    display: "flex",
                    justifyContent: "space-between",
                    gap: 2,
                  }}
                >
                  {option}
                  {protocol && (
                    <Typography variant="caption" color="textSecondary">
                      {protocol}
                    </Typography>
                  )}
                </Box>
              );
            }}
            renderInput={(params) => (
              <TextField {...params} label="Message Type" placeholder="All" />
            )}
          />
          <TextField
            select
            label="Protocol"
            value={protocolFilter}
            onChange={(e) => setProtocolFilter(e.target.value)}
            size="small"
            sx={{ flex: "0 0 auto", minWidth: 130 }}
          >
            <MenuItem value="">All</MenuItem>
            <MenuItem value="NGAP">NGAP (5G)</MenuItem>
            <MenuItem value="S1AP">S1AP (4G)</MenuItem>
          </TextField>
          <TextField
            select
            label="Direction"
            value={directionFilter}
            onChange={(e) => setDirectionFilter(e.target.value)}
            size="small"
            sx={{ flex: "0 0 auto", minWidth: 130 }}
          >
            <MenuItem value="">All</MenuItem>
            <MenuItem value="inbound">
              <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
                Inbound
                <WestIcon
                  fontSize="small"
                  sx={{ color: theme.palette.success.main }}
                />
              </Box>
            </MenuItem>
            <MenuItem value="outbound">
              <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
                Outbound
                <EastIcon
                  fontSize="small"
                  sx={{ color: theme.palette.info.main }}
                />
              </Box>
            </MenuItem>
          </TextField>
        </Box>

        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            gap: 2,
          }}
        >
          <Button
            variant={autoRefresh ? "outlined" : "contained"}
            size="small"
            startIcon={autoRefresh ? <PauseIcon /> : <PlayArrowIcon />}
            onClick={() => {
              setAutoRefresh((prev) => {
                if (!prev) networkLogsQuery.refetch();
                return !prev;
              });
            }}
          >
            {autoRefresh ? "Pause" : "Live"}
          </Button>
          {canEdit && (
            <Button
              variant="outlined"
              color="error"
              size="small"
              startIcon={<DeleteOutlineIcon />}
              onClick={() => setNetworkClearModalOpen(true)}
            >
              Clear All
            </Button>
          )}
          <Box sx={{ flex: 1 }} />
          <FormControlLabel
            control={
              <Switch
                size="small"
                checked={storingEvents}
                onChange={(_, checked) => setStoringEvents(checked)}
                disabled={!canEdit || updatingSettings || !settingsQuery.data}
                slotProps={{ input: { "aria-label": "store radio events" } }}
              />
            }
            label={
              <Typography variant="body2" color="textSecondary">
                Store events
              </Typography>
            }
            sx={{ mr: 0 }}
          />
          <Typography
            variant="body2"
            color="textSecondary"
            sx={{ display: "flex", alignItems: "center", gap: 0.5 }}
          >
            Retention: <strong>{retentionQuery.data?.days ?? "…"}</strong> days
            {canEdit && (
              <IconButton
                aria-label="edit radio event retention"
                size="small"
                color="primary"
                onClick={() => setNetworkEditModalOpen(true)}
              >
                <EditIcon fontSize="small" />
              </IconButton>
            )}
          </Typography>
        </Box>

        {!storingEvents && (
          <Typography variant="body2" color="textSecondary">
            Storage is off, so new signalling with radios is not recorded.
          </Typography>
        )}

        <QueryState
          query={networkLogsQuery}
          resource="radio events"
          isEmpty={(data) => (data.total_count ?? 0) === 0}
          filtered={hasActiveFilters}
          noResults={
            <EmptyState
              primaryText="No radio events match the selected filters"
              secondaryText="Try clearing the radio, subscriber, protocol, direction, message type, or time filters."
            />
          }
          empty={
            <EmptyState
              primaryText="No radio events yet"
              secondaryText={
                storingEvents
                  ? "Signalling exchanged with connected radios will appear here."
                  : "Radio event storage is off."
              }
            />
          }
        >
          {() => (
            <EntityGrid<APIRadioEvent>
              variant="log"
              rows={networkRows}
              columns={networkColumns}
              getRowId={(row) => row.id}
              loading={
                networkLogsQuery.isLoading || networkLogsQuery.isPlaceholderData
              }
              paginationMode="server"
              rowCount={subRowCount}
              paginationModel={paginationModel}
              onPaginationModelChange={setPaginationModel}
              onRowClick={canViewDetails ? handleRowClick : undefined}
              rowSelectionModel={selectionModel}
              onRowSelectionModelChange={
                canViewDetails ? handleSelectionChange : undefined
              }
              sx={{
                "& .MuiDataGrid-row:hover": {
                  cursor: canViewDetails ? "pointer" : "default",
                },
                "& .MuiDataGrid-row.Mui-selected": {
                  backgroundColor: (t) => t.palette.action.selected,
                  "&:hover": {
                    backgroundColor: (t) => t.palette.action.selected,
                  },
                  "& .MuiDataGrid-cell": { fontWeight: 500 },
                  "&::before": { display: "none" },
                },
                "& .MuiDataGrid-cell:focus, & .MuiDataGrid-cell:focus-within": {
                  outline: "none",
                },
                "& .MuiDataGrid-columnHeader:focus, & .MuiDataGrid-columnHeader:focus-within":
                  { outline: "none" },
              }}
            />
          )}
        </QueryState>
      </Box>

      <Box
        data-testid="event-panel"
        data-open={viewEventDrawerOpen}
        sx={{
          position: "fixed",
          top: TOOLBAR_HEIGHT,
          right: 0,
          bottom: 0,
          width: panelWidth,
          transform: viewEventDrawerOpen ? "translateX(0)" : "translateX(100%)",
          transition: dragging ? "none" : "transform 200ms ease-in-out",
          zIndex: (t) => t.zIndex.appBar - 1,
          bgcolor: "background.paper",
          boxShadow: viewEventDrawerOpen ? 8 : "none",
          display: "flex",
          flexDirection: "row",
        }}
      >
        <Box
          onMouseDown={onResizeMouseDown}
          sx={{
            width: 12,
            flexShrink: 0,
            cursor: "ew-resize",
            display: "flex",
            alignItems: "center",
            justifyContent: "center",
            "&:hover .resizeIcon": { opacity: 1 },
          }}
        >
          <DragIndicatorIcon
            className="resizeIcon"
            sx={{
              fontSize: 20,
              opacity: 0.5,
              transition: "opacity 120ms",
              color: "text.secondary",
            }}
          />
        </Box>

        <Box
          sx={{
            flex: 1,
            minWidth: 0,
            display: "flex",
            flexDirection: "column",
            borderLeft: (t) => `1px solid ${t.palette.divider}`,
          }}
        >
          <Box
            sx={{
              px: 2,
              py: 1.5,
              borderBottom: (t) => `1px solid ${t.palette.divider}`,
              display: "flex",
              alignItems: "center",
              gap: 1,
            }}
          >
            <Box
              sx={{
                flex: 1,
                minWidth: 0,
                display: "flex",
                alignItems: "center",
                gap: 1,
              }}
            >
              <Typography variant="h6" noWrap data-testid="event-panel-title">
                {selectedRow?.messageType ?? "Event details"}
              </Typography>
              {selectedRow?.protocol && (
                <ProtocolChip protocol={selectedRow.protocol} />
              )}
            </Box>
            <IconButton aria-label="Close" onClick={closePanel} size="small">
              <CloseIcon />
            </IconButton>
          </Box>

          <EventDetails
            open={viewEventDrawerOpen}
            log={
              selectedRow?.subscriberId
                ? {
                    ...selectedRow,
                    subscriberPath: subscriberPath(selectedRow.subscriberId),
                  }
                : selectedRow
            }
          />
        </Box>
      </Box>

      <EditRadioEventRetentionPolicyModal
        open={isNetworkEditModalOpen}
        onClose={() => setNetworkEditModalOpen(false)}
        onSuccess={() => {
          retentionQuery.refetch();
          showSnackbar("Retention policy updated successfully.", "success");
        }}
        initialDays={retentionQuery.data?.days || 7}
      />
      <DeleteConfirmationModal
        title="Clear All Network Logs"
        description="Are you sure you want to clear all radio events? This action cannot be undone."
        open={isNetworkClearModalOpen}
        onClose={() => setNetworkClearModalOpen(false)}
        onConfirm={handleConfirmDeleteRadioEvents}
      />
    </Box>
  );
}
