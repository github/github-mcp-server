import assert from "node:assert/strict";
import { test } from "node:test";
import { httpUrl, openExternalLink } from "./links.ts";

test("profile links accept only absolute HTTP(S) URLs", () => {
  assert.equal(httpUrl("https://example.com/blog"), "https://example.com/blog");
  assert.equal(httpUrl("http://example.com"), "http://example.com/");
  for (const value of [
    "javascript:alert(1)",
    "data:text/html,hello",
    "jAvAsCrIpT:alert(1)",
    "//example.com",
    "example.com",
    "https://",
  ]) {
    assert.equal(httpUrl(value), null, value);
  }
});

test("host denial or failure never falls back to the browser", async () => {
  const opened: string[] = [];
  const browserOpen = (url: string) => { opened.push(url); };
  await assert.rejects(openExternalLink("https://example.com", async () => ({ isError: true }), browserOpen));
  await assert.rejects(openExternalLink("https://example.com", async () => { throw new Error("disconnected"); }, browserOpen));
  assert.deepEqual(opened, []);
});

test("valid links use the host when connected and browser only when disconnected", async () => {
  const hostLinks: string[] = [];
  const browserLinks: string[] = [];
  const browserOpen = (url: string) => { browserLinks.push(url); };
  await openExternalLink("https://example.com", async (url) => {
    hostLinks.push(url);
    return {};
  }, browserOpen);
  await openExternalLink("http://example.com", null, browserOpen);
  assert.deepEqual(hostLinks, ["https://example.com/"]);
  assert.deepEqual(browserLinks, ["http://example.com/"]);
  await assert.rejects(openExternalLink("javascript:alert(1)", null, browserOpen));
  assert.deepEqual(browserLinks, ["http://example.com/"]);
});
