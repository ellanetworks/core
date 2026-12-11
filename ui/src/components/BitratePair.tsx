// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React from "react";
import { Box, Typography } from "@mui/material";
import { North as NorthIcon, South as SouthIcon } from "@mui/icons-material";

const BitratePair: React.FC<{ uplink: string; downlink: string }> = ({
  uplink,
  downlink,
}) => (
  <Box
    sx={{
      display: "grid",
      gridTemplateColumns: "repeat(2, 7.5rem)",
      alignItems: "center",
      height: "100%",
    }}
  >
    <Box sx={{ display: "flex", alignItems: "center", gap: 0.5 }}>
      <NorthIcon sx={{ fontSize: 16, color: (t) => t.palette.chart.uplink }} />
      <Typography variant="body2">{uplink}</Typography>
    </Box>
    <Box sx={{ display: "flex", alignItems: "center", gap: 0.5 }}>
      <SouthIcon
        sx={{ fontSize: 16, color: (t) => t.palette.chart.downlink }}
      />
      <Typography variant="body2">{downlink}</Typography>
    </Box>
  </Box>
);

export default BitratePair;
