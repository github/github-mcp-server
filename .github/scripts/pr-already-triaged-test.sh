#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"
export GH_REPO=fixture/fixture PR_TRIAGE_WRITER_LOGIN='triage-app[bot]'

gh() {
  if [[ $2 == --paginate ]]; then
    printf '[]\n'
    jq -nc --arg author "$author" --arg body "$body" '[{user:{login:$author}, body:$body}]'
  else
    echo false
  fi
}
export -f gh

check() {
  export author="$1" body="$2"
  local actual
  actual=$(bash pr-already-triaged.sh 1)
  if [[ $actual != "$3" ]]; then
    printf 'author=%s body=%s: expected %s, got %s\n' "$author" "$body" "$3" "$actual" >&2
    exit 1
  fi
}

check 'triage-app[bot]' '### AI Assessment: Missing Details' true
check 'github-actions[bot]' '### AI Assessment: Invalid' true
check contributor '### AI Assessment: Missing Details' false
check 'triage-app[bot]' 'Unrelated comment' false
