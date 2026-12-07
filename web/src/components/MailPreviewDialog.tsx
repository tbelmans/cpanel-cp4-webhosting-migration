import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Dialog from "@mui/material/Dialog";
import DialogActions from "@mui/material/DialogActions";
import DialogContent from "@mui/material/DialogContent";
import DialogTitle from "@mui/material/DialogTitle";
import Stack from "@mui/material/Stack";
import ToggleButton from "@mui/material/ToggleButton";
import ToggleButtonGroup from "@mui/material/ToggleButtonGroup";
import Typography from "@mui/material/Typography";
import { api } from "../api";

export type MoveMail = "announce" | "action" | "moved" | "handover" | "reverted";

const TITLES: Record<MoveMail, string> = {
  announce: "Announcement",
  action: "Records to set (own DNS)",
  moved: "Moved: the new settings",
  handover: "Contacts, calendars and signatures (example content)",
  reverted: "Back on cPanel: the revert",
};

/** One of the mail move's customer mails, as the customer would get it. Nothing is sent. */
export function MailPreview({ id, mail, at, lang: initial }: { id: number; mail: MoveMail; at?: string; lang?: string }) {
  const [lang, setLang] = useState(initial || "nl");
  const q = useQuery({ queryKey: ["mail-preview", id, mail, lang, at], queryFn: () => api.mailPreview(id, mail, lang, at) });
  return (
    <Box>
      <Stack direction="row" useFlexGap sx={{ gap: 1.5, alignItems: "center", flexWrap: "wrap", mb: 1 }}>
        <ToggleButtonGroup size="small" exclusive value={lang} onChange={(_, v) => v && setLang(v)} aria-label="Language">
          <ToggleButton value="nl">NL</ToggleButton>
          <ToggleButton value="fr">FR</ToggleButton>
          <ToggleButton value="en">EN</ToggleButton>
        </ToggleButtonGroup>
        {q.data && (
          <Typography variant="body2" color="text.secondary" sx={{ minWidth: 0, overflowWrap: "anywhere" }}>
            To {q.data.to || "(no address)"}: <strong>{q.data.subject}</strong>
          </Typography>
        )}
      </Stack>
      {q.data?.redirectTo && (
        <Alert severity="info" sx={{ mb: 1 }}>
          Test mode: it goes to {q.data.redirectTo} instead.
        </Alert>
      )}
      {q.isError && <Alert severity="error">{(q.error as Error).message}</Alert>}
      {q.data && (
        <Box
          component="iframe"
          title={TITLES[mail]}
          srcDoc={q.data.html}
          sandbox=""
          sx={{ width: "100%", height: 520, border: "1px solid", borderColor: "divider", borderRadius: 2, bgcolor: "#f3f6f5" }}
        />
      )}
    </Box>
  );
}

/** A dialog with one of the mails, for the drawer. */
export function MailPreviewDialog({ id, mail, lang, onClose }: { id: number; mail: MoveMail | null; lang?: string; onClose: () => void }) {
  return (
    <Dialog open={mail !== null} onClose={onClose} maxWidth="md" fullWidth>
      <DialogTitle>{mail ? TITLES[mail] : ""}</DialogTitle>
      <DialogContent>{mail && <MailPreview id={id} mail={mail} lang={lang} />}</DialogContent>
      <DialogActions>
        <Button onClick={onClose}>Close</Button>
      </DialogActions>
    </Dialog>
  );
}
