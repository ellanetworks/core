// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

const escapeXML = (value: string): string =>
  value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&apos;");

type SPT =
  | { method: string }
  | { sessionCase: number }
  | { header: string; content: string };

const sptXML = (spt: SPT): string => {
  let condition: string;
  if ("method" in spt) {
    condition = `      <Method>${escapeXML(spt.method)}</Method>\n`;
  } else if ("sessionCase" in spt) {
    condition = `      <SessionCase>${spt.sessionCase}</SessionCase>\n`;
  } else {
    condition =
      "      <SIPHeader>\n" +
      `        <Header>${escapeXML(spt.header)}</Header>\n` +
      `        <Content>${escapeXML(spt.content)}</Content>\n` +
      "      </SIPHeader>\n";
  }
  return (
    "    <SPT>\n" +
    "      <ConditionNegated>0</ConditionNegated>\n" +
    "      <Group>0</Group>\n" +
    condition +
    "    </SPT>\n"
  );
};

const ifcXML = (
  serverName: string,
  spts: SPT[],
  defaultHandling: 0 | 1,
  includeRegister: boolean,
): string =>
  "<InitialFilterCriteria>\n" +
  "  <TriggerPoint>\n" +
  "    <ConditionTypeCNF>0</ConditionTypeCNF>\n" +
  spts.map(sptXML).join("") +
  "  </TriggerPoint>\n" +
  "  <ApplicationServer>\n" +
  `    <ServerName>${escapeXML(serverName)}</ServerName>\n` +
  `    <DefaultHandling>${defaultHandling}</DefaultHandling>\n` +
  (includeRegister
    ? "    <Extension>\n" +
      "      <IncludeRegisterRequest></IncludeRegisterRequest>\n" +
      "      <IncludeRegisterResponse></IncludeRegisterResponse>\n" +
      "    </Extension>\n"
    : "") +
  "  </ApplicationServer>\n" +
  "</InitialFilterCriteria>\n";

const thirdPartyRegister = (serverName: string): string =>
  ifcXML(serverName, [{ method: "REGISTER" }], 0, true);

export const mcpttCriteriaXML = (serverName: string): string =>
  thirdPartyRegister(serverName) +
  ifcXML(
    serverName,
    [
      { sessionCase: 0 },
      {
        header: "^P-Asserted-Service$",
        content: "^urn:urn-7:3gpp-service\\.ims\\.icsi\\.mcptt$",
      },
    ],
    1,
    false,
  );

export const smsOverIPCriteriaXML = (serverName: string): string =>
  thirdPartyRegister(serverName) +
  ifcXML(
    serverName,
    [
      { method: "MESSAGE" },
      { sessionCase: 0 },
      {
        header: "^Content-Type$",
        content: "^application/vnd\\.3gpp\\.sms$",
      },
    ],
    0,
    false,
  );
