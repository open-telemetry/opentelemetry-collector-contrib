// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package finder // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/matcher/internal/finder"

import (
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/metadata"
)

func getDefaultDoublestarOptions() []doublestar.GlobOption {
	// On Windows, filepaths are case-insensitive by default. As a result,
	// we want our globs to be case-insensitive.

	// This is currently guarded by a featuregate, which will eventually become
	// the default.
	options := []doublestar.GlobOption{}
	if metadata.FilelogWindowsCaseInsensitiveFeatureGate.IsEnabled() {
		options = append(options, doublestar.WithCaseInsensitive())
	}
	return options
}

func pathExcluded(excludes []string, path string) bool {
	// To allow case-insensitive matching, the path and exclude
	// are unified to lowercase before matching.

	if metadata.FilelogWindowsCaseInsensitiveFeatureGate.IsEnabled() {
		lowerPath := strings.ToLower(path)
		for _, exclude := range excludes {
			lowerExclude := strings.ToLower(exclude)
			if itMatches, _ := doublestar.PathMatch(lowerExclude, lowerPath); itMatches {
				return true
			}
		}
		return false
	}

	for _, exclude := range excludes {
		if itMatches, _ := doublestar.PathMatch(exclude, path); itMatches {
			return true
		}
	}
	return false
}

func isPathSeparator(c byte) bool {
	return c == '\\' || c == '/'
}

// fixUNCPath corrects UNC path corruption that occurs when doublestar's path.Join
// collapses leading separators. Windows accepts UNC prefixes written with any
// combination of '/' and '\' (e.g. //server/share, \/server/share, /\server/share),
// but doublestar may return matches with a single leading separator. If the pattern
// starts with two separators, restore the '\\' UNC prefix on the match.
func fixUNCPath(pattern, match string) string {
	// Check if pattern is a UNC path (starts with two separators of either kind)
	if len(pattern) < 2 || !isPathSeparator(pattern[0]) || !isPathSeparator(pattern[1]) {
		return match
	}
	// Match already has the UNC prefix
	if len(match) >= 2 && match[0] == '\\' && match[1] == '\\' {
		return match
	}
	// Match lost a leading separator; restore the UNC prefix
	if len(match) >= 1 && isPathSeparator(match[0]) {
		return `\\` + strings.TrimLeft(match, `/\`)
	}
	return match
}
