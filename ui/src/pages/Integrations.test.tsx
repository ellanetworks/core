// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { beforeEach, describe, it, expect, vi } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  LOCATION_TEST_ID,
  renderWithProviders,
} from "@/test/renderWithProviders";
import { setupApiServer } from "@/test/apiServer";
import AppRouter from "@/router";

vi.mock("@/layouts/CoreLayout", async () => {
  const { Outlet } = await import("react-router-dom");
  return { default: () => <Outlet /> };
});

vi.mock("@/layouts/AuthLayout", async () => {
  const { Outlet } = await import("react-router-dom");
  return { default: () => <Outlet /> };
});

const api = setupApiServer();

beforeEach(() => {
  api.get("/api/v1/integrations/diameter", () => ({
    realm: "epc.mnc001.mcc001.3gppnetwork.org",
    servedRealms: ["epc.mnc001.mcc001.3gppnetwork.org"],
    nodes: [],
    listener: { enabled: false, addresses: [] },
    peers: [],
  }));
  api.get("/api/v1/integrations/ims", () => ({
    pcscfAddresses: [],
    voiceStatus: "no_pcscf",
    homeDomain: "",
    derivedHomeDomain: "ims.mnc001.mcc001.3gppnetwork.org",
    restrictPeers: false,
  }));
  api.get("/api/v1/integrations/ims/allowed-peers", () => ({ items: [] }));
  api.get("/api/v1/integrations/ims/application-servers", () => ({
    items: [],
  }));
  api.get("/api/v1/integrations/ims/service-profiles", () => ({ items: [] }));
  api.get("/api/v1/integrations/sms", () => ({ servingNodeNumber: "" }));
  api.get("/api/v1/integrations/sms/smscs", () => ({ items: [] }));
  api.get("/api/v1/integrations/upfs", () => ({ items: [] }));
  api.get("/api/v1/integrations/roaming/partners", () => ({ items: [] }));
  api.get("/api/v1/integrations/roaming/diameter-peers", () => ({
    items: [],
  }));
  api.get("/api/v1/integrations/roaming/sepp", () => ({
    listener: { configured: false, listening: false },
    trustAnchors: [],
    certificates: [],
  }));
  api.get("/api/v1/networking/interfaces", () => ({}));
  api.get("/api/v1/operator", () => ({
    id: { mcc: "001", mnc: "01" },
    tracking: { supportedTacs: ["000001"] },
    homeNetworkKeys: [],
    nasSecurity: { ciphering: ["AES"], integrity: ["AES"] },
    spn: { fullName: "Ella Networks", shortName: "Ella" },
  }));
});

const renderAt = (path: string) =>
  renderWithProviders(<AppRouter />, {
    initialEntries: [path],
    auth: { role: "Admin" },
  });

const location = () => screen.getByTestId(LOCATION_TEST_ID).textContent;

const selectedTab = () =>
  screen
    .getAllByRole("tab")
    .find((tab) => tab.getAttribute("aria-selected") === "true")?.textContent;

describe("Integrations routes", () => {
  it("shows the named worker's invitation once", async () => {
    const user = userEvent.setup();
    api.get("/api/v1/integrations/upfs", () => ({
      items: [],
      enrollmentEnabled: true,
    }));
    api.post("/api/v1/integrations/upfs", () => ({
      token: "example-invitation",
      expiresAt: "2026-12-02T16:00:00Z",
    }));
    renderAt("/integrations/upfs");
    await user.click(await screen.findByRole("button", { name: "Add UPF" }));
    await user.type(
      screen.getByRole("textbox", { name: "UPF name" }),
      "factory-1",
    );
    await user.click(screen.getByRole("button", { name: /^Add$/ }));
    expect(
      await screen.findByDisplayValue("example-invitation"),
    ).toBeInTheDocument();
    expect(
      api.requests("/api/v1/integrations/upfs").find((r) => r.method === "POST")
        ?.body,
    ).toEqual({ name: "factory-1" });
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(
      screen.queryByDisplayValue("example-invitation"),
    ).not.toBeInTheDocument();
  });
  it("drains and resumes a worker", async () => {
    const user = userEvent.setup();
    api.get("/api/v1/integrations/upfs", () => ({
      admissionEnabled: true,
      items: [
        {
          name: "edge.lab",
          address: "192.0.2.10:9443",
          state: "ready",
          draining: false,
          shared: true,
          networkInstances: ["factory"],
          sessions: 0,
          capacity: 10,
        },
      ],
    }));
    api.put("/api/v1/integrations/upfs/edge.lab/admission", () => ({}));
    renderAt("/integrations/upfs");
    expect(await screen.findByText("192.0.2.10:9443")).toBeInTheDocument();
    const table = within(screen.getByRole("table", { name: "UPFs" }));
    expect(
      table
        .getAllByRole("columnheader")
        .map((cell) => cell.textContent)
        .slice(-2),
    ).toEqual(["Status", "Actions"]);
    expect(table.getAllByRole("cell").at(-2)).toHaveTextContent("Ready");
    await user.click(
      await screen.findByRole("button", { name: "Drain UPF edge.lab" }),
    );
    await waitFor(() =>
      expect(
        api.lastRequest("/api/v1/integrations/upfs/edge.lab/admission")?.body,
      ).toEqual({ action: "drain" }),
    );
  });
  it("hides admission controls on a core without a UPF pool", async () => {
    api.get("/api/v1/integrations/upfs", () => ({
      admissionEnabled: false,
      items: [
        {
          name: "local",
          state: "ready",
          draining: false,
          networkInstances: ["default"],
          sessions: 0,
          capacity: 10,
        },
      ],
    }));
    renderAt("/integrations/upfs");
    expect(await screen.findByText("local")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Drain UPF local" }),
    ).not.toBeInTheDocument();
  });
  it("opens IMS by default", async () => {
    renderAt("/integrations");

    expect(await screen.findByText("IMS Peers")).toBeInTheDocument();
    expect(location()).toBe("/integrations/ims");
    expect(selectedTab()).toBe("IMS");
  });

  it("redirects the former overview to IMS", async () => {
    renderAt("/integrations/overview");

    expect(await screen.findByText("IMS Peers")).toBeInTheDocument();
    expect(location()).toBe("/integrations/ims");
  });

  it("has no overview tab", async () => {
    renderAt("/integrations/ims");

    await screen.findByText("IMS Peers");
    expect(screen.getAllByRole("tab").map((tab) => tab.textContent)).toEqual([
      "IMS",
      "SMS",
      "Roaming",
      "UPFs",
    ]);
  });

  it.each([
    ["/integrations/ims", "IMS", "IMS Peers"],
    ["/integrations/sms", "SMS", "Serving Node Number"],
    ["/integrations/roaming", "Roaming", "No roaming partners yet."],
    ["/integrations/upfs", "UPFs", "No UPFs configured."],
  ])("renders %s", async (path, tab, content) => {
    renderAt(path);

    expect(await screen.findByText(content)).toBeInTheDocument();
    expect(selectedTab()).toBe(tab);
  });

  it("switches tabs", async () => {
    const user = userEvent.setup();
    renderAt("/integrations/ims");

    await user.click(await screen.findByRole("tab", { name: "SMS" }));

    expect(await screen.findByText("SMSCs")).toBeInTheDocument();
    expect(location()).toBe("/integrations/sms");
  });
});
