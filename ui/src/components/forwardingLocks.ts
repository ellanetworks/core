// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

export const forwardingLocks = (ims: boolean, emergency: boolean) => {
  if (emergency) {
    const off = "Always disabled on emergency data networks.";
    return { nat: off, localSwitch: off };
  }

  if (ims) {
    return {
      nat: "Always disabled on IMS data networks.",
      localSwitch: "Always enabled on IMS data networks.",
    };
  }

  return { nat: "", localSwitch: "" };
};
