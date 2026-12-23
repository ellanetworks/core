// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import React from "react";
import {
  Button,
  Card,
  CardContent,
  Stack,
  Tooltip,
  Typography,
} from "@mui/material";

interface UserPasswordCardProps {
  onChangePassword?: () => void;
  onRemovePassword?: () => void;
  disabled?: boolean;
  changeDisabledReason?: string;
  removeDisabledReason?: string;
  description?: string;
  changeLabel?: string;
}

const UserPasswordCard: React.FC<UserPasswordCardProps> = ({
  onChangePassword,
  onRemovePassword,
  disabled,
  changeDisabledReason,
  removeDisabledReason,
  description = "Keep this account secure by using a strong password and updating it periodically.",
  changeLabel = "Change Password",
}) => {
  return (
    <Card variant="outlined" sx={{ height: "100%" }}>
      <CardContent>
        <Typography variant="h6" sx={{ mb: 1.5 }}>
          Password
        </Typography>
        <Typography variant="body2" color="textSecondary" sx={{ mb: 2 }}>
          {description}
        </Typography>
        <Stack direction="row" spacing={1}>
          {onChangePassword && (
            <Tooltip title={changeDisabledReason ?? ""}>
              <span>
                <Button
                  variant="contained"
                  color="success"
                  onClick={onChangePassword}
                  disabled={disabled || !!changeDisabledReason}
                >
                  {changeLabel}
                </Button>
              </span>
            </Tooltip>
          )}
          {onRemovePassword && (
            <Tooltip title={removeDisabledReason ?? ""}>
              <span>
                <Button
                  variant="outlined"
                  color="error"
                  onClick={onRemovePassword}
                  disabled={disabled || !!removeDisabledReason}
                >
                  Remove Password
                </Button>
              </span>
            </Tooltip>
          )}
        </Stack>
      </CardContent>
    </Card>
  );
};

export default UserPasswordCard;
