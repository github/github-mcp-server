import assert from "node:assert/strict";
import { test } from "node:test";
import { completedIssueWriteResult } from "./toolResult.ts";

const issue = {
  id: "123",
  url: "https://github.com/owner/repo/issues/42",
};

test("created issues retain status warnings in legacy and modern results", () => {
  const created = {
    ...issue,
    status_warning: {
      requested: "In review",
      applied: "Backlog",
      message: "Use update_issue_status to correct the existing issue instead of creating it again.",
    },
  };
  for (const payload of [created, { method: "create", issue: created }]) {
    const result = completedIssueWriteResult({
      content: [{ type: "text", text: JSON.stringify(payload) }],
    });
    assert.deepEqual(result, created);
    assert.equal(result?.url, issue.url);
    assert.equal(result?.status_warning?.applied, "Backlog");
  }
});

test("ordinary creates and updates still return the completed issue", () => {
  for (const payload of [issue, { method: "create", issue }, { method: "update", issue }]) {
    assert.deepEqual(completedIssueWriteResult({
      content: [{ type: "text", text: JSON.stringify(payload) }],
    }), issue);
  }
});

test("errors and deferred submissions do not look like completed issues", () => {
  assert.equal(completedIssueWriteResult(null), null);
  assert.equal(completedIssueWriteResult({
    isError: true,
    content: [{ type: "text", text: JSON.stringify(issue) }],
  }), null);
  const awaiting = { status: "awaiting_user_submission", reason: "Waiting for the form" };
  for (const structuredContent of [undefined, awaiting]) {
    assert.equal(completedIssueWriteResult({
      content: [{ type: "text", text: JSON.stringify(awaiting) }],
      structuredContent,
    }), null);
  }
});
