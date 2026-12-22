// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React, { useMemo } from "react";
import {
  Box,
  Typography,
  Chip,
  Card,
  type CardProps,
  CardHeader,
  CardContent,
  CardActionArea,
  Skeleton,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableRow,
  Tooltip,
} from "@mui/material";
import { visuallyHidden } from "@mui/utils";
import Grid from "@mui/material/Grid";
import { useTheme, type SxProps, type Theme } from "@mui/material/styles";
import { PieChart } from "@mui/x-charts/PieChart";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { useAuth } from "@/contexts/AuthContext";
import {
  getClusterHealth,
  type ClusterHealth,
  type ClusterHealthState,
} from "@/queries/cluster";
import { getMetrics } from "@/queries/metrics";
import { getStatus } from "@/queries/status";
import {
  listSubscribers,
  listSubscribersByIMSI,
  type ListSubscribersResponse,
} from "@/queries/subscribers";
import { getOIDCLogin } from "@/queries/oidc";
import { subscriberStatus } from "@/components/SubscriberStatusCell";
import {
  listRadios,
  radioDisplayName,
  radioPath,
  type ListRadiosResponse,
} from "@/queries/radios";
import {
  getFlowReportStats,
  type FlowReportStatsResponse,
} from "@/queries/flow_reports";
import {
  getUsage,
  type PerSubscriberUsage,
  type UsageResult,
} from "@/queries/usage";
import {
  formatBytesAutoUnit,
  formatCountShare,
  formatDateTime,
  formatMemory,
  formatProtocol,
  buildProtocolColorMap,
} from "@/utils/formatters";
import { MAX_WIDTH, PAGE_PADDING_X } from "@/utils/layout";
import {
  DAILY_RANGES,
  RELATIVE_RANGES,
  resolveTimeRangeFilter,
  type TimeRangeFilter,
} from "@/components/TimeRangePicker";
import PageTitle from "@/components/PageTitle";
import { subscriberPath } from "@/utils/subscriberPath";

const nf = new Intl.NumberFormat();
const formatNumber = (n: number | null | undefined) =>
  n == null ? "N/A" : nf.format(n);

type ParsedMetrics = {
  pduSessions: number | null;
  datapathMemoryBytes: number | null;
  processMemoryBytes: number | null;
  databaseSizeBytes: number | null;
  allocatedIPs: number | null;
  totalIPs: number | null;
  processStart: number | null;
};

const parseMetrics = (raw: string): ParsedMetrics => {
  const map = new Map<string, number>();
  for (const line of raw.split("\n")) {
    if (line.startsWith("#") || line === "") continue;
    const spaceIdx = line.lastIndexOf(" ");
    if (spaceIdx === -1) continue;
    const key = line.slice(0, spaceIdx + 1);
    const n = Number(line.slice(spaceIdx + 1));
    if (Number.isFinite(n)) map.set(key, n);
  }

  const g = (k: string) => map.get(k) ?? null;

  const sumByPrefix = (prefix: string) => {
    let total: number | null = null;
    for (const [key, val] of map) {
      if (key.startsWith(prefix)) total = (total ?? 0) + val;
    }
    return total;
  };

  return {
    pduSessions: sumByPrefix("app_sessions{"),
    datapathMemoryBytes: sumByPrefix("app_upf_bpf_map_memory_bytes{"),
    processMemoryBytes: g("process_resident_memory_bytes "),
    databaseSizeBytes: g("app_database_storage_bytes "),
    allocatedIPs:
      g("app_ip_addresses_allocated ") != null
        ? Math.round(g("app_ip_addresses_allocated ")!)
        : null,
    totalIPs:
      g("app_ip_addresses ") != null
        ? Math.round(g("app_ip_addresses ")!)
        : null,
    processStart: g("process_start_time_seconds "),
  };
};

const headerSx = {
  backgroundColor: "backgroundSubtle",
  borderTopLeftRadius: 8,
  borderTopRightRadius: 8,
  "& .MuiCardHeader-title": { fontWeight: 600, fontSize: "1rem" },
};

const titleLinkSx = {
  textDecoration: "none",
  color: "inherit",
  "&:hover": { textDecoration: "underline" },
};

interface PanelProps extends Omit<CardProps, "title"> {
  title: string;
  to?: string;
  loading?: boolean;
  error?: boolean;
  minHeight?: number;
  alignTop?: boolean;
  action?: React.ReactNode;
  children?: React.ReactNode;
}

function Panel({
  title,
  to,
  loading,
  error,
  minHeight = 104,
  alignTop,
  action,
  children,
  ...cardProps
}: PanelProps) {
  return (
    <Card
      {...cardProps}
      sx={{
        height: "100%",
        display: "flex",
        flexDirection: "column",
        borderRadius: 3,
        boxShadow: 2,
      }}
    >
      <CardHeader
        title={
          to ? (
            <Box component={Link} to={to} sx={titleLinkSx}>
              {title}
            </Box>
          ) : (
            title
          )
        }
        action={action}
        slotProps={{ title: { component: "h3" } }}
        sx={headerSx}
      />
      <CardContent
        sx={{
          flexGrow: 1,
          display: "flex",
          alignItems: alignTop ? "flex-start" : "center",
          justifyContent: alignTop ? "flex-start" : "center",
          minHeight,
        }}
      >
        {loading ? (
          <Skeleton
            variant="rounded"
            width={alignTop ? "100%" : 120}
            height={alignTop ? minHeight - 32 : 40}
          />
        ) : error ? (
          <Typography variant="body2" color="error">
            Failed to load data.
          </Typography>
        ) : (
          children
        )}
      </CardContent>
    </Card>
  );
}

interface KpiCardProps {
  title: string;
  hint: string;
  value?: React.ReactNode;
  loading?: boolean;
  error?: boolean;
  to?: string;
}

function KpiCard({ title, hint, value, to, ...state }: KpiCardProps) {
  const content =
    typeof value === "string" ? (
      <Typography variant="h4">{value}</Typography>
    ) : (
      value
    );

  if (to) {
    return (
      <Tooltip title={hint} arrow describeChild>
        <CardActionArea
          component={Link}
          to={to}
          sx={{ height: "100%", borderRadius: 3 }}
        >
          <Panel title={title} {...state}>
            {content}
          </Panel>
        </CardActionArea>
      </Tooltip>
    );
  }

  return (
    <Tooltip title={hint} arrow describeChild>
      <Box tabIndex={0} sx={{ height: "100%", borderRadius: 3 }}>
        <Panel title={title} {...state}>
          {content}
        </Panel>
      </Box>
    </Tooltip>
  );
}

function Section({
  title,
  first,
  children,
}: {
  title: string;
  first?: boolean;
  children: React.ReactNode;
}) {
  return (
    <Box component="section" aria-label={title}>
      <Typography variant="h5" component="h2" sx={{ mt: first ? 0 : 3, mb: 2 }}>
        {title}
      </Typography>
      <Grid container spacing={4} sx={{ alignItems: "stretch" }}>
        {children}
      </Grid>
    </Box>
  );
}

function SystemItem({
  label,
  hint,
  loading,
  children,
}: {
  label: string;
  hint: string;
  loading?: boolean;
  children: React.ReactNode;
}) {
  return (
    <Tooltip title={hint} arrow describeChild>
      <Grid size={{ xs: 6, sm: 4, md: "grow" }} tabIndex={0}>
        <Typography component="dt" variant="body2" color="textSecondary">
          {label}
        </Typography>
        <Typography
          component="dd"
          variant="body1"
          sx={{ m: 0, overflowWrap: "anywhere" }}
        >
          {loading ? <Skeleton width={80} /> : children}
        </Typography>
      </Grid>
    </Tooltip>
  );
}

export const formatUptime = (seconds: number): string => {
  const s = Math.max(0, Math.floor(seconds));
  const days = Math.floor(s / 86_400);
  const hours = Math.floor((s % 86_400) / 3600);
  const minutes = Math.floor((s % 3600) / 60);
  if (days > 0) return `${days} d ${hours} h`;
  if (hours > 0) return `${hours} h ${minutes} min`;
  return `${minutes} min`;
};

const ENCRYPTION_KEYS: Record<string, { label: string; hint: string }> = {
  file: {
    label: "File",
    hint: "A key file protects the stored subscriber credentials and secrets.",
  },
  pkcs11: {
    label: "HSM",
    hint: "A key on an HSM protects the stored subscriber credentials and secrets. The key never leaves the HSM.",
  },
};

const SINGLE_NODE_HINT =
  "A single node. Add nodes to keep the core working when one fails.";

const HA_HINTS: Record<ClusterHealthState, string> = {
  healthy: "Healthy voters out of the cluster's total.",
  degraded: "At least one voter is unhealthy.",
  no_leader:
    "No node holds leadership. The cluster cannot accept writes until enough voters recover.",
  unknown: "Cluster health could not be read from this node.",
};

function clusterHealth(health?: ClusterHealth): {
  hint: string;
  value: React.ReactNode;
} {
  if (!health || health.state === "unknown") {
    return { hint: HA_HINTS.unknown, value: <Chip label="Unknown" /> };
  }
  if (health.state === "no_leader") {
    return {
      hint: HA_HINTS.no_leader,
      value: <Chip label="No leader" color="error" />,
    };
  }
  const single = health.state === "healthy" && health.totalVoters === 1;
  return {
    hint: single ? SINGLE_NODE_HINT : HA_HINTS[health.state],
    value: (
      <Typography
        variant="h4"
        sx={{ color: health.state === "healthy" ? undefined : "error.main" }}
      >
        {`${health.healthyVoters}/${health.totalVoters}`}
      </Typography>
    ),
  };
}

const TILE = { xs: 12, sm: 6, md: "grow" } as const;

const failedToLoad = (q: { error: Error | null; data: unknown }) =>
  !!q.error && q.data === undefined;

const TOP_USERS = 10;

function Meter({
  value,
  max,
  label,
  color,
  sx,
}: {
  value: number;
  max: number;
  label: string;
  color: string;
  sx?: SxProps<Theme>;
}) {
  const pct = max > 0 ? Math.min(100, (value / max) * 100) : 0;
  return (
    <Box
      sx={[
        {
          height: 8,
          borderRadius: 4,
          backgroundColor: "action.hover",
          overflow: "hidden",
        },
        ...(Array.isArray(sx) ? sx : [sx]),
      ]}
    >
      <Box
        component="meter"
        aria-label={label}
        min={0}
        max={max}
        value={value}
        sx={visuallyHidden}
      />
      <Box
        aria-hidden
        sx={{
          height: "100%",
          width: `${pct}%`,
          minWidth: value > 0 ? 4 : 0,
          borderRadius: 4,
          backgroundColor: color,
        }}
      />
    </Box>
  );
}

const DEFAULT_RANGE: TimeRangeFilter = { relative: "7d" };

const Dashboard = () => {
  const theme = useTheme();
  const { accessToken, authReady, role } = useAuth();

  const clusterHealthQuery = useQuery<ClusterHealth>({
    queryKey: ["dashboardClusterHealth"],
    queryFn: () => getClusterHealth(accessToken!),
    enabled: authReady && !!accessToken,
    refetchInterval: 5000,
    refetchOnWindowFocus: true,
    placeholderData: (prev) => prev,
  });

  const statusQuery = useQuery({ queryKey: ["status"], queryFn: getStatus });
  const ssoQuery = useQuery({ queryKey: ["oidcLogin"], queryFn: getOIDCLogin });

  const subscribersQuery = useQuery<ListSubscribersResponse>({
    queryKey: ["dashboardSubscribers"],
    queryFn: () => listSubscribers(accessToken!, 1, 1),
    enabled: authReady && !!accessToken,
    refetchInterval: 5000,
    refetchOnWindowFocus: true,
    placeholderData: (prev) => prev,
  });

  const radiosQuery = useQuery<ListRadiosResponse>({
    queryKey: ["dashboardRadios"],
    queryFn: () => listRadios(accessToken!, 1, 1),
    enabled: authReady && !!accessToken,
    refetchInterval: 5000,
    refetchOnWindowFocus: true,
    placeholderData: (prev) => prev,
  });

  const metricsQuery = useQuery<ParsedMetrics>({
    queryKey: ["dashboardMetrics"],
    queryFn: async () => parseMetrics(await getMetrics()),
    refetchInterval: 5000,
    refetchOnWindowFocus: true,
    placeholderData: (prev) => prev,
  });

  const flowStatsQuery = useQuery<FlowReportStatsResponse>({
    queryKey: ["dashboardFlowStats", DEFAULT_RANGE],
    queryFn: () => {
      const { from, to } = resolveTimeRangeFilter(DEFAULT_RANGE, {
        ranges: RELATIVE_RANGES,
      });

      // Omitting action counts both allowed and dropped flows.
      return getFlowReportStats(accessToken!, { start: from, end: to });
    },
    enabled: authReady && !!accessToken,
    refetchInterval: 10000,
    refetchOnWindowFocus: true,
    placeholderData: (prev) => prev,
  });

  const usageQuery = useQuery<UsageResult>({
    queryKey: ["dashboardUsage", DEFAULT_RANGE],
    queryFn: () => {
      const { from = "", to = "" } = resolveTimeRangeFilter(DEFAULT_RANGE, {
        ranges: DAILY_RANGES,
      });

      return getUsage(accessToken!, from, to, "", "subscriber", TOP_USERS);
    },
    enabled: authReady && !!accessToken,
    refetchInterval: 10000,
    refetchOnWindowFocus: true,
    placeholderData: (prev) => prev,
  });

  const subscriberCount = subscribersQuery.data?.total_count ?? null;
  const radioCount = radiosQuery.data?.total_count ?? null;
  const m = metricsQuery.data;

  const activeSessions = m?.pduSessions ?? null;
  const datapathMemory = m?.datapathMemoryBytes ?? null;
  const processMemory = m?.processMemoryBytes ?? null;
  const databaseSize = m?.databaseSizeBytes ?? null;
  const allocatedIPs = m?.allocatedIPs ?? null;
  const totalIPs = m?.totalIPs ?? null;
  const startedAt = m?.processStart ?? null;
  const ha = clusterHealth(clusterHealthQuery.data);
  const encryptionKey = ENCRYPTION_KEYS[statusQuery.data?.encryptionKey ?? ""];
  const metricCard = {
    loading: metricsQuery.isPending,
    error: failedToLoad(metricsQuery),
  };

  const ipChart = useMemo(() => {
    const alloc = allocatedIPs ?? 0;
    const total = totalIPs ?? 0;
    const available = Math.max(total - alloc, 0);
    return { alloc, available, total };
  }, [allocatedIPs, totalIPs]);

  const protocolPieData = useMemo(() => {
    const protocols = flowStatsQuery.data?.protocols ?? [];
    if (!protocols.length) return [];
    const colorMap = buildProtocolColorMap(
      protocols.map((p) => p.protocol),
      theme.palette.chart,
    );
    return protocols.map((p) => ({
      id: p.protocol,
      value: p.count,
      label: formatProtocol(p.protocol),
      color: colorMap.get(p.protocol) ?? theme.palette.chart.series[0],
    }));
  }, [flowStatsQuery.data, theme]);

  const protocolTotal = protocolPieData.reduce((sum, r) => sum + r.value, 0);

  type TopUser = {
    imsi: string;
    roamer: boolean;
    partner?: string;
    total_bytes: number;
    uplink_bytes: number;
    downlink_bytes: number;
  };

  const topUsers: TopUser[] = useMemo(
    () =>
      ((usageQuery.data ?? []) as PerSubscriberUsage[])
        .filter((u) => u.total_bytes > 0)
        .slice(0, TOP_USERS)
        .map((u) => ({
          imsi: u.imsi,
          roamer: u.home_plmn !== undefined,
          partner: u.roaming_partner,
          total_bytes: u.total_bytes,
          uplink_bytes: u.uplink_bytes,
          downlink_bytes: u.downlink_bytes,
        })),
    [usageQuery.data],
  );

  const topIMSIs = topUsers.filter((u) => !u.roamer).map((u) => u.imsi);

  const topSubscribersQuery = useQuery({
    queryKey: ["dashboardTopSubscribers", topIMSIs],
    queryFn: () => listSubscribersByIMSI(accessToken!, topIMSIs),
    enabled: authReady && !!accessToken && topIMSIs.length > 0,
    refetchInterval: 10000,
    placeholderData: (prev) => prev,
  });

  const subscriberByIMSI = new Map(
    (topSubscribersQuery.data?.items ?? []).map((s) => [s.imsi, s]),
  );

  return (
    <Box
      sx={{ pt: 6, pb: 4, maxWidth: MAX_WIDTH, mx: "auto", px: PAGE_PADDING_X }}
    >
      <PageTitle title="Dashboard" sx={{ mb: 3 }} />

      <Section title="Network Status" first>
        <Grid size={TILE}>
          <KpiCard
            title="Radios"
            hint="Number of radio base stations (gNBs / eNBs) connected to this core"
            loading={radiosQuery.isPending}
            error={failedToLoad(radiosQuery)}
            value={formatNumber(radioCount)}
            to="/radios"
          />
        </Grid>
        <Grid size={TILE}>
          <KpiCard
            title="Subscribers"
            hint="Total number of subscribers provisioned in the network"
            loading={subscribersQuery.isPending}
            error={failedToLoad(subscribersQuery)}
            value={formatNumber(subscriberCount)}
            to="/subscribers"
          />
        </Grid>
        <Grid size={TILE}>
          <KpiCard
            title="Active Sessions"
            hint="Number of active sessions (devices currently connected with data sessions)"
            {...metricCard}
            value={formatNumber(activeSessions)}
          />
        </Grid>
        <Grid size={TILE}>
          <KpiCard
            title="High Availability"
            hint={ha.hint}
            loading={clusterHealthQuery.isPending}
            value={ha.value}
            to={role === "Admin" ? "/cluster" : undefined}
          />
        </Grid>
      </Section>

      <Grid container spacing={4} sx={{ mt: 4, alignItems: "stretch" }}>
        <Grid
          size={{ xs: 12, md: 4 }}
          sx={{ display: "flex", flexDirection: "column", gap: 4 }}
        >
          <Box sx={{ flex: 1, display: "flex", flexDirection: "column" }}>
            <Panel
              title="IP Allocation"
              {...metricCard}
              action={
                ipChart.total > 0 && (
                  <Typography variant="body2" color="textSecondary">
                    {`${Math.round((ipChart.alloc / ipChart.total) * 100)}% used`}
                  </Typography>
                )
              }
            >
              <Box sx={{ width: "100%" }}>
                <Typography variant="h4" component="p">
                  {nf.format(ipChart.alloc)}
                  <Typography
                    component="span"
                    variant="body1"
                    color="textSecondary"
                    sx={{ ml: 1 }}
                  >
                    {`of ${nf.format(ipChart.total)} addresses`}
                  </Typography>
                </Typography>
                <Meter
                  value={ipChart.alloc}
                  max={ipChart.total}
                  label="IP addresses allocated"
                  color={theme.palette.chart.series[0]}
                  sx={{ mt: 1.5 }}
                />
              </Box>
            </Panel>
          </Box>
          <Box sx={{ flex: 1, display: "flex", flexDirection: "column" }}>
            <Panel
              title="Flow Protocols (Last 7 days)"
              to="/traffic/flows"
              loading={flowStatsQuery.isPending}
              error={failedToLoad(flowStatsQuery)}
              action={
                protocolTotal > 0 && (
                  <Typography variant="body2" color="textSecondary">
                    {`${nf.format(protocolTotal)} ${protocolTotal === 1 ? "flow" : "flows"}`}
                  </Typography>
                )
              }
            >
              {protocolPieData.length === 0 ? (
                <Typography variant="body2" color="textSecondary">
                  No flow data available.
                </Typography>
              ) : (
                <Box sx={{ width: "100%", height: "100%", minHeight: 180 }}>
                  <PieChart
                    series={[
                      {
                        data: protocolPieData,
                        innerRadius: "38%",
                        outerRadius: "100%",
                        paddingAngle: 2,
                        cornerRadius: 5,
                        valueFormatter: (item) =>
                          formatCountShare(item.value, protocolTotal, "flow"),
                      },
                    ]}
                  />
                </Box>
              )}
            </Panel>
          </Box>
        </Grid>
        <Grid size={{ xs: 12, md: 8 }}>
          <Panel
            title="Top Data Users (Last 7 days)"
            to="/traffic/usage"
            loading={usageQuery.isPending}
            error={failedToLoad(usageQuery)}
            minHeight={150}
            alignTop
          >
            {topUsers.length === 0 ? (
              <Typography variant="body2" color="textSecondary">
                No usage data available.
              </Typography>
            ) : (
              <TableContainer sx={{ width: "100%" }}>
                <Table size="small" aria-label="top-data-users">
                  <TableHead>
                    <TableRow>
                      <TableCell sx={{ fontWeight: 600 }}>Subscriber</TableCell>
                      <TableCell sx={{ fontWeight: 600 }}>Number</TableCell>
                      <TableCell sx={{ fontWeight: 600 }}>Status</TableCell>
                      <TableCell sx={{ fontWeight: 600 }}>Radio</TableCell>
                      <TableCell sx={{ fontWeight: 600 }} align="right">
                        Data
                      </TableCell>
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {topUsers.map((row) => {
                      const sub = subscriberByIMSI.get(row.imsi);
                      const radioRef = sub?.status.last_seen_radio_ref;
                      return (
                        <TableRow key={row.imsi} hover>
                          <TableCell sx={{ whiteSpace: "nowrap" }}>
                            <Link
                              to={subscriberPath(row.imsi, row.roamer)}
                              style={{ color: theme.palette.link }}
                            >
                              {row.imsi}
                            </Link>
                          </TableCell>
                          <TableCell sx={{ whiteSpace: "nowrap" }}>
                            {row.roamer
                              ? `Roamer${row.partner ? ` · ${row.partner}` : ""}`
                              : sub?.msisdn || "—"}
                          </TableCell>
                          <TableCell>
                            {row.roamer ? (
                              "—"
                            ) : (
                              <Chip
                                size="small"
                                label={subscriberStatus(sub?.status).label}
                                color={subscriberStatus(sub?.status).color}
                              />
                            )}
                          </TableCell>
                          <TableCell sx={{ whiteSpace: "nowrap" }}>
                            {radioRef ? (
                              <Link
                                to={`/radios/${radioPath(radioRef)}`}
                                style={{ color: theme.palette.link }}
                              >
                                {radioDisplayName(
                                  sub?.status.last_seen_radio ?? "",
                                  radioRef,
                                )}
                              </Link>
                            ) : (
                              "—"
                            )}
                          </TableCell>
                          <Tooltip
                            title={`Downlink ${formatBytesAutoUnit(row.downlink_bytes)} · Uplink ${formatBytesAutoUnit(row.uplink_bytes)}`}
                            arrow
                            describeChild
                          >
                            <TableCell align="right" tabIndex={0}>
                              {formatBytesAutoUnit(row.total_bytes)}
                            </TableCell>
                          </Tooltip>
                        </TableRow>
                      );
                    })}
                  </TableBody>
                </Table>
              </TableContainer>
            )}
          </Panel>
        </Grid>
      </Grid>

      <Section title="System">
        <Grid size={12}>
          <Card sx={{ borderRadius: 3, boxShadow: 2, p: 2 }}>
            <Grid container spacing={2} component="dl" sx={{ m: 0 }}>
              <SystemItem
                label="Encryption Key"
                hint={
                  encryptionKey?.hint ??
                  "Where the encryption key of this core is."
                }
                loading={statusQuery.isPending}
              >
                {encryptionKey?.label ?? "N/A"}
              </SystemItem>
              <SystemItem
                label="Uptime"
                hint={
                  startedAt === null
                    ? "Time since the core process was started."
                    : `Started ${formatDateTime(new Date(startedAt * 1000).toISOString())}.`
                }
                loading={metricsQuery.isPending}
              >
                {startedAt === null
                  ? "N/A"
                  : formatUptime(metricsQuery.dataUpdatedAt / 1000 - startedAt)}
              </SystemItem>
              <SystemItem
                label="Process Memory"
                hint="Total RAM used by the core process, including program code and runtime overhead."
                loading={metricsQuery.isPending}
              >
                {formatMemory(processMemory)}
              </SystemItem>
              <SystemItem
                label="Datapath Memory"
                hint="Kernel memory held by the eBPF data plane packet-processing tables."
                loading={metricsQuery.isPending}
              >
                {formatMemory(datapathMemory)}
              </SystemItem>
              <SystemItem
                label="Database Size"
                hint="Size of the database file on disk"
                loading={metricsQuery.isPending}
              >
                {formatMemory(databaseSize)}
              </SystemItem>
              <SystemItem
                label="Single Sign-On"
                hint="Whether users can log in with your identity provider over OpenID Connect."
                loading={ssoQuery.isPending}
              >
                {!ssoQuery.data
                  ? "N/A"
                  : !ssoQuery.data.enabled
                    ? "Off"
                    : ssoQuery.data.display_name
                      ? `On · ${ssoQuery.data.display_name}`
                      : "On"}
              </SystemItem>
            </Grid>
          </Card>
        </Grid>
      </Section>
    </Box>
  );
};

export default Dashboard;
