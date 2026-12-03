// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { FormControlLabel, FormHelperText, Switch } from "@mui/material";
import { useController } from "react-hook-form";
import type { Control, FieldValues, Path } from "react-hook-form";
import * as yup from "yup";
import TextControl from "@/components/form/TextControl";
import SelectControl from "@/components/form/SelectControl";
import NumberControl from "@/components/form/NumberControl";
import {
  ipv4Regex,
  ipv6Regex,
  isValidIpv4Cidr,
  isValidIpv6PoolCidr,
} from "@/utils/ip";
import { PRODUCT } from "@/utils/product";

export const dataNetworkNameRegex =
  /^(?=.{1,100}$)([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)(\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$/;

export const ipv6PoolHelperText = () =>
  `Prefix length between /48 and /60 — ${PRODUCT.name} delegates /64s from within the pool.`;

export const poolAndDnsSchema = {
  ipv4_pool: yup
    .string()
    .test(
      "at-least-one-pool",
      "At least one IP pool (IPv4 or IPv6) is required",
      function (value) {
        const { ipv6_pool } = this.parent;
        return !!(value || ipv6_pool);
      },
    )
    .test(
      "ipv4-pool-format",
      "Must be a valid IPv4 CIDR (e.g., 10.45.0.0/16)",
      (value) => (value ? isValidIpv4Cidr(value) : true),
    )
    .default(""),
  ipv6_pool: yup
    .string()
    .test(
      "at-least-one-pool",
      "At least one IP pool (IPv4 or IPv6) is required",
      function (value) {
        const { ipv4_pool } = this.parent;
        return !!(value || ipv4_pool);
      },
    )
    .test(
      "ipv6-pool-format",
      "Must be a valid IPv6 CIDR with a prefix length between /48 and /60 (e.g., 2001:db8::/56)",
      (value) => (value ? isValidIpv6PoolCidr(value) : true),
    )
    .default(""),
  dns: yup
    .string()
    .test("dns-format", "Must be a valid IPv4 or IPv6 address", (value) => {
      if (!value) return false;
      return ipv4Regex.test(value) || ipv6Regex.test(value);
    })
    .required("DNS is required"),
  mtu: yup.number().min(1).max(65535).required("MTU is required"),
};

export const DataNetworkFields = ({
  autoFocusPool = false,
}: {
  autoFocusPool?: boolean;
}) => (
  <>
    <TextControl name="ipv4_pool" label="IPv4 Pool" autoFocus={autoFocusPool} />
    <TextControl
      name="ipv6_pool"
      label="IPv6 Pool"
      helperText={ipv6PoolHelperText()}
      placeholder="e.g., 2001:db8::/48"
    />
    <TextControl name="dns" label="DNS" />
    <NumberControl name="mtu" label="MTU" />
  </>
);

export const IMSSwitch = <T extends FieldValues>({
  control,
  onChange,
}: {
  control: Control<T>;
  onChange?: (on: boolean) => void;
}) => {
  const { field } = useController({ control, name: "ims" as Path<T> });

  return (
    <>
      <FormControlLabel
        control={
          <Switch
            checked={!!field.value}
            onChange={(_, on) => {
              field.onChange(on);
              onChange?.(on);
            }}
          />
        }
        label="IMS (voice and mission critical services)"
      />
      <FormHelperText>
        Phones get the P-CSCF addresses, traffic is NAT exempt and locally
        switched, and policies use 5QI 5 or 69.
      </FormHelperText>
    </>
  );
};

export const emergencyOptions = [
  { value: "off", label: "Off" },
  { value: "sim_required", label: "Phones with a SIM" },
  { value: "any_phone", label: "Any phone" },
] as const;

export const emergencySchema = yup
  .string()
  .oneOf(["off", "sim_required", "any_phone"] as const)
  .default("off");

export const EmergencySelect = <T extends FieldValues>() => (
  <>
    <SelectControl<T, string>
      name={"emergency" as Path<T>}
      label="Emergency calls"
      options={emergencyOptions}
    />
    <FormHelperText>
      The data network that phones use for emergency calls. At most one data
      network carries them; it has no policies and no IMS switch, and is served
      by one slice.
    </FormHelperText>
  </>
);
