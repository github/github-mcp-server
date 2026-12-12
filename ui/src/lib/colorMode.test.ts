import assert from "node:assert/strict";
import { test } from "node:test";
import { applyColorModeAttributes, resolveColorMode } from "./colorMode.ts";

test("host theme wins over the OS preference", () => {
  assert.equal(resolveColorMode("dark", false), "dark");
  assert.equal(resolveColorMode("light", true), "light");
});

test("falls back to the OS preference when the host sends no theme", () => {
  assert.equal(resolveColorMode(undefined, true), "dark");
  assert.equal(resolveColorMode(undefined, false), "light");
});

test("ignores unknown host theme values", () => {
  assert.equal(resolveColorMode("high-contrast", true), "dark");
  assert.equal(resolveColorMode("", false), "light");
  assert.equal(resolveColorMode(null, false), "light");
});

test("sets the Primer theme attributes on the root element", () => {
  const attrs = new Map<string, string>();
  const root = {
    setAttribute: (name: string, value: string) => attrs.set(name, value),
  } as unknown as Element;

  applyColorModeAttributes(root, "dark");
  assert.deepEqual(Object.fromEntries(attrs), {
    "data-color-mode": "dark",
    "data-light-theme": "light",
    "data-dark-theme": "dark",
  });

  applyColorModeAttributes(root, "light");
  assert.equal(attrs.get("data-color-mode"), "light");
});
