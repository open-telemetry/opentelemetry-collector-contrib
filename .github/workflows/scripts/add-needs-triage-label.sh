#!/usr/bin/env bash
#
# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0
#
# Adds "needs triage" to a newly opened issue that has none of the labels used
# to track triage, which happens when an issue is opened without an issue form
# (e.g. via the CLI or API). Triagers, approvers, maintainers and code owners of
# the issue's components are exempt.

set -euo pipefail

if [[ -z "${ISSUE:-}" || -z "${OPENER:-}" ]]; then
  echo "Missing one of ISSUE or OPENER, please ensure all are set."
  exit 0
fi

BODY="${BODY:-}"
LABELS="${LABELS:-}"
CUR_DIRECTORY=$(dirname "$0")

run() {
  if [[ "${DRY_RUN:-}" == "true" ]]; then
    echo "[dry-run] $*"
  else
    "$@"
  fi
}

PASSING_LABELS=(
  "needs triage"
  "priority:p0"
  "priority:p1"
  "priority:p2"
  "priority:p3"
  "priority:needed"
  "discussion needed"
  "waiting for author"
  "help wanted"
  "good first issue"
)

for LABEL in "${PASSING_LABELS[@]}"; do
  if [[ ",${LABELS}," == *",${LABEL},"* ]]; then
    echo "#${ISSUE} already has \"${LABEL}\", skipping"
    exit 0
  fi
done

TEAMS=(
  "collector-contrib-triagers"
  "collector-contrib-approvers"
  "collector-contrib-maintainers"
)

for TEAM in "${TEAMS[@]}"; do
  if gh api "orgs/open-telemetry/teams/${TEAM}/memberships/${OPENER}" --silent 2>/dev/null; then
    echo "${OPENER} is a member of ${TEAM}, skipping"
    exit 0
  fi
done

# Only trust the issue form's "Component(s)" dropdown, not the free-text title.
# Parsing mirrors ping-codeowners-on-new-issue.sh.
# ponytail: duplicated from limit-open-issues.sh, extract a shared helper once both are merged.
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

echo "Adding \"needs triage\" to #${ISSUE}"
run gh issue edit "${ISSUE}" --add-label "needs triage"
