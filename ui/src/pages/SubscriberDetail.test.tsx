// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { describe, it, expect } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Route, Routes } from "react-router-dom";
import { renderWithProviders } from "@/test/renderWithProviders";
import { setupApiServer } from "@/test/apiServer";
import { flowStats, usageBySubscriber } from "@/test/fixtures";
import SubscriberDetail from "./SubscriberDetail";

const api = setupApiServer();

const IMSI = "001010100007487";

const seedSubscriber = (
  msisdn = "+15551230001",
  extra: Record<string, unknown> = {},
  ims: Record<string, unknown> = {
    pcscfAddresses: [],
    voiceStatus: "no_pcscf",
  },
) => {
  api.get("/api/v1/integrations/ims", () => ({
    homeDomain: "",
    derivedHomeDomain: "ims.mnc001.mcc001.3gppnetwork.org",
    restrictPeers: true,
    ...ims,
  }));
  api.get("/api/v1/subscribers/:imsi", () => ({
    imsi: IMSI,
    profile_name: "default",
    msisdn,
    registrations: [],
    sessions: [],
    ...extra,
  }));
  api.get("/api/v1/subscriber-usage", () => usageBySubscriber({}));
  api.get("/api/v1/flow-reports/stats", () => flowStats());
};

const renderDetail = (role = "Admin") =>
  renderWithProviders(
    <Routes>
      <Route path="/subscribers/:imsi" element={<SubscriberDetail />} />
    </Routes>,
    { initialEntries: [`/subscribers/${IMSI}`], auth: { role } },
  );

describe("Subscriber MSISDN", () => {
  it("lets an admin edit the MSISDN", async () => {
    seedSubscriber();
    renderDetail("Admin");

    expect(
      await screen.findByRole("button", { name: "Edit MSISDN" }),
    ).toBeInTheDocument();
  });

  it("hides the MSISDN edit from a read-only user", async () => {
    seedSubscriber();
    renderDetail("Read Only");

    expect(await screen.findByText("+15551230001")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Edit MSISDN" }),
    ).not.toBeInTheDocument();
  });
});

const voiceOn = { pcscfAddresses: ["10.6.0.5"], voiceStatus: "enabled" };

const identities = (
  userState: string,
  msisdn = true,
  mcpttState: string | null = null,
) => ({
  private_identity: `${IMSI}@ims.mnc001.mcc001.3gppnetwork.org`,
  public_identities: [
    ...(msisdn
      ? [
          {
            identity: "tel:+15551230001",
            barred: false,
            registration_set: "mmtel",
            user_state: userState,
          },
        ]
      : []),
    {
      identity: `sip:${IMSI}@ims.mnc001.mcc001.3gppnetwork.org`,
      barred: true,
      registration_set: "mmtel",
      user_state: userState,
    },
    ...(msisdn && mcpttState
      ? [
          {
            identity: "sip:mcptt-15551230001@ims.mnc001.mcc001.3gppnetwork.org",
            barred: false,
            registration_set: "mcptt",
            user_state: mcpttState,
          },
        ]
      : []),
  ],
});

const registered = (voiceOverPS: boolean) => [
  {
    system: "5G",
    registered: true,
    connection_state: "connected",
    last_seen_at: "2026-03-16T12:34:56Z",
    ims_voice_over_ps: voiceOverPS,
    connection: null,
  },
];

const row = async (label: string) => {
  const key = await screen.findByText(label);
  return key.closest(".MuiTypography-root")!.parentElement!;
};

const imsCard = async () =>
  within(
    (await screen.findByRole("heading", { name: "IMS" })).closest(
      ".MuiCard-root",
    ) as HTMLElement,
  );

const setRow = async (set: string) =>
  within(
    (await imsCard()).getByText("Registration").closest(".MuiTypography-root")!
      .parentElement!,
  ).getByText(set).parentElement!;

const hoverHelp = async (set: string, chip: string) => {
  await userEvent.hover(within(await setRow(set)).getByText(chip));
  return screen.findByRole("tooltip");
};

describe("Subscriber status", () => {
  it("keeps the Systems and Connection rows while the subscriber is away", async () => {
    seedSubscriber();
    renderDetail();

    expect(await row("Systems")).toHaveTextContent("—");
    expect(await row("Connection")).toHaveTextContent("—");
  });

  it("links to the subscriber's network events", async () => {
    seedSubscriber();
    renderDetail();

    const link = await screen.findByRole("link", {
      name: /View network events/,
    });
    expect(link).toHaveAttribute(
      "href",
      `/radios/events?subscriber_id=${IMSI}`,
    );
  });
});

describe("Subscriber IMS", () => {
  it("shows the MMTel registration once voice is offered", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("registered"), registrations: registered(true) },
      voiceOn,
    );
    renderDetail();

    expect(await setRow("MMTel")).toHaveTextContent("Registered");
  });

  it("shows the MCPTT registration apart from MMTel", async () => {
    seedSubscriber(
      "+15551230001",
      {
        ims: identities("not_registered", true, "registered"),
        registrations: registered(true),
      },
      voiceOn,
    );
    renderDetail();

    expect(await setRow("MMTel")).toHaveTextContent("Not registered");
    expect(await setRow("MCPTT")).toHaveTextContent("Registered");
    expect(await setRow("MCPTT")).not.toHaveTextContent("Not registered");
  });

  it("shows MCPTT as not registered while its client is not registered", async () => {
    seedSubscriber(
      "+15551230001",
      {
        ims: identities("registered", true, "not_registered"),
        registrations: registered(true),
      },
      voiceOn,
    );
    renderDetail();

    expect(await setRow("MMTel")).toHaveTextContent("Registered");
    expect(await setRow("MCPTT")).toHaveTextContent("Not registered");
  });

  it("shows MCPTT as off without an MCPTT identity", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("registered"), registrations: registered(true) },
      voiceOn,
    );
    renderDetail();

    expect(await setRow("MCPTT")).toHaveTextContent("Off");
    expect(await hoverHelp("MCPTT", "Off")).toHaveTextContent(
      "The profile has no MCPTT service profile",
    );
  });

  it("shows the identities of the subscription", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("registered"), registrations: registered(true) },
      voiceOn,
    );
    renderDetail();

    const identity = within(await row("User Identity"));
    expect(identity.getByText("Private").nextElementSibling).toHaveTextContent(
      `${IMSI}@ims.mnc001.mcc001.3gppnetwork.org`,
    );
    const publicIdentities = identity.getByText("Public").nextElementSibling;
    expect(publicIdentities).toHaveTextContent("tel:+15551230001");
    expect(publicIdentities).not.toHaveTextContent(
      `sip:${IMSI}@ims.mnc001.mcc001.3gppnetwork.org`,
    );
  });

  it("says the phone has no number when every identity is barred", async () => {
    seedSubscriber("", { ims: identities("not_registered", false) }, voiceOn);
    renderDetail();

    expect(await setRow("MMTel")).toHaveTextContent("Off");
    expect(await setRow("MCPTT")).toHaveTextContent("Off");
    expect(await hoverHelp("MMTel", "Off")).toHaveTextContent(
      "The subscriber has no MSISDN",
    );
  });

  it("explains a network-side cause", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("not_registered") },
      { pcscfAddresses: ["2001:db8::5"], voiceStatus: "ip_family_mismatch" },
    );
    renderDetail();

    expect(await setRow("MMTel")).toHaveTextContent("Off");
    expect(await setRow("MMTel")).not.toHaveTextContent("P-CSCF");
    expect(await setRow("MCPTT")).toHaveTextContent("Off");
    expect(await hoverHelp("MMTel", "Off")).toHaveTextContent(
      "No P-CSCF address matches the ims data network's IP family",
    );
  });

  it("says when the phone was not offered voice at its last registration", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("not_registered"), registrations: registered(false) },
      voiceOn,
    );
    renderDetail();

    expect(await setRow("MMTel")).toHaveTextContent("Off");
    expect(await setRow("MCPTT")).toHaveTextContent("Off");
    expect(await hoverHelp("MMTel", "Off")).toHaveTextContent(
      "next registration",
    );
  });

  it("says voice is not offered while its advertisement is off", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("not_registered"), registrations: registered(true) },
      { ...voiceOn, advertiseVoice: false },
    );
    renderDetail();

    expect(await setRow("MMTel")).toHaveTextContent("Off");
    expect(await hoverHelp("MMTel", "Off")).toHaveTextContent(
      "Advertise IMS Voice is off in Integrations › IMS",
    );
  });

  it("says a subscriber is not subscribed when IMS is set up", async () => {
    seedSubscriber("+15551230001", {}, voiceOn);
    renderDetail();

    expect(await setRow("MMTel")).toHaveTextContent("Off");
    expect(await setRow("MCPTT")).toHaveTextContent("Off");
    expect(await hoverHelp("MCPTT", "Off")).toHaveTextContent(
      "The profile has no policy on the ims data network",
    );
    expect(await row("User Identity")).toHaveTextContent("—");
  });

  it("shows IMS as off on a network without a P-CSCF", async () => {
    seedSubscriber();
    renderDetail();

    expect(await setRow("MMTel")).toHaveTextContent("Off");
    expect(await hoverHelp("MMTel", "Off")).toHaveTextContent(
      "No P-CSCF address is set in Integrations › IMS",
    );
  });

  it("shows SMS over IMS through the registered IP-SM-GW", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("registered"), ip_sm_gw: ipSMGW },
      voiceOn,
    );
    renderDetail();

    expect(await hoverHelp("SMS", "Registered")).toHaveTextContent(
      "Through the IP-SM-GW +15550000100 (ims.ims.mnc001.mcc001.3gppnetwork.org)",
    );
  });

  it("shows SMS over IMS as not registered without an IP-SM-GW", async () => {
    seedSubscriber("+15551230001", { ims: identities("registered") }, voiceOn);
    renderDetail();

    expect(await setRow("SMS")).toHaveTextContent("Not registered");
  });

  it("shows SMS over IMS as off with the rest of the IMS", async () => {
    seedSubscriber("+15551230001", {}, voiceOn);
    renderDetail();

    expect(await setRow("SMS")).toHaveTextContent("Off");
  });

  it("shows the S-CSCF serving the subscriber", async () => {
    seedSubscriber(
      "+15551230001",
      {
        ims: {
          ...identities("registered"),
          scscf_name: "sip:scscf-ims-a1.ims.mnc001.mcc001.3gppnetwork.org:6060",
        },
      },
      voiceOn,
    );
    renderDetail();

    expect(await row("Serving IMS")).toHaveTextContent(
      "sip:scscf-ims-a1.ims.mnc001.mcc001.3gppnetwork.org:6060",
    );
  });
});

const ipSMGW = {
  number: "+15550000100",
  diameter_host: "ims.ims.mnc001.mcc001.3gppnetwork.org",
  diameter_realm: "ims.mnc001.mcc001.3gppnetwork.org",
};

const deregisterButton = () =>
  screen.queryByRole("button", { name: "Deregister" });

describe("Subscriber IMS deregistration", () => {
  it("offers it while the subscriber is registered with the IMS", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("registered"), registrations: registered(true) },
      voiceOn,
    );
    renderDetail();

    expect(
      await screen.findByRole("button", { name: "Deregister" }),
    ).toBeEnabled();
  });

  it("offers it while only an IP-SM-GW is registered", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("not_registered"), ip_sm_gw: ipSMGW },
      voiceOn,
    );
    renderDetail();

    expect(
      await screen.findByRole("button", { name: "Deregister" }),
    ).toBeEnabled();
  });

  it("disables it when there is nothing to clear", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("not_registered") },
      voiceOn,
    );
    renderDetail();

    expect(await setRow("MMTel")).toBeInTheDocument();
    expect(deregisterButton()).toBeDisabled();
  });

  it("disables it for a read-only user", async () => {
    seedSubscriber(
      "+15551230001",
      { ims: identities("registered"), ip_sm_gw: ipSMGW },
      voiceOn,
    );
    renderDetail("Read Only");

    expect(await setRow("MMTel")).toHaveTextContent("Registered");
    expect(deregisterButton()).toBeDisabled();
  });

  it.each([
    [true, "Subscriber deregistered from the IMS."],
    [false, "The IMS did not answer"],
  ])(
    "deregisters after confirmation (acknowledged: %s)",
    async (acknowledged, message) => {
      seedSubscriber(
        "+15551230001",
        { ims: identities("registered"), ip_sm_gw: ipSMGW },
        voiceOn,
      );
      api.post("/api/v1/subscribers/:imsi/ims/deregister", () => ({
        message: "IMS registration cleared",
        acknowledged,
      }));
      renderDetail();

      await userEvent.click(
        await screen.findByRole("button", { name: "Deregister" }),
      );
      const dialog = await screen.findByRole("dialog");
      await userEvent.click(
        within(dialog).getByRole("button", { name: "Deregister" }),
      );

      expect(await screen.findByText(new RegExp(message))).toBeInTheDocument();
      await waitFor(() =>
        expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
      );
      expect(
        api.requests(`/api/v1/subscribers/${IMSI}/ims/deregister`),
      ).toHaveLength(1);
    },
  );
});
