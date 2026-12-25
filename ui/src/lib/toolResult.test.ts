import assert from "node:assert/strict";
import { test } from "node:test";
import { completedIssueWriteResult, deferredToolInput, recoverDeferredToolInput } from "./toolResult.ts";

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

test("deferred results provide form input for UI result-only recovery", () => {
  const formInput = { owner: "owner", repo: "repo", pullNumber: 42, body: "Updated" };
  const result = {
    isError: true,
    content: [{ type: "text" as const, text: "Waiting for the form" }],
    _meta: {
      ui: {
        status: "awaiting_user_submission",
        formInput,
      },
    },
  };

  const recovered = deferredToolInput(result);
  assert.deepEqual(recovered, formInput);
  assert.notEqual(recovered, formInput);
});

test("deferred form input rejects non-awaiting and malformed results", () => {
  assert.equal(deferredToolInput(null), null);
  assert.equal(deferredToolInput({
    content: [],
    _meta: { ui: { status: "complete", formInput: { owner: "owner" } } },
  }), null);
  assert.equal(deferredToolInput({
    isError: true,
    content: [],
    _meta: { ui: { status: "awaiting_user_submission", formInput: [] } },
  }), null);
  assert.equal(deferredToolInput({
    isError: true,
    content: [],
    structuredContent: { status: "awaiting_user_submission" },
  }), null);
});

test("legacy awaiting metadata recovers without structured output", () => {
  assert.deepEqual(deferredToolInput({
    isError: true,
    content: [{ type: "text", text: "Waiting for the form" }],
    _meta: {
      ui: {
        status: "awaiting_user_submission",
        formInput: { owner: "owner", repo: "repo", pullNumber: 42 },
      },
    },
  }), { owner: "owner", repo: "repo", pullNumber: 42 });
});

test("matching canonical input is retained when the pending result arrives", () => {
  const canonical = {
    owner: "owner",
    repo: "repo",
    pullNumber: 42,
    reviewers: ["octocat", "github/core"],
  };
  const result = {
    isError: true,
    content: [{ type: "text" as const, text: "Waiting for the form" }],
    _meta: {
      ui: {
        status: "awaiting_user_submission",
        formInput: {
          reviewers: ["octocat", "github/core"],
          pullNumber: 42,
          repo: "repo",
          owner: "owner",
        },
      },
    },
  };

  assert.equal(recoverDeferredToolInput(canonical, result, true), canonical);
  assert.deepEqual(recoverDeferredToolInput(null, result, false), {
    reviewers: ["octocat", "github/core"],
    pullNumber: 42,
    repo: "repo",
    owner: "owner",
  });
});

test("a new deferred invocation replaces stale fallback input", () => {
  const stale = { owner: "owner", repo: "repo", pullNumber: 41, body: "Old" };
  const current = recoverDeferredToolInput(stale, {
    isError: true,
    content: [],
    _meta: {
      ui: {
        status: "awaiting_user_submission",
        formInput: { owner: "owner", repo: "repo", pullNumber: 42, body: "New" },
      },
    },
  }, false);
  assert.deepEqual(current, { owner: "owner", repo: "repo", pullNumber: 42, body: "New" });
});

test("a result-only repeat remains a new invocation even when input is identical", () => {
  const previous = { owner: "owner", repo: "repo", pullNumber: 42, body: "Same" };
  const current = recoverDeferredToolInput(previous, {
    isError: true,
    content: [],
    _meta: {
      ui: {
        status: "awaiting_user_submission",
        formInput: { ...previous },
      },
    },
  }, false);

  assert.deepEqual(current, previous);
  assert.notEqual(current, previous);
});
