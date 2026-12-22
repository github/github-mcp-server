#!/usr/bin/env bash
set -euo pipefail

pr="repos/${GH_REPO}/issues/$1"
labels=$(gh api "$pr" --jq '[.labels[].name] | any(. == "waiting-for-reply" or . == "invalid")')
if [[ "$labels" == true ]]; then
  echo true
  exit 0
fi

# The assessment stays on the PR even after a maintainer removes its label.
gh api --paginate "$pr/comments?per_page=100" \
  | jq --arg writer "${PR_TRIAGE_WRITER_LOGIN:?set the login that posts triage assessments}" \
      'any(.[]; (.user.login == "github-actions[bot]" or .user.login == $writer) and
                (.body | test("(?m)^### AI Assessment: (Invalid|Missing Details)\\s*$")))' \
  | jq -s 'any'
