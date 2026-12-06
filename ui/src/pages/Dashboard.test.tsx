// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { describe, it, expect } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import { renderWithProviders } from "@/test/renderWithProviders";
import { setupApiServer, rawBody } from "@/test/apiServer";
import Dashboard from "./Dashboard";

const api = setupApiServer();

const STATUS = "/api/v1/status";

const seedDashboard = () => {
  api.get("/api/v1/subscribers", () => ({ items: [], total_count: 0 }));
  api.get("/api/v1/ran/radios", () => ({ items: [], total_count: 0 }));
  api.get("/api/v1/flow-reports/stats", () => ({ protocols: [] }));
  api.get("/api/v1/subscriber-usage", () => []);
  api.get("/api/v1/auth/oidc", () => ({ enabled: false }));
  api.get("/api/v1/metrics", () =>
    rawBody("", { "Content-Type": "text/plain" }),
  );
};

const standalone = {
  initialized: true,
  ready: true,
  version: "v1.18.0",
  schemaVersion: 19,
  cluster: { enabled: false },
};

const clustered = {
  initialized: true,
  ready: true,
  version: "v1.18.0",
  schemaVersion: 19,
  cluster: {
    enabled: true,
    role: "Follower",
    nodeId: 2,
    isLeader: false,
    leaderNodeId: 1,
    appliedIndex: 42,
    appliedSchemaVersion: 19,
  },
};

const HEALTH = "/api/v1/cluster/health";

const card = (title: string) =>
  screen.getByText(title).closest(".MuiCard-root") as HTMLElement;

describe("Dashboard high availability card", () => {
  it("reports a single-server node as a healthy cluster of one", async () => {
    seedDashboard();
    api.get(STATUS, () => standalone);
    api.get(HEALTH, () => ({
      state: "healthy",
      totalVoters: 1,
      healthyVoters: 1,
      failureTolerance: 0,
    }));

    renderWithProviders(<Dashboard />, { auth: {} });

    await waitFor(() =>
      expect(within(card("High Availability")).getByText("1/1")).toBeTruthy(),
    );
  });

  it("reports the healthy voter ratio", async () => {
    seedDashboard();
    api.get(STATUS, () => clustered);
    api.get(HEALTH, () => ({
      state: "healthy",
      totalVoters: 3,
      healthyVoters: 3,
      failureTolerance: 1,
    }));

    renderWithProviders(<Dashboard />, { auth: {} });

    const ha = await waitFor(() => card("High Availability"));

    await waitFor(() => expect(within(ha).getByText("3/3")).toBeTruthy());
  });

  it("reports a degraded voter ratio", async () => {
    seedDashboard();
    api.get(STATUS, () => clustered);
    api.get(HEALTH, () => ({
      state: "degraded",
      totalVoters: 3,
      healthyVoters: 2,
      failureTolerance: 0,
    }));

    renderWithProviders(<Dashboard />, { auth: {} });

    const ha = await waitFor(() => card("High Availability"));

    await waitFor(() => expect(within(ha).getByText("2/3")).toBeTruthy());
  });

  it("says so when no leader is known, rather than showing a ratio", async () => {
    seedDashboard();
    api.get(STATUS, () => clustered);
    api.get(HEALTH, () => ({ state: "no_leader", totalVoters: 3 }));

    renderWithProviders(<Dashboard />, { auth: {} });

    const ha = await waitFor(() => card("High Availability"));

    await waitFor(() => expect(within(ha).getByText("No leader")).toBeTruthy());
    expect(within(ha).queryByText(/\d+\/\d+/)).toBeNull();
  });

  it("distinguishes an unreadable view from a leaderless cluster", async () => {
    seedDashboard();
    api.get(STATUS, () => clustered);
    api.get(HEALTH, () => ({ state: "unknown", totalVoters: 3 }));

    renderWithProviders(<Dashboard />, { auth: {} });

    const ha = await waitFor(() => card("High Availability"));

    await waitFor(() => expect(within(ha).getByText("Unknown")).toBeTruthy());
    expect(within(ha).queryByText("No leader")).toBeNull();
  });
});

const systemValue = async (label: string) => {
  const term = await screen.findByText(label, { selector: "dt" });
  const value = term.nextElementSibling as HTMLElement;
  await waitFor(() =>
    expect(value.querySelector(".MuiSkeleton-root")).toBeNull(),
  );
  return value.textContent;
};

describe("Dashboard system section", () => {
  it("lists the system items in order, without Routines", async () => {
    seedDashboard();
    api.get(STATUS, () => standalone);
    api.get(HEALTH, () => ({
      state: "healthy",
      totalVoters: 1,
      healthyVoters: 1,
      failureTolerance: 0,
    }));
    api.get("/api/v1/metrics", () =>
      rawBody("process_start_time_seconds 1700000000\ngo_goroutines 42\n", {
        "Content-Type": "text/plain",
      }),
    );

    renderWithProviders(<Dashboard />, { auth: {} });

    const system = await screen.findByRole("region", { name: "System" });
    await waitFor(() =>
      expect(
        Array.from(system.querySelectorAll("dt")).map((t) => t.textContent),
      ).toEqual([
        "Encryption Key",
        "Uptime",
        "Process Memory",
        "Datapath Memory",
        "Database Size",
        "Single Sign-On",
      ]),
    );
    expect(await systemValue("Uptime")).not.toBe("N/A");
    expect(screen.queryByText("Routines")).toBeNull();
    expect(screen.queryByText("42")).toBeNull();
  });

  it.each([
    ["pkcs11", "HSM"],
    ["file", "File"],
    [null, "N/A"],
  ] as const)("shows the %s encryption key as %s", async (key, label) => {
    seedDashboard();
    api.get(STATUS, () => ({ ...standalone, encryptionKey: key }));
    api.get(HEALTH, () => ({ state: "healthy", totalVoters: 1 }));

    renderWithProviders(<Dashboard />, { auth: {} });

    expect(await systemValue("Encryption Key")).toBe(label);
  });
});

describe("Dashboard links", () => {
  it("links the radio and subscriber cards", async () => {
    seedDashboard();
    api.get(STATUS, () => standalone);
    api.get(HEALTH, () => ({ state: "healthy", totalVoters: 1 }));

    renderWithProviders(<Dashboard />, { auth: {} });

    expect((await screen.findByText("Radios")).closest("a")).toHaveAttribute(
      "href",
      "/radios",
    );
    expect(screen.getByText("Subscribers").closest("a")).toHaveAttribute(
      "href",
      "/subscribers",
    );
  });
});

describe("Dashboard top data users", () => {
  it("shows each user's number, status and radio, and links roamers to their page", async () => {
    seedDashboard();
    api.get(STATUS, () => standalone);
    api.get(HEALTH, () => ({ state: "healthy", totalVoters: 1 }));
    api.get("/api/v1/subscriber-usage", () => [
      {
        imsi: "001010000000001",
        uplink_bytes: 1000,
        downlink_bytes: 2000,
        total_bytes: 3000,
      },
      {
        imsi: "208930000000001",
        uplink_bytes: 1,
        downlink_bytes: 1,
        total_bytes: 2,
        home_plmn: { mcc: "208", mnc: "93" },
        roaming_partner: "Partner A",
      },
      {
        imsi: "001010000000002",
        uplink_bytes: 0,
        downlink_bytes: 0,
        total_bytes: 0,
      },
    ]);
    api.get("/api/v1/subscribers", ({ params }) =>
      params.getAll("imsi").length
        ? {
            items: [
              {
                imsi: "001010000000001",
                profile_name: "default",
                msisdn: "+15551230001",
                status: {
                  registered: true,
                  connection_state: "connected",
                  systems: ["5G"],
                  last_seen_radio: "gnb-1",
                  last_seen_radio_ref: "gNB:001-01:000001@24",
                },
              },
            ],
            page: 1,
            per_page: 1,
            total_count: 1,
          }
        : { items: [], total_count: 0 },
    );

    renderWithProviders(<Dashboard />, { auth: {} });

    const table = await screen.findByRole("table", { name: "top-data-users" });
    await within(table).findByText("+15551230001");
    expect(within(table).getByText("Connected")).toBeTruthy();
    expect(within(table).getByRole("link", { name: "gnb-1" })).toHaveAttribute(
      "href",
      "/radios/gNB%3A001-01%3A000001%4024",
    );
    expect(within(table).getByText("Roamer · Partner A")).toBeTruthy();
    expect(
      within(table).getByRole("link", { name: "208930000000001" }),
    ).toHaveAttribute("href", "/subscribers/roamers/208930000000001");
    expect(within(table).queryByText("001010000000002")).toBeNull();
  });
});

describe("Dashboard IP allocation and flow protocols", () => {
  it("shows the allocated addresses and the number of flows", async () => {
    seedDashboard();
    api.get(STATUS, () => standalone);
    api.get(HEALTH, () => ({ state: "healthy", totalVoters: 1 }));
    api.get("/api/v1/metrics", () =>
      rawBody("app_ip_addresses 1022\napp_ip_addresses_allocated 7\n", {
        "Content-Type": "text/plain",
      }),
    );
    api.get("/api/v1/flow-reports/stats", () => ({
      protocols: [
        { protocol: 17, count: 30 },
        { protocol: 6, count: 50 },
        { protocol: 1, count: 10 },
        { protocol: 58, count: 5 },
        { protocol: 132, count: 3 },
        { protocol: 47, count: 2 },
      ],
    }));

    renderWithProviders(<Dashboard />, { auth: {} });

    expect(
      await screen.findByRole("meter", { name: "IP addresses allocated" }),
    ).toHaveAttribute("aria-valuenow", "7");
    expect(screen.getByText("of 1,022 addresses")).toBeTruthy();

    expect(await screen.findByText("100 flows")).toBeTruthy();
  });
});
