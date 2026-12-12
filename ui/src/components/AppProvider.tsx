import { BaseStyles } from "@primer/react";
import { ThemeProvider } from "@primer/react/next";
import "@primer/primitives/dist/css/primitives.css";
import "@primer/primitives/dist/css/functional/themes/light.css";
import "@primer/primitives/dist/css/functional/themes/dark.css";
import "./AppProvider.css";
import type { ReactNode, CSSProperties } from "react";
import { useEffect, useMemo, useSyncExternalStore } from "react";
import type { McpUiHostContext } from "@modelcontextprotocol/ext-apps";
import { FeedbackFooter } from "./FeedbackFooter";
import { applyColorModeAttributes, resolveColorMode } from "../lib/colorMode";

const darkSchemeQuery = "(prefers-color-scheme: dark)";

function subscribeToSystemScheme(onChange: () => void): () => void {
  const query = window.matchMedia(darkSchemeQuery);
  query.addEventListener("change", onChange);
  return () => query.removeEventListener("change", onChange);
}

function getSystemPrefersDark(): boolean {
  return window.matchMedia(darkSchemeQuery).matches;
}

function getServerPrefersDark(): boolean {
  return false;
}

interface AppProviderProps {
  children: ReactNode;
  hostContext?: McpUiHostContext;
}

export function AppProvider({ children, hostContext }: AppProviderProps) {
  const hostTheme = hostContext?.theme;
  const hostVariables = hostContext?.styles?.variables;

  const systemPrefersDark = useSyncExternalStore(
    subscribeToSystemScheme,
    getSystemPrefersDark,
    getServerPrefersDark
  );
  // Prefer the host-supplied theme; fall back to the OS preference.
  const colorMode = resolveColorMode(hostTheme, systemPrefersDark);

  useEffect(() => {
    // Theme the whole document, not only the React tree, so the page
    // background follows the host theme (see AppProvider.css).
    applyColorModeAttributes(document.documentElement, colorMode);
  }, [colorMode]);

  // Project the host's standardized CSS variables onto the root so child
  // components can consume them via `var(--color-...)`. We rely on Primer's
  // own defaults when the host does not supply variables.
  const styleVars = useMemo<CSSProperties | undefined>(() => {
    if (!hostVariables) return undefined;
    const out: Record<string, string> = {};
    for (const [key, value] of Object.entries(hostVariables)) {
      if (typeof value === "string") out[key] = value;
    }
    return out as CSSProperties;
  }, [hostVariables]);

  return (
    <ThemeProvider colorMode={colorMode}>
      <BaseStyles>
        <div style={{ padding: 16, ...styleVars }}>
          {children}
          <FeedbackFooter />
        </div>
      </BaseStyles>
    </ThemeProvider>
  );
}
