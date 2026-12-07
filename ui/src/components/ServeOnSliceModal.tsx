// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React from "react";
import { useController, useForm, type Control } from "react-hook-form";
import { yupResolver } from "@hookform/resolvers/yup";
import * as yup from "yup";
import {
  Autocomplete,
  FormControlLabel,
  Switch,
  TextField,
  Tooltip,
} from "@mui/material";
import FormDialog from "@/components/form/FormDialog";
import SelectControl from "@/components/form/SelectControl";
import {
  createSliceDataNetwork,
  updateSliceDataNetwork,
} from "@/queries/slice_data_networks";
import type { SliceDataNetwork } from "@/hooks/useSliceDataNetworks";
import { useAuth } from "@/contexts/AuthContext";
import { forwardingLocks } from "@/components/forwardingLocks";

const schema = yup.object({
  slice: yup.string().required("Slice is required"),
  nat: yup.boolean().default(false),
  localSwitch: yup.boolean().default(false),
  networkInstance: yup.string().default("default"),
});

type FormValues = yup.InferType<typeof schema>;

interface ServeOnSliceModalProps {
  open: boolean;
  onClose: () => void;
  onSuccess: () => void;
  dataNetwork: string;
  ims: boolean;
  emergency: boolean;
  slices: string[];
  networkInstances: string[];
  initial?: SliceDataNetwork;
}

const LockedSwitch: React.FC<{
  control: Control<FormValues>;
  name: "nat" | "localSwitch";
  label: string;
  lock: string;
}> = ({ control, name, label, lock }) => {
  const { field } = useController({ control, name });

  return (
    <Tooltip title={lock} describeChild>
      <FormControlLabel
        control={
          <Switch
            checked={!!field.value}
            disabled={!!lock}
            onChange={(_, on) => field.onChange(on)}
          />
        }
        label={label}
      />
    </Tooltip>
  );
};

const ServeOnSliceModal: React.FC<ServeOnSliceModalProps> = ({
  open,
  onClose,
  onSuccess,
  dataNetwork,
  ims,
  emergency,
  slices,
  networkInstances,
  initial,
}) => {
  const { accessToken } = useAuth();
  const locks = forwardingLocks(ims, emergency);

  const form = useForm<FormValues>({
    mode: "onTouched",
    resolver: yupResolver(schema),
    values: initial
      ? {
          slice: initial.slice,
          nat: initial.nat,
          localSwitch: initial.local_switch,
          networkInstance: initial.network_instance || "default",
        }
      : {
          slice: slices.length === 1 ? slices[0] : "",
          nat: !ims && !emergency,
          localSwitch: ims,
          networkInstance: "default",
        },
  });

  const { field: networkInstance } = useController({
    control: form.control,
    name: "networkInstance",
  });

  const submit = async (values: FormValues) => {
    if (!accessToken) return false;
    if (initial) {
      await updateSliceDataNetwork(accessToken, values.slice, dataNetwork, {
        nat: values.nat,
        local_switch: values.localSwitch,
        network_instance: values.networkInstance,
      });
      return;
    }
    await createSliceDataNetwork(
      accessToken,
      values.slice,
      dataNetwork,
      values.nat,
      values.localSwitch,
      values.networkInstance,
    );
  };

  const instances = [
    ...new Set([
      "default",
      ...networkInstances,
      initial?.network_instance || "default",
    ]),
  ];

  return (
    <FormDialog
      open={open}
      onClose={onClose}
      onSuccess={onSuccess}
      title={initial ? "Edit Slice" : "Serve on Slice"}
      form={form}
      onSubmit={submit}
      errorPrefix={
        initial
          ? `Failed to update ${dataNetwork} on the slice`
          : `Failed to serve ${dataNetwork} on the slice`
      }
      submitLabel={initial ? "Update" : "Serve"}
      submittingLabel={initial ? "Updating..." : "Serving..."}
      fullWidth={false}
    >
      <SelectControl<FormValues, string>
        name="slice"
        label="Slice"
        options={slices.map((s) => ({ value: s, label: s }))}
        autoFocus={!initial}
        disabled={!!initial}
      />
      <LockedSwitch
        control={form.control}
        name="nat"
        label="NAT"
        lock={locks.nat}
      />
      <LockedSwitch
        control={form.control}
        name="localSwitch"
        label="Local switch"
        lock={locks.localSwitch}
      />
      <Autocomplete
        freeSolo
        autoSelect
        openOnFocus
        disableClearable
        options={instances}
        value={networkInstance.value}
        onChange={(_, value) => {
          const name = value.trim();
          if (name) networkInstance.onChange(name);
        }}
        onBlur={networkInstance.onBlur}
        renderInput={(params) => (
          <TextField
            {...params}
            inputRef={networkInstance.ref}
            label="Network instance"
          />
        )}
      />
    </FormDialog>
  );
};

export default ServeOnSliceModal;
