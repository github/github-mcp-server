import assert from "node:assert/strict";
import { test, type TestContext } from "node:test";
import { JSDOM } from "jsdom";
import { act, createElement, StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { useLoadingTimeout } from "../hooks/useLoadingTimeout.ts";

function setup(t: TestContext) {
  const dom = new JSDOM("<!doctype html><div id='root'></div>");
  const globals = { window: dom.window, document: dom.window.document, IS_REACT_ACT_ENVIRONMENT: true };
  const previous = Object.getOwnPropertyDescriptors(globalThis);
  for (const [name, value] of Object.entries(globals)) {
    Object.defineProperty(globalThis, name, { value, configurable: true });
  }
  const container = dom.window.document.getElementById("root")!;
  const root = createRoot(container);
  t.after(async () => {
    await act(() => root.unmount());
    dom.window.close();
    for (const name of Object.keys(globals)) {
      const descriptor = previous[name];
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else Reflect.deleteProperty(globalThis, name);
    }
  });
  t.mock.timers.enable({ apis: ["setTimeout"] });

  function LoadingView({ loading }: { loading: boolean }) {
    const timedOut = useLoadingTimeout(loading);
    return createElement("p", null, !loading ? "ready" : timedOut ? "timed out" : "loading");
  }
  const render = async (loading: boolean) => {
    await act(() => root.render(createElement(StrictMode, null, createElement(LoadingView, { loading }))));
  };
  const advance = async (milliseconds: number) => {
    await act(() => t.mock.timers.tick(milliseconds));
  };
  return { container, render, advance };
}

test("loading times out, recovers on late input, and resets for the next invocation", async (t) => {
  const { container, render, advance } = setup(t);
  await render(true);
  await advance(29_999);
  assert.equal(container.textContent, "loading");
  await advance(1);
  assert.equal(container.textContent, "timed out");

  await render(false);
  assert.equal(container.textContent, "ready");
  await render(true);
  assert.equal(container.textContent, "loading");
  await advance(30_000);
  assert.equal(container.textContent, "timed out");
});

test("finishing loading cancels the previous invocation's deadline", async (t) => {
  const { container, render, advance } = setup(t);
  await render(true);
  await advance(20_000);
  await render(false);
  assert.equal(container.textContent, "ready");

  await render(true);
  await advance(10_000);
  assert.equal(container.textContent, "loading");
  await advance(20_000);
  assert.equal(container.textContent, "timed out");
  await render(false);
  await advance(60_000);
  assert.equal(container.textContent, "ready");
});
