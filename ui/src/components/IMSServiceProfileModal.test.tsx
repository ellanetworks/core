// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { beforeEach, describe, it, expect, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderWithProviders } from "@/test/renderWithProviders";
import { httpError, setupApiServer } from "@/test/apiServer";
import type { IMSServiceProfile } from "@/queries/ims";
import {
  mcpttCriteriaXML,
  smsOverIPCriteriaXML,
} from "@/utils/imsServiceTemplates";
import IMSServiceProfileModal from "./IMSServiceProfileModal";

const api = setupApiServer();

const SP_PATH = "/api/v1/integrations/ims/service-profiles";
const SP_ITEM_PATH = `${SP_PATH}/sp`;
const AS_PATH = "/api/v1/integrations/ims/application-servers";

const MCPTT_URI = "sip:mcptt.ims.example.org";
const IPSMGW_URI = "sip:ipsmgw.ims.example.org";

const customXML = `<InitialFilterCriteria>
  <ApplicationServer>
    <ServerName>sip:conf.example.org</ServerName>
  </ApplicationServer>
</InitialFilterCriteria>
`;

const onSuccess = vi.fn();

beforeEach(() => {
  onSuccess.mockReset();
  api.get(AS_PATH, () => ({
    items: [
      { name: "mcptt", serverName: MCPTT_URI, publicServiceIdentities: [] },
      { name: "ip-sm-gw", serverName: IPSMGW_URI, publicServiceIdentities: [] },
    ],
  }));
});

const openEditor = async (serviceProfile: Omit<IMSServiceProfile, "name">) => {
  renderWithProviders(
    <IMSServiceProfileModal
      open
      onClose={() => {}}
      onSuccess={onSuccess}
      serviceProfile={{ name: "sp", ...serviceProfile }}
    />,
    { auth: { role: "Admin" } },
  );
  return within(
    await screen.findByRole("dialog", { name: "Edit Service Profile" }),
  );
};

const choose = async (
  user: ReturnType<typeof userEvent.setup>,
  scope: ReturnType<typeof within>,
  name: string | RegExp,
  option: string,
) => {
  await waitFor(() =>
    expect(scope.getByRole("combobox", { name })).not.toHaveAttribute(
      "aria-disabled",
    ),
  );
  await user.click(scope.getByRole("combobox", { name }));
  await user.click(await screen.findByRole("option", { name: option }));
};

const xmlField = (dialog: ReturnType<typeof within>) =>
  dialog.getByRole("textbox", { name: "Initial filter criteria XML" });

const putBody = () =>
  api.requests(SP_ITEM_PATH).find((r) => r.method === "PUT")?.body;

describe("IMS service profile modal", () => {
  it("creates an MCPTT service profile", async () => {
    const user = userEvent.setup();
    api.post(SP_PATH, () => ({}));
    renderWithProviders(
      <IMSServiceProfileModal open onClose={() => {}} onSuccess={onSuccess} />,
      { auth: { role: "Admin" } },
    );

    const dialog = within(
      await screen.findByRole("dialog", { name: "Add Service Profile" }),
    );
    await user.click(dialog.getByRole("textbox", { name: "Name" }));
    await user.tab();
    expect(await dialog.findByText("Name is required")).toBeInTheDocument();

    await user.type(dialog.getByRole("textbox", { name: "Name" }), "lab");
    expect(dialog.getByRole("combobox", { name: "Service" })).toHaveTextContent(
      "MCPTT",
    );
    expect(dialog.getByRole("button", { name: "Add" })).toBeDisabled();

    await choose(user, dialog, "Application Server", "mcptt");
    await user.click(dialog.getByRole("button", { name: "Add" }));

    await waitFor(() => expect(onSuccess).toHaveBeenCalled());
    expect(
      api.requests(SP_PATH).find((r) => r.method === "POST")?.body,
    ).toEqual({
      name: "lab",
      initialFilterCriteria: mcpttCriteriaXML(MCPTT_URI),
    });
  });

  it("opens an SMS over IP service profile on its service and server", async () => {
    const dialog = await openEditor({
      initialFilterCriteria: smsOverIPCriteriaXML(IPSMGW_URI),
      applicationServers: ["ip-sm-gw"],
      services: { smsOverIP: "ip-sm-gw" },
    });

    expect(dialog.getByRole("combobox", { name: "Service" })).toHaveTextContent(
      "SMS over IP",
    );
    expect(
      dialog.getByRole("combobox", { name: "Application Server" }),
    ).toHaveTextContent("ip-sm-gw");
    expect(xmlField(dialog)).toHaveValue(smsOverIPCriteriaXML(IPSMGW_URI));
    expect(xmlField(dialog)).toHaveAttribute("readonly");
  });

  it("changes the service of a service profile", async () => {
    const user = userEvent.setup();
    api.put(SP_ITEM_PATH, () => ({}));
    const dialog = await openEditor({
      initialFilterCriteria: smsOverIPCriteriaXML(IPSMGW_URI),
      applicationServers: ["ip-sm-gw"],
      services: { smsOverIP: "ip-sm-gw" },
    });

    await choose(user, dialog, "Service", "MCPTT");
    await choose(user, dialog, "Application Server", "mcptt");
    await user.click(dialog.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onSuccess).toHaveBeenCalled());
    expect(putBody()).toEqual({
      initialFilterCriteria: mcpttCriteriaXML(MCPTT_URI),
    });
  });

  it("opens a custom service profile on its XML", async () => {
    const dialog = await openEditor({
      initialFilterCriteria: customXML,
      applicationServers: ["conference"],
      services: null,
    });

    expect(dialog.getByRole("combobox", { name: "Service" })).toHaveTextContent(
      "Custom",
    );
    expect(xmlField(dialog)).toHaveValue(customXML);
    expect(xmlField(dialog)).not.toHaveAttribute("readonly");
    expect(
      dialog.getByRole("combobox", { name: "Application Server" }),
    ).toHaveAttribute("aria-disabled", "true");
  });

  it("opens a service profile with MCPTT and SMS over IP as custom", async () => {
    const xml = mcpttCriteriaXML(MCPTT_URI) + smsOverIPCriteriaXML(IPSMGW_URI);
    const dialog = await openEditor({
      initialFilterCriteria: xml,
      applicationServers: ["mcptt", "ip-sm-gw"],
      services: { mcptt: "mcptt", smsOverIP: "ip-sm-gw" },
    });

    expect(dialog.getByRole("combobox", { name: "Service" })).toHaveTextContent(
      "Custom",
    );
    expect(xmlField(dialog)).toHaveValue(xml);
  });

  it("starts custom XML from the chosen service", async () => {
    const user = userEvent.setup();
    api.put(SP_ITEM_PATH, () => ({}));
    const dialog = await openEditor({
      initialFilterCriteria: mcpttCriteriaXML(MCPTT_URI),
      applicationServers: ["mcptt"],
      services: { mcptt: "mcptt" },
    });

    await choose(user, dialog, "Application Server", "ip-sm-gw");
    await choose(user, dialog, "Service", "Custom");
    expect(xmlField(dialog)).toHaveValue(mcpttCriteriaXML(IPSMGW_URI));

    fireEvent.change(xmlField(dialog), { target: { value: customXML } });
    await user.click(dialog.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onSuccess).toHaveBeenCalled());
    expect(putBody()).toEqual({ initialFilterCriteria: customXML });
  });

  it("shows the error when the server rejects the XML", async () => {
    const user = userEvent.setup();
    api.put(SP_ITEM_PATH, () =>
      httpError(400, "criterion 1: unexpected element DefaultHandlng"),
    );

    const dialog = await openEditor({
      initialFilterCriteria: customXML,
      applicationServers: ["conference"],
      services: null,
    });
    await user.click(dialog.getByRole("button", { name: "Save" }));

    expect(
      await dialog.findByText(
        "Failed to update service profile: criterion 1: unexpected element DefaultHandlng",
      ),
    ).toBeInTheDocument();
  });
});
