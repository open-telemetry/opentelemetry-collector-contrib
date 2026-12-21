#!/usr/bin/env bash
#
# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

# Helper files pull in "testing" without being named *_test.go. Match the import
# whether it is grouped, single-line, or aliased.
imports_testing () {
    grep -qE '^[[:space:]]*(import[[:space:]]+)?([A-Za-z0-9_.]+[[:space:]]+)?"testing"$' "$1"
}

# A component "targets" a platform if it ships non-test source constrained to
# that platform. Go expresses this two ways and both must be handled:
#   * implicitly, via the name_GOOS.go filename suffix. A name_GOOS_GOARCH.go
#     file is deliberately NOT matched here: validating GOARCH would mean
#     hardcoding Go's architecture list, and every such file in this repo also
#     carries an explicit //go:build line, so the second loop catches it.
#   * explicitly, via //go:build, where the platform may sit inside a compound
#     expression ("darwin || freebsd") and where negation -- either a bare
#     "!windows" or a negated group "!(windows && arm64)" -- must not count.
# Derived at runtime so the set cannot drift as components are added or removed.
component_targets_platform () {
    local dir="$1" plat="$2" file line expr
    [[ -d "${dir}" ]] || return 1

    while IFS= read -r file; do
        [[ "${file}" == *_test.go ]] && continue
        imports_testing "${file}" && continue
        [[ "$(basename "${file}" .go)" == *_"${plat}" ]] && return 0
    done < <(find "${dir}" -type f -name "*_${plat}.go" 2>/dev/null)

    while IFS= read -r file; do
        [[ "${file}" == *_test.go ]] && continue
        imports_testing "${file}" && continue
        line=$(grep -m1 '^//go:build ' "${file}") || continue
        expr="${line#//go:build }"
        # Nested negations like "!((linux) || windows)" defeat any regex, so
        # treat a negated directive as no evidence: this can miss a label,
        # never invent one.
        case "${expr}" in *'!'*) continue;; esac
        expr=" $(printf '%s' "${expr}" | sed -E 's/[^a-zA-Z0-9_]/ /g') "
        [[ "${expr}" == *" ${plat} "* ]] && return 0
    done < <(grep -rl --include='*.go' "^//go:build .*${plat}" "${dir}" 2>/dev/null)

    return 1
}
