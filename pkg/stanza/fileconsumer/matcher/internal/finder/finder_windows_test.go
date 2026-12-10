// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package finder

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFixUNCPath(t *testing.T) {
	tests := []struct {
		name     string
		pattern  string
		match    string
		expected string
	}{
		{
			name:     "UNC pattern with corrupted match",
			pattern:  `\\server\share\*.log`,
			match:    `\server\share\file.log`,
			expected: `\\server\share\file.log`,
		},
		{
			name:     "UNC pattern with corrupted match (FQDN)",
			pattern:  `\\cloud.local\Logs\*.txt`,
			match:    `\cloud.local\Logs\file.txt`,
			expected: `\\cloud.local\Logs\file.txt`,
		},
		{
			name:     "UNC pattern with uncorrupted match",
			pattern:  `\\server\share\*.log`,
			match:    `\\server\share\file.log`,
			expected: `\\server\share\file.log`,
		},
		{
			name:     "Forward-slash UNC pattern with collapsed match",
			pattern:  `//server/share/*.log`,
			match:    `\server\share\file.log`,
			expected: `\\server\share\file.log`,
		},
		{
			name:     "Mixed-slash UNC pattern (backslash-forward)",
			pattern:  `\/server/share/*.log`,
			match:    `\server\share\file.log`,
			expected: `\\server\share\file.log`,
		},
		{
			name:     "Mixed-slash UNC pattern (forward-backslash)",
			pattern:  `/\server/share/*.log`,
			match:    `\server\share\file.log`,
			expected: `\\server\share\file.log`,
		},
		{
			name:     "Single leading separator pattern is not UNC",
			pattern:  `/server/share/*.log`,
			match:    `\server\share\file.log`,
			expected: `\server\share\file.log`,
		},
		{
			name:     "Rooted local path pattern is not UNC",
			pattern:  `\Logs\App\*.log`,
			match:    `\Logs\App\file.log`,
			expected: `\Logs\App\file.log`,
		},
		{
			name:     "Non-UNC pattern with local path",
			pattern:  `C:\Users\*.txt`,
			match:    `C:\Users\file.txt`,
			expected: `C:\Users\file.txt`,
		},
		{
			name:     "Local pattern with single backslash match",
			pattern:  `C:\Logs\*.log`,
			match:    `C:\Logs\file.log`,
			expected: `C:\Logs\file.log`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := fixUNCPath(tt.pattern, tt.match)
			require.Equal(t, tt.expected, result)
		})
	}
}

// TestFindFilesUNCPattern exercises the real doublestar.FilepathGlob call
// path through FindFiles against a reachable SMB share. It skips when no
// share is reachable (for example, on machines without admin shares or SMB
// access), since CI cannot assume one exists.
func TestFindFilesUNCPattern(t *testing.T) {
	// Probe a well-known admin share; most Windows machines expose C$ to
	// administrators, but access depends on the host configuration.
	if _, err := os.Stat(`\\localhost\C$`); err != nil {
		t.Skipf("no reachable SMB share for UNC glob test: %v", err)
	}

	fileName := "unc-fixture.log"
	tmpFile := filepath.Join(t.TempDir(), fileName)
	require.NoError(t, os.WriteFile(tmpFile, []byte("x"), 0o600))

	// Translate C:\dir\file.log into the equivalent //localhost/C$/dir/file.log
	// UNC path using forward slashes, which Windows and doublestar accept.
	vol := filepath.VolumeName(tmpFile) // e.g. "C:"
	rel := strings.TrimPrefix(tmpFile, vol+string(filepath.Separator))
	uncPath := `\\localhost\` + vol[:1] + `$\` + rel

	// Keep the forward slashes: filepath.Dir would clean the pattern back to a
	// \\localhost\... prefix, which the pre-fix byte check already recognizes,
	// so the test would pass without exercising the forward-slash bug.
	pattern := strings.TrimSuffix(strings.ReplaceAll(uncPath, `\`, "/"), "/"+fileName) + "/*.log"
	require.True(t, strings.HasPrefix(pattern, "//localhost/"),
		"pattern must keep its forward-slash UNC prefix, got %q", pattern)

	matches, err := FindFiles([]string{pattern}, nil)
	require.NoError(t, err)
	require.Len(t, matches, 1)

	// The returned match must be a valid, openable UNC path: doublestar
	// collapses the leading separators and fixUNCPath must restore them.
	require.Equal(t, uncPath, matches[0])
	f, err := os.Open(matches[0])
	require.NoError(t, err)
	require.NoError(t, f.Close())
}
