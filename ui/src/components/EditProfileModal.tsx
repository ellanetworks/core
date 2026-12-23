// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React from "react";
import { Controller, useForm } from "react-hook-form";
import { useQuery } from "@tanstack/react-query";
import { MenuItem, TextField, Typography } from "@mui/material";
import { yupResolver } from "@hookform/resolvers/yup";
import * as yup from "yup";
import { APIProfile, updateProfile } from "@/queries/profiles";
import { useAuth } from "@/contexts/AuthContext";
import FormDialog from "@/components/form/FormDialog";
import TextControl from "@/components/form/TextControl";
import { AccessCheckboxes, parseAmbr } from "@/components/profileForm";
import { AmbrFields, ambrSchema } from "@/components/form/BitrateFields";
import {
  imsRegistrationSetLabels,
  imsRegistrationSets,
  listIMSServiceProfiles,
  setProfileIMSServiceProfiles,
  type IMSServiceProfile,
  type ProfileIMSServiceProfiles,
} from "@/queries/ims";

interface EditProfileModalProps {
  open: boolean;
  onClose: () => void;
  onSuccess: () => void;
  initialData: APIProfile;
  imsServiceProfiles?: ProfileIMSServiceProfiles;
}

const schema = yup.object({
  name: yup.string().required(),
  ...ambrSchema,
  allow4g: yup.boolean().required(),
  allow5g: yup.boolean().required(),
  mmtel: yup.string().default(""),
  mcptt: yup.string().default(""),
});

type FormValues = yup.InferType<typeof schema>;

const EditProfileModal: React.FC<EditProfileModalProps> = ({
  open,
  onClose,
  onSuccess,
  initialData,
  imsServiceProfiles,
}) => {
  const { accessToken, authReady } = useAuth();

  const serviceProfilesQuery = useQuery<IMSServiceProfile[]>({
    queryKey: ["ims-service-profiles"],
    enabled: authReady && !!accessToken && !!imsServiceProfiles,
    queryFn: () => listIMSServiceProfiles(accessToken!),
  });
  const serviceProfileNames = [
    ...new Set(
      [
        ...(serviceProfilesQuery.data ?? []).map((sp) => sp.name),
        imsServiceProfiles?.mmtel,
        imsServiceProfiles?.mcptt,
      ].filter((name): name is string => !!name),
    ),
  ];

  const up = parseAmbr(initialData.ue_ambr_uplink);
  const down = parseAmbr(initialData.ue_ambr_downlink);

  const form = useForm<FormValues>({
    mode: "onTouched",
    resolver: yupResolver(schema),
    values: {
      name: initialData.name,
      ambrUpValue: up.num,
      ambrUpUnit: up.unit,
      ambrDownValue: down.num,
      ambrDownUnit: down.unit,
      allow4g: initialData.allow_4g,
      allow5g: initialData.allow_5g,
      mmtel: imsServiceProfiles?.mmtel ?? "",
      mcptt: imsServiceProfiles?.mcptt ?? "",
    },
  });

  const submit = async (values: FormValues) => {
    if (!accessToken) return false;
    await updateProfile(
      accessToken,
      initialData.name,
      `${values.ambrUpValue} ${values.ambrUpUnit}`,
      `${values.ambrDownValue} ${values.ambrDownUnit}`,
      values.allow4g,
      values.allow5g,
    );

    if (
      imsServiceProfiles &&
      ((imsServiceProfiles.mmtel ?? "") !== values.mmtel ||
        (imsServiceProfiles.mcptt ?? "") !== values.mcptt)
    ) {
      await setProfileIMSServiceProfiles(accessToken, initialData.name, {
        mmtel: values.mmtel || null,
        mcptt: values.mcptt || null,
      });
    }
  };

  return (
    <FormDialog
      open={open}
      onClose={onClose}
      onSuccess={onSuccess}
      title="Edit Profile"
      form={form}
      onSubmit={submit}
      errorPrefix="Failed to update profile"
      submitLabel="Save"
      submittingLabel="Saving..."
    >
      <TextControl<FormValues> name="name" label="Name" disabled />
      <AmbrFields<FormValues>
        valueName="ambrUpValue"
        unitName="ambrUpUnit"
        label="Bitrate Uplink"
      />
      <AmbrFields<FormValues>
        valueName="ambrDownValue"
        unitName="ambrDownUnit"
        label="Bitrate Downlink"
      />
      <AccessCheckboxes
        control={form.control}
        allow4gName="allow4g"
        allow5gName="allow5g"
      />
      {imsServiceProfiles && (
        <>
          <Typography variant="subtitle2" sx={{ mt: 2 }}>
            IMS Service Profiles
          </Typography>
          <Typography variant="body2" color="textSecondary">
            Choose which IMS services subscribers on this profile get, for voice
            and for MCPTT. Service profiles are managed in Integrations › IMS.
          </Typography>
          {imsRegistrationSets.map((set) => (
            <Controller
              key={set}
              name={set}
              control={form.control}
              render={({ field }) => (
                <TextField
                  {...field}
                  select
                  fullWidth
                  margin="normal"
                  label={imsRegistrationSetLabels[set]}
                  slotProps={{
                    select: { displayEmpty: true },
                    inputLabel: { shrink: true },
                  }}
                >
                  <MenuItem value="">None</MenuItem>
                  {serviceProfileNames.map((name) => (
                    <MenuItem key={name} value={name}>
                      {name}
                    </MenuItem>
                  ))}
                </TextField>
              )}
            />
          ))}
        </>
      )}
    </FormDialog>
  );
};

export default EditProfileModal;
