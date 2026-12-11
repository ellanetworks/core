// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { describe, it, expect, vi } from "vitest";
import { screen, within, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderWithProviders } from "@/test/renderWithProviders";
import { setupApiServer } from "@/test/apiServer";
import DataNetworkSlices from "./DataNetworkSlices";

const api = setupApiServer();

const pairs = [
  {
    slice: "default",
    data_network: "internet",
    nat: true,
    local_switch: false,
    network_instance: "default",
  },
];

const render = (ims = false, emergency = false) =>
  renderWithProviders(
    <DataNetworkSlices
      accessToken="token"
      dataNetwork="internet"
      ims={ims}
      emergency={emergency}
      slices={["default", "iot"]}
      snssais={{
        default: { sst: 1, sd: "102030" },
        iot: { sst: 1, sd: "" },
      }}
      pairs={pairs}
      networkInstances={["default", "ims"]}
      canEdit
      onError={vi.fn()}
    />,
    { auth: {} },
  );

describe("DataNetworkSlices", () => {
  const PUT = "/api/v1/slices/default/data-networks/internet";

  const openEdit = async (user: ReturnType<typeof userEvent.setup>) => {
    await user.click(screen.getByRole("button", { name: "Edit default" }));
    return screen.findByRole("dialog", { name: "Edit Slice" });
  };

  it("shows forwarding as read-only text", () => {
    render();

    const row = screen.getByRole("row", { name: /default/ });
    expect(row).toHaveTextContent("Enabled");
    expect(row).toHaveTextContent("Disabled");
    expect(within(row).queryByRole("switch")).toBeNull();
  });

  it("keeps the table when no slice serves the data network", () => {
    renderWithProviders(
      <DataNetworkSlices
        accessToken="token"
        dataNetwork="internet"
        ims={false}
        emergency={false}
        slices={["default"]}
        snssais={{ default: { sst: 1, sd: "" } }}
        pairs={[]}
        networkInstances={["default"]}
        canEdit
        onError={vi.fn()}
      />,
      { auth: {} },
    );

    expect(screen.getByRole("columnheader", { name: "Slice" })).toBeVisible();
    expect(
      screen.getByRole("cell", {
        name: "No slice serves this data network yet, so no policy can use it.",
      }),
    ).toBeVisible();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("edits the forwarding of one slice", async () => {
    const user = userEvent.setup();
    api.put("/api/v1/slices/:name/data-networks/:dn", () => ({}));
    render();

    const dialog = await openEdit(user);
    expect(
      within(dialog).getByRole("combobox", { name: "Slice" }),
    ).toHaveAttribute("aria-disabled", "true");

    await user.click(within(dialog).getByRole("switch", { name: "NAT" }));
    await user.click(
      within(dialog).getByRole("switch", { name: "Local switch" }),
    );
    await user.click(
      within(dialog).getByRole("combobox", { name: "Network instance" }),
    );
    await user.click(await screen.findByRole("option", { name: "ims" }));
    await user.click(within(dialog).getByRole("button", { name: "Update" }));

    await waitFor(() =>
      expect(api.lastRequest(PUT)?.body).toEqual({
        nat: false,
        local_switch: true,
        network_instance: "ims",
      }),
    );
  });

  it("serves the data network on another slice", async () => {
    const user = userEvent.setup();
    api.post("/api/v1/slices/:name/data-networks", () => ({}));
    render();

    await user.click(screen.getByRole("button", { name: /Serve on slice/ }));

    const dialog = await screen.findByRole("dialog", {
      name: "Serve on Slice",
    });
    expect(
      within(dialog).getByRole("combobox", { name: "Slice" }),
    ).toHaveTextContent("iot");
    await user.click(within(dialog).getByRole("button", { name: "Serve" }));

    await waitFor(() =>
      expect(api.lastRequest("/api/v1/slices/iot/data-networks")?.body).toEqual(
        {
          data_network: "internet",
          nat: true,
          local_switch: false,
          network_instance: "default",
        },
      ),
    );
  });

  it("locks forwarding when editing an IMS data network", async () => {
    const user = userEvent.setup();
    render(true);

    const dialog = await openEdit(user);

    expect(within(dialog).getByRole("switch", { name: "NAT" })).toBeDisabled();
    expect(
      within(dialog).getByRole("switch", { name: "Local switch" }),
    ).toBeDisabled();
  });

  it("serves an emergency data network on one slice only, without forwarding", async () => {
    const user = userEvent.setup();
    render(false, true);

    expect(
      screen.getByRole("button", { name: /Serve on slice/ }),
    ).toBeDisabled();

    const dialog = await openEdit(user);
    expect(within(dialog).getByRole("switch", { name: "NAT" })).toBeDisabled();
  });

  it("presets and locks forwarding when serving an IMS data network", async () => {
    const user = userEvent.setup();
    render(true);

    await user.click(screen.getByRole("button", { name: /Serve on slice/ }));

    const dialog = await screen.findByRole("dialog", {
      name: "Serve on Slice",
    });
    const nat = within(dialog).getByRole("switch", { name: "NAT" });
    const local = within(dialog).getByRole("switch", { name: "Local switch" });

    expect(nat).toBeDisabled();
    expect(nat).not.toBeChecked();
    expect(local).toBeDisabled();
    expect(local).toBeChecked();
  });

  it("shows the S-NSSAI of each slice", () => {
    render();

    const row = screen.getByRole("row", { name: /default/ });
    expect(row).toHaveTextContent("SST 1 · SD 102030");
  });

  it("asks before it stops serving a slice", async () => {
    const user = userEvent.setup();
    api.delete("/api/v1/slices/:name/data-networks/:dn", () => ({}));
    render();

    await user.click(
      screen.getByRole("button", { name: "Stop serving on default" }),
    );

    const dialog = await screen.findByRole("dialog", {
      name: "Stop Serving on Slice",
    });
    expect(api.lastRequest(PUT)).toBeUndefined();

    await user.click(
      within(dialog).getByRole("button", { name: /Delete|Confirm/ }),
    );

    await waitFor(() => expect(api.lastRequest(PUT)).toBeDefined());
  });
});
