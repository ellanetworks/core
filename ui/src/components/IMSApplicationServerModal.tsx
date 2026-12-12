// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React from "react";
import { useForm } from "react-hook-form";
import { yupResolver } from "@hookform/resolvers/yup";
import * as yup from "yup";
import {
  createIMSApplicationServer,
  isSIPURI,
  updateIMSApplicationServer,
  type IMSApplicationServer,
} from "@/queries/ims";
import { useAuth } from "@/contexts/AuthContext";
import FormDialog from "@/components/form/FormDialog";
import TextControl from "@/components/form/TextControl";

interface IMSApplicationServerModalProps {
  open: boolean;
  onClose: () => void;
  onSuccess: () => void;
  applicationServer?: IMSApplicationServer;
}

const sipURI = (required: string) =>
  yup
    .string()
    .default("")
    .test("required", required, (v) => !!v?.trim())
    .test(
      "uri",
      "Must be a SIP URI, for example sip:as.ims.example.org",
      (v) => !v?.trim() || isSIPURI(v),
    );

export const splitIdentities = (value: string | undefined): string[] => {
  const identities: string[] = [];
  let current = "";
  let inWildcard = false;
  for (const c of value ?? "") {
    if (c === "!") inWildcard = !inWildcard;
    if (!inWildcard && (c === "," || /\s/.test(c))) {
      identities.push(current);
      current = "";
    } else {
      current += c;
    }
  }
  identities.push(current);
  return identities.filter(Boolean);
};

const schema = yup.object({
  name: yup
    .string()
    .default("")
    .test("required", "Name is required", (v) => !!v?.trim()),
  serverName: sipURI("Server name is required"),
  psis: yup
    .string()
    .default("")
    .test("identities", (value, ctx) => {
      const identities = splitIdentities(value);
      const invalid = identities.find((i) => !isSIPURI(i));
      if (invalid)
        return ctx.createError({
          message: `${invalid} is not a SIP URI, for example sip:conference@ims.example.org`,
        });
      const duplicate = identities.find((i, n) => identities.indexOf(i) !== n);
      if (duplicate)
        return ctx.createError({ message: `${duplicate} is listed twice` });
      return true;
    }),
});

type FormValues = yup.InferType<typeof schema>;

const IMSApplicationServerModal: React.FC<IMSApplicationServerModalProps> = ({
  open,
  onClose,
  onSuccess,
  applicationServer,
}) => {
  const { accessToken } = useAuth();
  const editing = !!applicationServer;
  const form = useForm<FormValues>({
    mode: "onTouched",
    resolver: yupResolver(schema),
    values: {
      name: applicationServer?.name ?? "",
      serverName: applicationServer?.serverName ?? "",
      psis: (applicationServer?.publicServiceIdentities ?? []).join(", "),
    },
  });
  const submit = async (values: FormValues) => {
    if (!accessToken) return false;
    const input = {
      serverName: values.serverName.trim(),
      publicServiceIdentities: splitIdentities(values.psis),
    };
    if (applicationServer) {
      await updateIMSApplicationServer(
        accessToken,
        applicationServer.name,
        input,
      );
    } else {
      await createIMSApplicationServer(accessToken, {
        name: values.name.trim(),
        ...input,
      });
    }
  };

  return (
    <FormDialog
      open={open}
      onClose={onClose}
      onSuccess={onSuccess}
      title={editing ? "Edit Application Server" : "Add Application Server"}
      description="A SIP application server that the S-CSCF forwards matching requests to."
      form={form}
      onSubmit={submit}
      errorPrefix={
        editing
          ? "Failed to update application server"
          : "Failed to add application server"
      }
      submitLabel={editing ? "Update" : "Add"}
      submittingLabel={editing ? "Updating..." : "Adding..."}
    >
      <TextControl<FormValues>
        name="name"
        label="Name"
        placeholder="mcptt"
        disabled={editing}
        autoFocus={!editing}
      />
      <TextControl<FormValues>
        name="serverName"
        label="Server Name"
        placeholder="sip:mcptt.ims.example.org"
        helperText="SIP URI the S-CSCF sends requests to."
        autoFocus={editing}
      />
      <TextControl<FormValues>
        name="psis"
        label="Public Service Identities"
        placeholder="sip:conference@ims.example.org"
        helperText="SIP URIs this server hosts, separated by commas. Use !.*! as a wildcard. Leave empty for none."
      />
    </FormDialog>
  );
};

export default IMSApplicationServerModal;
