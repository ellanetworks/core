// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

export const subscriberPath = (imsi: string, roamer: boolean): string =>
  `/subscribers/${roamer ? "roamers/" : ""}${encodeURIComponent(imsi)}`;
