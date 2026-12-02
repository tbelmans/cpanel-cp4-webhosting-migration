import { createTheme } from "@mui/material/styles";

const display = '"Outfit", "Helvetica Neue", Helvetica, Arial, sans-serif';

/**
 * The Material UI theme of the dashboard. It carries the Xenius brand the
 * way styles.css does (same colours for light and dark, titles in Outfit,
 * soft rounded cards), so a Material UI page sits next to the older ones
 * without a seam. Like styles.css it follows the system's light or dark
 * setting.
 */
export const theme = createTheme({
  cssVariables: { colorSchemeSelector: "media" },
  colorSchemes: {
    light: {
      palette: {
        primary: { main: "#287870", dark: "#1e625b", contrastText: "#ffffff" },
        success: { main: "#1d7a4f" },
        error: { main: "#b3261e" },
        warning: { main: "#8a6100" },
        info: { main: "#1a6a85" },
        background: { default: "#ffffff", paper: "#ffffff" },
        text: { primary: "#0f2f2b", secondary: "#56706c" },
        divider: "#dde6e4",
      },
    },
    dark: {
      palette: {
        primary: { main: "#30caba", dark: "#5cd9cc", contrastText: "#052a27" },
        success: { main: "#6fdba5" },
        error: { main: "#ff9d94" },
        warning: { main: "#f7e788" },
        info: { main: "#8fd3e8" },
        background: { default: "#062d2a", paper: "#0a3531" },
        text: { primary: "#eaf3f1", secondary: "#a4bcb8" },
        divider: "#17453f",
      },
    },
  },
  shape: { borderRadius: 10 },
  typography: {
    fontFamily: '"Helvetica Neue", Helvetica, Arial, "Liberation Sans", sans-serif',
    fontSize: 14,
    button: { textTransform: "none", fontWeight: 500 },
    h6: { fontFamily: display, fontSize: 20, fontWeight: 500 },
  },
  components: {
    MuiButton: { defaultProps: { disableElevation: true } },
    MuiCard: { defaultProps: { variant: "outlined" }, styleOverrides: { root: { borderRadius: 14 } } },
    MuiPaper: { styleOverrides: { rounded: { borderRadius: 14 } } },
    MuiTableCell: {
      styleOverrides: {
        root: { fontSize: 14 },
        head: ({ theme }) => ({
          fontWeight: 600,
          color: (theme.vars || theme).palette.text.secondary,
          fontSize: 12.5,
          whiteSpace: "nowrap",
          backgroundColor: "var(--panel-2)",
        }),
        footer: ({ theme }) => ({ fontWeight: 600, color: (theme.vars || theme).palette.text.primary, fontSize: 14 }),
      },
    },
    MuiTooltip: { defaultProps: { arrow: true } },
  },
});
