// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React from "react";
import { Box, Typography } from "@mui/material";
import { useTheme } from "@mui/material/styles";
import { Link as RouterLink } from "react-router-dom";

const GridLink: React.FC<{ to: string; children: React.ReactNode }> = ({
  to,
  children,
}) => {
  const theme = useTheme();
  return (
    <Box
      sx={{
        display: "flex",
        alignItems: "center",
        width: "100%",
        height: "100%",
      }}
    >
      <RouterLink
        to={to}
        style={{ textDecoration: "none" }}
        onClick={(e: React.MouseEvent) => e.stopPropagation()}
      >
        <Typography
          variant="body2"
          sx={{
            color: theme.palette.link,
            textDecoration: "underline",
            "&:hover": { textDecoration: "underline" },
          }}
        >
          {children}
        </Typography>
      </RouterLink>
    </Box>
  );
};

export default GridLink;
