#!/usr/bin/env bash
set -euo pipefail

if [[ -z "${AID_EVAL_MODELS:-}" ]]; then
  echo "usage: AID_EVAL_MODELS=lane/model[,lane2/model2] [AID_EVAL_SUITE=tool-repair-v1] [AID_SOCKET=/path/to/daemon.sock] $0" >&2
  exit 2
fi

SUITE="${AID_EVAL_SUITE:-tool-repair-v1}"

resolve_path() {
  local rel="$1"
  if [[ -e "$rel" ]]; then
    printf '%s\n' "$rel"
    return 0
  fi
  if [[ -n "${TEST_SRCDIR:-}" ]]; then
    local ws="${TEST_WORKSPACE:-_main}"
    if [[ -e "${TEST_SRCDIR}/${ws}/${rel}" ]]; then
      printf '%s\n' "${TEST_SRCDIR}/${ws}/${rel}"
      return 0
    fi
    if [[ -e "${TEST_SRCDIR}/${rel}" ]]; then
      printf '%s\n' "${TEST_SRCDIR}/${rel}"
      return 0
    fi
  fi
  return 1
}

AIDD_REL="${AIDD_BIN:-backend/cmd/aidd/aidd_/aidd}"
AIDD_EXE="$(resolve_path "$AIDD_REL")" || {
  echo "error: could not locate aidd binary (${AIDD_REL})" >&2
  exit 1
}
SUITE_REL="evals/suites/${SUITE}.yaml"
SUITE_PATH="$(resolve_path "$SUITE_REL")" || {
  echo "error: could not locate eval suite (${SUITE_REL})" >&2
  exit 1
}

args=(
  eval run
  --suite "$SUITE"
  --suite-path "$SUITE_PATH"
  --mode live
  --models "$AID_EVAL_MODELS"
  --json
)
if [[ -n "${AID_SOCKET:-}" ]]; then
  args+=(--socket "$AID_SOCKET")
fi

exec "$AIDD_EXE" "${args[@]}"
