// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { describe, expect, it } from "vitest";
import { mcpttCriteriaXML, smsOverIPCriteriaXML } from "./imsServiceTemplates";

const register = (server: string) => `<InitialFilterCriteria>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <Method>REGISTER</Method>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>${server}</ServerName>
    <DefaultHandling>0</DefaultHandling>
    <Extension>
      <IncludeRegisterRequest></IncludeRegisterRequest>
      <IncludeRegisterResponse></IncludeRegisterResponse>
    </Extension>
  </ApplicationServer>
</InitialFilterCriteria>
`;

const mcptt = (server: string) =>
  register(server) +
  `<InitialFilterCriteria>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <SessionCase>0</SessionCase>
    </SPT>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <SIPHeader>
        <Header>^P-Asserted-Service$</Header>
        <Content>^urn:urn-7:3gpp-service\\.ims\\.icsi\\.mcptt$</Content>
      </SIPHeader>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>${server}</ServerName>
    <DefaultHandling>1</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
`;

const sms = (server: string) =>
  register(server) +
  `<InitialFilterCriteria>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <Method>MESSAGE</Method>
    </SPT>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <SessionCase>0</SessionCase>
    </SPT>
    <SPT>
      <ConditionNegated>0</ConditionNegated>
      <Group>0</Group>
      <SIPHeader>
        <Header>^Content-Type$</Header>
        <Content>^application/vnd\\.3gpp\\.sms$</Content>
      </SIPHeader>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>${server}</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
`;

describe("imsServiceTemplates", () => {
  it("writes the MCPTT criteria", () => {
    expect(mcpttCriteriaXML("sip:mcptt.example.org")).toBe(
      mcptt("sip:mcptt.example.org"),
    );
  });

  it("writes the SMS over IP criteria", () => {
    expect(smsOverIPCriteriaXML("sip:ipsmgw.example.org")).toBe(
      sms("sip:ipsmgw.example.org"),
    );
  });

  it("escapes the server name", () => {
    expect(mcpttCriteriaXML("sip:a&b@example.org")).toContain(
      "<ServerName>sip:a&amp;b@example.org</ServerName>",
    );
  });
});
