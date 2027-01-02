import assert from "node:assert/strict";
import { test } from "node:test";
import { applyIssueMetadata, isCurrentIssueMetadataSource, type IssueMetadataSelection, type IssueMetadataEdits } from "./issueMetadata.ts";

const empty = { labels: [], assignees: [], milestone: null };
const untouched = { labels: false, assignees: false, milestone: false };
const edited = { labels: true, assignees: true, milestone: true };
const prefill = { labels: ["bug", "urgent"], assignees: ["octocat"], milestone: 3 };

function submit(
  input: Record<string, unknown>,
  selection: IssueMetadataSelection,
  edits: IssueMetadataEdits = untouched,
  update = false,
  useInputMetadata = true,
): Record<string, unknown> {
  const params = { title: "Example", ...input };
  applyIssueMetadata(params, selection, edits, update, useInputMetadata);
  return params;
}

test("create drops all removed prefilled metadata", () => {
  assert.deepEqual(submit(prefill, empty, edited), { title: "Example" });
});

test("create sends only visible selections, not unmatched input", () => {
  assert.deepEqual(submit(prefill, { ...empty, labels: ["bug"] }), {
    title: "Example", labels: ["bug"],
  });
});

test("switching repositories discards source metadata", () => {
  assert.deepEqual(submit(prefill, empty, untouched, false, false), { title: "Example" });
  assert.deepEqual(submit(prefill, empty, untouched, true, false), { title: "Example" });
  assert.deepEqual(submit(prefill, { ...empty, labels: ["new"] },
    { ...untouched, labels: true }, true, false), { title: "Example", labels: ["new"] });
});

test("update sends explicit clears after user edits even when input did not include metadata", () => {
  assert.deepEqual(submit({}, empty, edited, true), {
    title: "Example", labels: [], assignees: [], milestone: null,
  });
  assert.deepEqual(submit(prefill, empty, edited, true), {
    title: "Example", labels: [], assignees: [], milestone: null,
  });
});

test("update omits untouched or unresolved metadata, including existing visible values", () => {
  assert.deepEqual(submit({}, empty, untouched, true), { title: "Example" });
  assert.deepEqual(submit({}, prefill, untouched, true), { title: "Example" });
  assert.deepEqual(submit(prefill, empty, untouched, true), { title: "Example" });
});

test("update keeps explicit clear requests and visible input selections", () => {
  assert.deepEqual(submit({ labels: [], assignees: [], milestone: null }, empty, untouched, true), {
    title: "Example", labels: [], assignees: [], milestone: null,
  });
  assert.deepEqual(submit(prefill, { ...prefill, labels: ["bug"] }, untouched, true), {
    title: "Example", ...prefill, labels: ["bug"],
  });
});

test("update edits only the touched field", () => {
  assert.deepEqual(submit({}, { ...prefill, assignees: [] },
    { ...untouched, assignees: true }, true), { title: "Example", assignees: [] });
});


test("picker metadata belongs to exactly one invocation and repository", () => {
  const input = { labels: ["bug"] };
  const source = { owner: "owner", repo: "one", toolInput: input };
  assert.equal(isCurrentIssueMetadataSource(source, { ...source }), true);
  assert.equal(isCurrentIssueMetadataSource(source, { ...source, repo: "two" }), false);
  assert.equal(isCurrentIssueMetadataSource(source, { ...source, owner: "other" }), false);
  assert.equal(isCurrentIssueMetadataSource(source, { ...source, toolInput: { ...input } }), false);
  assert.equal(isCurrentIssueMetadataSource(undefined, source), false);
});
