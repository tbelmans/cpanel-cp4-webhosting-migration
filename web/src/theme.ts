import { createTheme } from "@mui/material/styles";

/**
 * The Material UI theme of the dashboard. Its colours are the ones in
 * styles.css (--bg, --panel, --accent, …), for light and for dark, so a
 * Material UI page sits next to the older ones without a seam. Like
 * styles.css it follows the system's light or dark setting.
 */
export const theme = createTheme({
  cssVariables: { colorSchemeSelector: "media" },
  colorSchemes: {
    light: {
      palette: {
        primary: { main: "#2459d6", contrastText: "#ffffff" },
        success: { main: "#137a3e" },
        error: { main: "#b42318" },
        warning: { main: "#9a5b00" },
        info: { main: "#1d55c2" },
        background: { default: "#f5f6f8", paper: "#ffffff" },
        text: { primary: "#1c2330", secondary: "#667085" },
        divider: "#e2e5ea",
      },
    },
    dark: {
      palette: {
        primary: { main: "#5b8cff", contrastText: "#0b1020" },
        success: { main: "#5fd08a" },
        error: { main: "#ff8a80" },
        warning: { main: "#f2bb55" },
        info: { main: "#8fb2ff" },
        background: { default: "#0f1218", paper: "#171b23" },
        text: { primary: "#e6e8ec", secondary: "#9099a8" },
        divider: "#2a303b",
      },
    },
  },
  shape: { borderRadius: 8 },
  typography: {
    fontFamily: 'system-ui, -apple-system, "Segoe UI", Roboto, sans-serif',
    fontSize: 14,
    button: { textTransform: "none", fontWeight: 600 },
    h6: { fontSize: 18, fontWeight: 650 },
  },
  components: {
    MuiButton: { defaultProps: { disableElevation: true } },
    MuiCard: { defaultProps: { variant: "outlined" } },
    MuiTableCell: {
      styleOverrides: {
        root: { fontSize: 14 },
        head: ({ theme }) => ({ fontWeight: 600, color: (theme.vars || theme).palette.text.secondary, fontSize: 13, whiteSpace: "nowrap" }),
        footer: ({ theme }) => ({ fontWeight: 650, color: (theme.vars || theme).palette.text.primary, fontSize: 14 }),
      },
    },
    MuiTooltip: { defaultProps: { arrow: true } },
  },
});
