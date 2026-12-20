#!/usr/bin/env bash
# Runs one cocon command for the GitHub Action (action.yml): builds the
# arguments from the INPUT_* variables, prints the output, adds it to the job
# summary and sets the step outputs changes and exit-code.
#
#   COCON_BIN      the cocon binary
#   COCON_URL      server URL (test, plan, deploy)
#   COCON_TOKEN    personal API token (test, plan, deploy)
#   INPUT_COMMAND  validate, test, plan or deploy
#   INPUT_DIR      repository directory (default .)
#   INPUT_PROJECT, INPUT_PUBLISH (true/false), INPUT_MESSAGE, INPUT_ARGS
set -euo pipefail

bin="${COCON_BIN:-cocon}"
cmd="${INPUT_COMMAND:-}"
dir="${INPUT_DIR:-.}"
out_file="${GITHUB_OUTPUT:-/dev/null}"
summary="${GITHUB_STEP_SUMMARY:-/dev/null}"

case "$cmd" in
  validate | test | plan | deploy) ;;
  *) echo "::error::command must be validate, test, plan or deploy, not '$cmd'"; exit 1 ;;
esac
if [ "$cmd" != validate ] && { [ -z "${COCON_URL:-}" ] || [ -z "${COCON_TOKEN:-}" ]; }; then
  echo "::error::the url and token inputs are required for $cmd"
  exit 1
fi

args=("$cmd" "$dir")
if [ "$cmd" != validate ] && [ -n "${INPUT_PROJECT:-}" ]; then
  args+=(--project "$INPUT_PROJECT")
fi
case "$cmd" in
  plan)
    args+=(--detailed-exitcode)
    [ "${INPUT_PUBLISH:-false}" = true ] && args+=(--publish)
    ;;
  deploy)
    [ "${INPUT_PUBLISH:-false}" = true ] && args+=(--publish)
    msg="${INPUT_MESSAGE:-}"
    if [ -z "$msg" ] && [ -n "${GITHUB_REPOSITORY:-}" ]; then
      msg="${GITHUB_REPOSITORY}@${GITHUB_SHA:0:7} (${GITHUB_WORKFLOW:-workflow} run ${GITHUB_RUN_ID:-?})"
    fi
    [ -n "$msg" ] && args+=(-m "$msg")
    ;;
esac
if [ -n "${INPUT_ARGS:-}" ]; then
  read -r -a extra <<<"$INPUT_ARGS"
  args+=("${extra[@]}")
fi

printf '+ cocon'; printf ' %q' "${args[@]}"; echo
set +e
output=$("$bin" "${args[@]}" 2>&1)
code=$?
set -e
printf '%s\n' "$output"

changes=false
if [ "$cmd" = plan ]; then
  # --detailed-exitcode: 2 means changes are pending, which is not a failure.
  if [ "$code" = 2 ]; then
    changes=true
    code=0
  fi
fi
if [ "$cmd" = deploy ] && [ "$code" = 3 ]; then
  echo "::error::the deploy waits for an approval (agent token under an approval policy); use a personal token for CI"
fi

{
  echo "### cocon $cmd ${dir}"
  echo '```'
  printf '%s\n' "$output"
  echo '```'
} >>"$summary"
{
  echo "changes=$changes"
  echo "exit-code=$code"
} >>"$out_file"
exit "$code"
