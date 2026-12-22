// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { describe, expect, it } from "vitest";
import { subscriberPath } from "./subscriberPath";

describe("subscriberPath", () => {
  it("links a home subscriber to the subscriber page", () => {
    expect(subscriberPath("001010000000001", false)).toBe(
      "/subscribers/001010000000001",
    );
  });

  it("links a roamer to the roamer page", () => {
    expect(subscriberPath("208930000000001", true)).toBe(
      "/subscribers/roamers/208930000000001",
    );
  });
});
