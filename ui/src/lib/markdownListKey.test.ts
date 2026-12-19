import assert from "node:assert/strict";
import { test } from "node:test";
import { shouldContinueMarkdownList } from "./markdownListKey.ts";

const enter = { key: "Enter", shiftKey: false, nativeEvent: { isComposing: false, keyCode: 13 } };

test("leaves Enter to the IME during composition", () => {
  assert.equal(shouldContinueMarkdownList({
    ...enter,
    nativeEvent: { isComposing: true, keyCode: 13 },
  }), false);
});

test("leaves Enter to the IME when keyCode 229 is the only composition signal", () => {
  assert.equal(shouldContinueMarkdownList({
    ...enter,
    nativeEvent: { isComposing: false, keyCode: 229 },
  }), false);
});

test("continues a list on plain Enter only", () => {
  assert.equal(shouldContinueMarkdownList(enter), true);
  assert.equal(shouldContinueMarkdownList({ ...enter, shiftKey: true }), false);
  assert.equal(shouldContinueMarkdownList({ ...enter, key: "Tab" }), false);
});
