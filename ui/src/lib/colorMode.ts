export type ColorMode = "light" | "dark";

/**
 * Picks the color mode for a view. The host theme wins when it is a known
 * value. Otherwise the OS preference (`prefers-color-scheme`) decides.
 */
export function resolveColorMode(hostTheme: unknown, prefersDark: boolean): ColorMode {
  if (hostTheme === "light" || hostTheme === "dark") return hostTheme;
  return prefersDark ? "dark" : "light";
}

/**
 * Sets the Primer theme attributes on the root element. Primer's theme CSS
 * defines its color variables and `color-scheme` on elements that carry these
 * attributes. They must be on `<html>` so that the page background and the
 * document's color scheme follow the theme. If the document stays in the light
 * scheme inside a dark host, the browser paints an opaque white canvas behind
 * the view.
 */
export function applyColorModeAttributes(root: Element, colorMode: ColorMode): void {
  root.setAttribute("data-color-mode", colorMode);
  root.setAttribute("data-light-theme", "light");
  root.setAttribute("data-dark-theme", "dark");
}
