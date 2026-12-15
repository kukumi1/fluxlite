import { createContext, useContext, useEffect, useState } from "react";
import { isEmbedMode } from "./api";
import { readPreference, writePreference } from "./lib/preferences";

export type Theme = "light" | "dark";
const STORAGE_KEY = "fluxlite-theme";

function storedTheme(): Theme | null {
  if (isEmbedMode()) {
    const requested = new URLSearchParams(window.location.search).get("theme");
    if (requested === "light" || requested === "dark") return requested;
    const parent = readPreference("pulse.theme");
    if (parent === "light" || parent === "dark") return parent;
    if (parent === "auto") return preferred();
  }
  const saved = readPreference(STORAGE_KEY);
  return saved === "light" || saved === "dark" ? saved : null;
}

function preferred(): Theme {
  return window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
}

function paintTheme(theme: Theme) {
  const root = document.documentElement;
  if (isEmbedMode()) root.dataset.pulseEmbed = "1";
  else delete root.dataset.pulseEmbed;
  root.classList.toggle("dark", theme === "dark");
}

/** Paint before React mounts so the saved theme never flashes the default one. */
export function applyStoredTheme() {
  paintTheme(storedTheme() ?? preferred());
}

export interface ThemeState {
  theme: Theme;
  setTheme: (next: Theme) => void;
  toggle: () => void;
}

// One provider owns the theme for all pages; switching tabs never resets it.
const ThemeContext = createContext<ThemeState | null>(null);

export function useThemeState(): ThemeState {
  const [theme, setTheme] = useState<Theme>(() => storedTheme() ?? preferred());

  useEffect(() => {
    paintTheme(theme);
    if (!isEmbedMode()) writePreference(STORAGE_KEY, theme);
  }, [theme]);

  return {
    theme,
    setTheme,
    toggle: () => setTheme((current) => current === "dark" ? "light" : "dark"),
  };
}

export const ThemeProvider = ThemeContext.Provider;

export function useTheme(): ThemeState {
  const state = useContext(ThemeContext);
  if (!state) throw new Error("useTheme 必须在 ThemeProvider 内使用");
  return state;
}
