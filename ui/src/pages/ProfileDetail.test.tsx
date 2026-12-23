// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { beforeEach, describe, it, expect } from "vitest";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Route, Routes } from "react-router-dom";
import { renderWithProviders } from "@/test/renderWithProviders";
import { httpError, setupApiServer } from "@/test/apiServer";
import ProfileDetail from "./ProfileDetail";

const api = setupApiServer();

const SP_PATH = "/api/v1/profiles/default/ims-service-profiles";

beforeEach(() => {
  api.get("/api/v1/profiles/default", () => ({
    name: "default",
    ue_ambr_uplink: "1 Gbps",
    ue_ambr_downlink: "1 Gbps",
    allow_4g: true,
    allow_5g: true,
  }));
  api.get("/api/v1/policies", () => ({
    items: [],
    page: 1,
    per_page: 100,
    total_count: 0,
  }));
  api.get("/api/v1/integrations/ims/service-profiles", () => ({
    items: [
      {
        name: "mcptt",
        initialFilterCriteria: "",
        applicationServers: [],
        services: {},
      },
      {
        name: "volte",
        initialFilterCriteria: "",
        applicationServers: [],
        services: {},
      },
    ],
  }));
  api.get("/api/v1/networking/data-networks", () => ({
    items: [
      { name: "internet", ims: false },
      { name: "ims", ims: true },
    ],
    page: 1,
    per_page: 100,
    total_count: 2,
  }));
});

const renderProfile = (role = "Admin") =>
  renderWithProviders(
    <Routes>
      <Route path="/profiles/:name" element={<ProfileDetail />} />
    </Routes>,
    { initialEntries: ["/profiles/default"], auth: { role } },
  );

const imsRow = async () =>
  (await screen.findByText("IMS Service Profiles")).closest("tr")!;

const openEdit = async (user: ReturnType<typeof userEvent.setup>) => {
  await user.click(
    await screen.findByRole("button", { name: "Edit configuration" }),
  );
  return within(await screen.findByRole("dialog", { name: "Edit Profile" }));
};

const choose = async (
  user: ReturnType<typeof userEvent.setup>,
  scope: ReturnType<typeof within>,
  name: string | RegExp,
  option: string | RegExp,
) => {
  await user.click(scope.getByRole("combobox", { name }));
  await user.click(await screen.findByRole("option", { name: option }));
};

describe("ProfileDetail IMS service profiles", () => {
  it("shows the service profile of each registration set", async () => {
    api.get(SP_PATH, () => ({ mmtel: "volte", mcptt: null }));
    renderProfile();

    const row = await imsRow();
    await within(row).findByText("volte");
    expect(row).toHaveTextContent("MMTelvolteMCPTTNone");
  });

  it("explains an unassigned registration set on hover", async () => {
    api.get(SP_PATH, () => ({ mmtel: "volte", mcptt: null }));
    renderProfile();

    const row = within(await imsRow());
    await row.findByText("volte");
    await userEvent.hover(row.getByText("None"));
    expect(await screen.findByRole("tooltip")).toHaveTextContent(
      "MCPTT is off for subscribers on this profile",
    );
  });

  it("assigns service profiles from the configuration dialog", async () => {
    const user = userEvent.setup();
    api.get(SP_PATH, () => ({ mmtel: "volte", mcptt: null }));
    api.put(SP_PATH, () => ({}));
    api.put("/api/v1/profiles/default", () => ({}));
    renderProfile();

    await within(await imsRow()).findByText("volte");
    const dialog = await openEdit(user);
    await choose(user, dialog, /MCPTT/, "mcptt");
    await choose(user, dialog, /MMTel/, "None");
    await user.click(dialog.getByRole("button", { name: "Save" }));

    await screen.findByText("Profile updated successfully.");
    expect(api.requests(SP_PATH).find((r) => r.method === "PUT")?.body).toEqual(
      { mmtel: null, mcptt: "mcptt" },
    );
  });

  it("leaves the service profiles alone when they did not change", async () => {
    const user = userEvent.setup();
    api.get(SP_PATH, () => ({ mmtel: "volte", mcptt: null }));
    api.put(SP_PATH, () => ({}));
    api.put("/api/v1/profiles/default", () => ({}));
    renderProfile();

    await within(await imsRow()).findByText("volte");
    const dialog = await openEdit(user);
    await user.click(dialog.getByRole("button", { name: "Save" }));

    await screen.findByText("Profile updated successfully.");
    expect(api.requests(SP_PATH).some((r) => r.method === "PUT")).toBe(false);
  });

  it("shows the error when the server rejects the assignment", async () => {
    const user = userEvent.setup();
    api.get(SP_PATH, () => ({ mmtel: "volte" }));
    api.put(SP_PATH, () => httpError(400, "Service profile not found: mcptt"));
    api.put("/api/v1/profiles/default", () => ({}));
    renderProfile();

    await within(await imsRow()).findByText("volte");
    const dialog = await openEdit(user);
    await choose(user, dialog, /MCPTT/, "mcptt");
    await user.click(dialog.getByRole("button", { name: "Save" }));

    expect(
      await dialog.findByText(
        "Failed to update profile: Service profile not found: mcptt",
      ),
    ).toBeInTheDocument();
  });

  it("hides the edit button from a read-only user", async () => {
    api.get(SP_PATH, () => ({ mmtel: "volte" }));
    renderProfile("Read Only");

    await within(await imsRow()).findByText("volte");
    expect(
      screen.queryByRole("button", { name: "Edit configuration" }),
    ).not.toBeInTheDocument();
  });
});
