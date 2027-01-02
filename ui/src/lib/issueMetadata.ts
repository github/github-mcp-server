export interface IssueMetadataSelection {
  labels: string[];
  assignees: string[];
  milestone: number | null;
}

export interface IssueMetadataEdits {
  labels: boolean;
  assignees: boolean;
  milestone: boolean;
}

export interface IssueMetadataSource {
  owner: string;
  repo: string;
  toolInput: Record<string, unknown> | null;
}

export function isCurrentIssueMetadataSource(
  source: IssueMetadataSource | undefined,
  current: IssueMetadataSource,
): boolean {
  return source?.owner === current.owner &&
    source.repo === current.repo &&
    source.toolInput === current.toolInput;
}

export function applyIssueMetadata(
  params: Record<string, unknown>,
  selection: IssueMetadataSelection,
  edits: IssueMetadataEdits,
  isUpdate: boolean,
  useInputMetadata: boolean,
): void {
  // Only the form's current selections are authoritative. Never let empty
  // selections fall back to values from the original tool invocation.
  for (const field of ["labels", "assignees"] as const) {
    const original = useInputMetadata ? params[field] : undefined;
    delete params[field];
    if (isUpdate && (edits[field] || (Array.isArray(original) && original.length === 0))) {
      params[field] = selection[field];
    } else if (selection[field].length > 0 && (!isUpdate || Array.isArray(original))) {
      params[field] = selection[field];
    }
  }

  const originalMilestone = useInputMetadata ? params.milestone : undefined;
  delete params.milestone;
  if (isUpdate && (edits.milestone || originalMilestone === null)) {
    params.milestone = selection.milestone;
  } else if (selection.milestone !== null && (!isUpdate || originalMilestone != null)) {
    params.milestone = selection.milestone;
  }
}
