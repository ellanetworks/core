// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React from "react";
import {
  useForm,
  useWatch,
  type FieldErrors,
  type Resolver,
  type ResolverResult,
} from "react-hook-form";
import { useQuery } from "@tanstack/react-query";
import { Box, MenuItem, TextField, Tooltip } from "@mui/material";
import {
  createIMSServiceProfile,
  listIMSApplicationServers,
  updateIMSServiceProfile,
  type IMSApplicationServer,
  type IMSServiceProfile,
} from "@/queries/ims";
import {
  mcpttCriteriaXML,
  smsOverIPCriteriaXML,
} from "@/utils/imsServiceTemplates";
import { useAuth } from "@/contexts/AuthContext";
import FormDialog, { stripStatusPrefix } from "@/components/form/FormDialog";
import TextControl from "@/components/form/TextControl";

interface IMSServiceProfileModalProps {
  open: boolean;
  onClose: () => void;
  onSuccess: () => void;
  serviceProfile?: IMSServiceProfile;
}

type Service = "mcptt" | "smsOverIP" | "custom";

interface FormValues {
  name: string;
  service: Service;
  server: string;
  criteria: string;
}

const services: { value: Service; label: string; serverHelperText: string }[] =
  [
    {
      value: "mcptt",
      label: "MCPTT",
      serverHelperText: "Server that handles MCPTT registrations and calls.",
    },
    {
      value: "smsOverIP",
      label: "SMS over IP",
      serverHelperText: "IP-SM-GW that handles short messages.",
    },
    { value: "custom", label: "Custom", serverHelperText: "" },
  ];

const templates: Record<Exclude<Service, "custom">, (uri: string) => string> = {
  mcptt: mcpttCriteriaXML,
  smsOverIP: smsOverIPCriteriaXML,
};

const initialSelection = (
  serviceProfile?: IMSServiceProfile,
): Pick<FormValues, "service" | "server"> => {
  if (!serviceProfile) return { service: "mcptt", server: "" };
  const { mcptt, smsOverIP } = serviceProfile.services ?? {};
  if (mcptt && !smsOverIP) return { service: "mcptt", server: mcptt };
  if (smsOverIP && !mcptt) return { service: "smsOverIP", server: smsOverIP };
  return { service: "custom", server: "" };
};

const validate: Resolver<FormValues> = async (values) => {
  const errors: FieldErrors<FormValues> = {};
  if (!values.name.trim())
    errors.name = { type: "required", message: "Name is required" };
  if (values.service !== "custom" && !values.server)
    errors.server = {
      type: "required",
      message: "Application server is required",
    };
  if (Object.keys(errors).length)
    return { values: {}, errors } as ResolverResult<FormValues>;
  return { values, errors: {} } as ResolverResult<FormValues>;
};

const IMSServiceProfileModal: React.FC<IMSServiceProfileModalProps> = ({
  open,
  onClose,
  onSuccess,
  serviceProfile,
}) => {
  const { accessToken, authReady } = useAuth();
  const editing = !!serviceProfile;

  const serversQuery = useQuery<IMSApplicationServer[]>({
    queryKey: ["ims-application-servers"],
    enabled: authReady && !!accessToken,
    queryFn: () => listIMSApplicationServers(accessToken!),
  });
  const servers = serversQuery.data ?? [];

  const form = useForm<FormValues>({
    mode: "onTouched",
    resolver: validate,
    defaultValues: {
      name: serviceProfile?.name ?? "",
      ...initialSelection(serviceProfile),
      criteria: serviceProfile?.initialFilterCriteria ?? "",
    },
  });
  const [service, server, criteria] = useWatch({
    control: form.control,
    name: ["service", "server", "criteria"],
  });
  const serverError = form.formState.errors.server?.message;

  const serverNameOf = (name: string) =>
    servers.find((s) => s.name === name)?.serverName;

  const generated = (values: Pick<FormValues, "service" | "server">) => {
    if (values.service === "custom") return undefined;
    const uri = serverNameOf(values.server);
    return uri ? templates[values.service](uri) : undefined;
  };

  const chooseService = (next: Service) => {
    if (next === "custom") {
      const xml = generated({ service, server });
      if (xml !== undefined)
        form.setValue("criteria", xml, { shouldDirty: true });
    }
    form.setValue("service", next, { shouldDirty: true, shouldValidate: true });
  };

  const serverChoices = [
    ...servers.map((s) => s.name),
    ...(server && !servers.some((s) => s.name === server) ? [server] : []),
  ];

  const submit = async (values: FormValues) => {
    if (!accessToken) return false;
    const xml = generated(values) ?? values.criteria;
    if (serviceProfile) {
      await updateIMSServiceProfile(accessToken, serviceProfile.name, xml);
    } else {
      await createIMSServiceProfile(accessToken, values.name.trim(), xml);
    }
  };

  const selected = services.find((s) => s.value === service)!;
  const custom = service === "custom";

  return (
    <FormDialog
      open={open}
      onClose={onClose}
      onSuccess={onSuccess}
      title={editing ? "Edit Service Profile" : "Add Service Profile"}
      description="The IMS service that subscribers given this service profile get, and the application server that provides it."
      form={form}
      onSubmit={submit}
      formatError={stripStatusPrefix}
      errorPrefix={
        editing
          ? "Failed to update service profile"
          : "Failed to add service profile"
      }
      submitLabel={editing ? "Save" : "Add"}
      submittingLabel={editing ? "Saving..." : "Adding..."}
    >
      <TextControl<FormValues>
        name="name"
        label="Name"
        placeholder="mcptt"
        disabled={editing}
        autoFocus={!editing}
      />
      <TextField
        select
        fullWidth
        margin="normal"
        label="Service"
        value={service}
        onChange={(e) => chooseService(e.target.value as Service)}
        helperText="Choose Custom to write the initial filter criteria yourself."
      >
        {services.map((s) => (
          <MenuItem key={s.value} value={s.value}>
            {s.label}
          </MenuItem>
        ))}
      </TextField>
      <Tooltip title={custom ? "Set in the initial filter criteria" : ""} arrow>
        <Box>
          <TextField
            select
            fullWidth
            margin="normal"
            label="Application Server"
            value={custom ? "" : server}
            onChange={(e) => {
              form.setValue("server", e.target.value, {
                shouldDirty: true,
                shouldValidate: true,
              });
            }}
            disabled={custom || !serversQuery.isSuccess}
            error={!custom && !!serverError}
            helperText={
              custom
                ? "Set in the initial filter criteria."
                : (serverError ?? selected.serverHelperText)
            }
          >
            {serverChoices.length === 0 && (
              <MenuItem value="" disabled>
                No application servers
              </MenuItem>
            )}
            {serverChoices.map((name) => (
              <MenuItem key={name} value={name}>
                {name}
              </MenuItem>
            ))}
          </TextField>
        </Box>
      </Tooltip>
      <Tooltip title={custom ? "" : "Choose Custom to edit"} arrow>
        <Box>
          <TextField
            fullWidth
            multiline
            rows={14}
            margin="normal"
            label="Initial Filter Criteria"
            value={
              custom
                ? criteria
                : (generated({ service, server }) ??
                  (serversQuery.isSuccess ? "" : criteria))
            }
            onChange={(e) =>
              form.setValue("criteria", e.target.value, { shouldDirty: true })
            }
            helperText={
              custom
                ? "3GPP XML, checked from top to bottom. ServerName is a server's Server Name."
                : "Generated from the service and application server. Choose Custom to edit."
            }
            sx={
              custom
                ? undefined
                : {
                    "& .MuiInputLabel-root, & .MuiInputBase-input": {
                      color: "text.disabled",
                      WebkitTextFillColor: "currentColor",
                    },
                    "& .MuiInputBase-root": { bgcolor: "action.hover" },
                    "& .MuiOutlinedInput-notchedOutline": {
                      borderColor: "action.disabled",
                    },
                  }
            }
            slotProps={{
              inputLabel: { shrink: true },
              input: { readOnly: !custom },
              htmlInput: {
                "aria-label": "Initial filter criteria XML",
                spellCheck: false,
                style: { fontFamily: "monospace", fontSize: 12 },
              },
            }}
          />
        </Box>
      </Tooltip>
    </FormDialog>
  );
};

export default IMSServiceProfileModal;
