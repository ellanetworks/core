// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { useState } from "react";
import {
  Alert,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
  DialogTitle,
  TextField,
} from "@mui/material";
import { inviteUPF } from "@/queries/integrations";
import { useCopyToClipboard } from "@/hooks/useCopyToClipboard";

export default function AddUPFDialog({
  authToken,
  onCreated,
  onClose,
}: {
  authToken: string;
  onCreated: () => void;
  onClose: () => void;
}) {
  const [name, setName] = useState("");
  const copy = useCopyToClipboard();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [invitation, setInvitation] = useState<Awaited<
    ReturnType<typeof inviteUPF>
  > | null>(null);
  const add = async () => {
    setBusy(true);
    setError("");
    try {
      const result = await inviteUPF(authToken, name.trim());
      setInvitation(result);
      onCreated();
    } catch (e) {
      setError(
        e instanceof Error ? e.message : "Could not create UPF invitation",
      );
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      open
      onClose={busy ? undefined : onClose}
      fullWidth
      maxWidth="sm"
      aria-labelledby="add-upf-title"
    >
      <DialogTitle id="add-upf-title">
        {invitation ? "UPF enrollment token" : "Add UPF"}
      </DialogTitle>
      <DialogContent>
        {error && <Alert severity="error">{error}</Alert>}
        {invitation ? (
          <>
            <DialogContentText>
              Send this single-use token to the administrator of {name.trim()}.
              It is shown only here and expires at{" "}
              {new Date(invitation.expiresAt).toLocaleString()}. On the worker,
              supply it at first startup using <code>-upf-token-file</code>.
            </DialogContentText>
            <TextField
              fullWidth
              multiline
              label="Enrollment token"
              value={invitation.token}
              margin="normal"
              slotProps={{ input: { readOnly: true } }}
              onFocus={(e) => e.target.select()}
            />
          </>
        ) : (
          <>
            <DialogContentText>
              Choose a name for the worker. One invitation enrolls it for all
              eligible core nodes.
            </DialogContentText>
            <TextField
              autoFocus
              label="UPF name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              fullWidth
              margin="normal"
              disabled={busy}
            />
          </>
        )}
      </DialogContent>
      <DialogActions>
        {invitation && (
          <Button
            onClick={() => void copy(invitation.token, "Enrollment token")}
          >
            Copy token
          </Button>
        )}
        <Button onClick={onClose} disabled={busy}>
          {invitation ? "Done" : "Cancel"}
        </Button>
        {!invitation && (
          <Button
            variant="contained"
            onClick={add}
            disabled={busy || !name.trim()}
          >
            Add
          </Button>
        )}
      </DialogActions>
    </Dialog>
  );
}
