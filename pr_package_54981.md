# Contribution Package for #54981

## Commit Title
`[receiver/loki] Unescape JSON escape sequences in structured metadata values`

## PR Title
`[receiver/loki] Unescape JSON escape sequences in structured metadata values`

## Changed Files
- `receiver/lokireceiver/internal/unmarshal.go` — call `jsonparser.ParseString(val)` for `structuredMetadata` values while keeping `string(key)` (already unescaped by `jsonparser.ObjectEach`).
- `receiver/lokireceiver/internal/unmarshal_test.go` — add `TestUnmarshalHTTPToLogProtoEntry_StructuredMetadata` and `TestUnmarshalHTTPToLogProtoEntry_StructuredMetadata_Invalid`.
- `.chloggen/fix-loki-structured-metadata-unescape.yaml` — add changelog entry (`bug_fix`, `receiver/loki`, `issues: [54981]`).

## PR Template (fill in your own words per `AGENTS.md`)

<!--Ex. Fixing a bug - Describe the bug and how this fixes the issue.
Ex. Adding a feature - Explain what this achieves.-->
#### Description

<!-- Issue number (e.g. #1234) or full URL to issue, if applicable. -->
#### Link to tracking issue
Fixes #54981

<!--Describe what testing was performed and which tests were added.-->
#### Testing

<!--Describe the documentation added.-->
#### Documentation

<!--Authorship attestation. See AGENTS.md for details. AI agents must not check this box on behalf
of the user; the human author must check it themselves before the PR is ready for review.-->
#### Authorship

- [ ] I, a human, wrote this pull request description myself.

<!--Please delete paragraphs that you did not use before submitting.-->
