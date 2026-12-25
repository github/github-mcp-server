import type { CallToolResult } from "@modelcontextprotocol/client";

export interface IssueWriteResult {
  id?: string;
  ID?: string;
  number?: number;
  title?: string;
  body?: string;
  url?: string;
  html_url?: string;
  URL?: string;
  status_warning?: {
    requested: string;
    applied: string;
    message: string;
  };
}

export function deferredToolInput(result: CallToolResult | null): Record<string, unknown> | null {
  if (!result) return null;

  const metadata = asRecord(result._meta);
  const uiMetadata = asRecord(metadata?.ui);
  const structuredContent = asRecord(result.structuredContent);
  const status = uiMetadata?.status ?? structuredContent?.status;
  if (status !== "awaiting_user_submission") return null;

  const formInput = asRecord(uiMetadata?.formInput);
  return formInput ? { ...formInput } : null;
}

export function recoverDeferredToolInput(
  current: Record<string, unknown> | null,
  result: CallToolResult,
  canonicalInputReceived: boolean,
): Record<string, unknown> | null {
  const formInput = deferredToolInput(result);
  if (!formInput) return current;
  return canonicalInputReceived && sameJSONValue(current, formInput) ? current : formInput;
}

export function completedIssueWriteResult(result: CallToolResult | null): IssueWriteResult | null {
  const payload = completedToolResult<IssueWriteResult & { issue?: IssueWriteResult; status?: string }>(result);
  if (!payload || payload.status === "awaiting_user_submission") return null;
  const issue = payload.issue ?? payload;
  return issue.url || issue.html_url || issue.URL ? issue : null;
}

/**
 * Returns the parsed JSON payload of a *completed* tool result, or `null` when
 * the result is absent, an error, or the deferral sentinel (structured
 * `status` of `"awaiting_user_submission"`, set by the server's
 * `NewToolResultAwaitingFormSubmission`).
 *
 * Form-backed write Views (create_pull_request, issue_write,
 * update_pull_request) use this to tell apart "the server deferred and is
 * waiting for my form submission" from "the server already executed". Without
 * it, a View renders its input form off in-app state alone and will show e.g. a
 * "Create pull request" form for a PR that was already created up-front (when
 * the agent passed `show_ui=false` or parameters the form can't represent).
 *
 * See github/copilot-mcp-core#1864 for the full show/defer state machine.
 */
export function completedToolResult<T = Record<string, unknown>>(
  result: CallToolResult | null,
): T | null {
  if (!result || result.isError) return null;

  const status = (result.structuredContent as { status?: string } | undefined)
    ?.status;
  if (status === "awaiting_user_submission") return null;

  const textContent = result.content?.find((c) => c.type === "text");
  if (!textContent || textContent.type !== "text" || !textContent.text) {
    return null;
  }

  try {
    return JSON.parse(textContent.text) as T;
  } catch {
    return null;
  }
}

function asRecord(value: unknown): Record<string, unknown> | null {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? value as Record<string, unknown>
    : null;
}

function sameJSONValue(left: unknown, right: unknown): boolean {
  if (left === right) return true;
  if (Array.isArray(left) && Array.isArray(right)) {
    return left.length === right.length && left.every((value, index) => sameJSONValue(value, right[index]));
  }
  const leftRecord = asRecord(left);
  const rightRecord = asRecord(right);
  if (!leftRecord || !rightRecord) return false;

  const leftKeys = Object.keys(leftRecord);
  const rightKeys = Object.keys(rightRecord);
  return leftKeys.length === rightKeys.length
    && leftKeys.every((key) => Object.hasOwn(rightRecord, key) && sameJSONValue(leftRecord[key], rightRecord[key]));
}
