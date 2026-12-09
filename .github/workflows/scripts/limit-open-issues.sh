#!/usr/bin/env bash
#
# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0
#
# Warns, or closes, a newly opened issue when its author opened too many
# issues in the last WINDOW_HOURS. Triagers, approvers, maintainers and code owners of the issue's
# components are exempt.

set -euo pipefail

if [[ -z "${ISSUE:-}" || -z "${OPENER:-}" || -z "${WARN_THRESHOLD:-}" || -z "${CLOSE_THRESHOLD:-}" || -z "${WINDOW_HOURS:-}" ]]; then
  echo "Missing one of ISSUE, OPENER, WARN_THRESHOLD, CLOSE_THRESHOLD or WINDOW_HOURS, please ensure all are set."
  exit 0
fi

BODY="${BODY:-}"
CUR_DIRECTORY=$(dirname "$0")

run() {
  if [[ "${DRY_RUN:-}" == "true" ]]; then
    echo "[dry-run] $*"
  else
    "$@"
  fi
}

# Any state, so issues already closed by triagers still count during a burst.
COUNT=$(gh issue list --author "${OPENER}" --state all --limit 200 --json createdAt \
  --jq "[.[] | select((.createdAt | fromdateiso8601) > (now - ${WINDOW_HOURS} * 3600))] | length")
echo "${OPENER} opened ${COUNT} issues in the last ${WINDOW_HOURS}h"

if (( COUNT <= WARN_THRESHOLD )); then
  exit 0
fi

for TEAM in collector-contrib-triagers collector-contrib-approvers collector-contrib-maintainers; do
  if gh api "orgs/open-telemetry/teams/${TEAM}/memberships/${OPENER}" --silent 2>/dev/null; then
    echo "${OPENER} is a member of ${TEAM}, skipping"
    exit 0
  fi
done

# Only trust the issue form's "Component(s)" dropdown, not the free-text title.
# Parsing mirrors ping-codeowners-on-new-issue.sh.
COMPONENTS_SECTION_START=$( (echo "${BODY}" | grep -n -m 1 '### Component(s)' | awk '{ print $1 }' | grep -oE '[0-9]+') || echo '-1' )
COMPONENTS=""
if [[ "${COMPONENTS_SECTION_START}" != '-1' ]]; then
  COMPONENTS=$(echo "${BODY}" | sed -n $((COMPONENTS_SECTION_START+2))p)
  COMPONENTS="${COMPONENTS//,/}"
fi

for COMPONENT in ${COMPONENTS}; do
  OWNERS=$(COMPONENT="${COMPONENT}" "${CUR_DIRECTORY}/get-codeowners.sh" || true)
  # Exact, case-insensitive login match (grep -w would treat "-" as a boundary).
  if [[ " ${OWNERS,,} " == *" @${OPENER,,} "* ]]; then
    echo "${OPENER} is a code owner of ${COMPONENT}, skipping"
    exit 0
  fi
done

CONTACT='If you believe this is a mistake, please ping `@open-telemetry/collector-contrib-triagers`.'

if (( COUNT > CLOSE_THRESHOLD )); then
  echo "Closing #${ISSUE}: ${COUNT} > ${CLOSE_THRESHOLD}"
  run gh issue close "${ISSUE}" --reason "not planned" --comment \
"@${OPENER} you opened ${COUNT} issues in this repository in the last ${WINDOW_HOURS} hours, above the limit of ${CLOSE_THRESHOLD}, so this issue has been closed automatically. Please wait for your existing issues to be triaged, or consolidate related reports into a single issue, before opening new ones. ${CONTACT}"
else
  echo "Warning on #${ISSUE}: ${COUNT} > ${WARN_THRESHOLD}"
  run gh issue comment "${ISSUE}" --body \
"@${OPENER} you opened ${COUNT} issues in this repository in the last ${WINDOW_HOURS} hours. To keep triage manageable, please consolidate related reports and wait for existing issues to be triaged before opening new ones. New issues will be closed automatically once you open more than ${CLOSE_THRESHOLD} issues within ${WINDOW_HOURS} hours. ${CONTACT}"
fi
