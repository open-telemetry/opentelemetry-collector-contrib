// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package maxmind

import (
	"cmp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
)

func TestDownloadConfigValidate(t *testing.T) {
	t.Parallel()
	resolverID := component.MustNewID("resolver")

	testCases := []struct {
		name    string
		cfg     DownloadConfig
		wantErr string
	}{
		{
			name: "url",
			cfg:  DownloadConfig{URL: "https://user:secret@example.com/db.tar.gz", OnStartupError: StartupErrorModeSkip},
		},
		{
			name: "url with url_resolver",
			cfg:  DownloadConfig{URL: "https://example.com/db.tar.gz", URLResolver: &resolverID, OnStartupError: StartupErrorModeFail},
		},
		{
			name:    "missing url",
			cfg:     DownloadConfig{OnStartupError: StartupErrorModeSkip},
			wantErr: "url must be set",
		},
		{
			name:    "missing url with url_resolver",
			cfg:     DownloadConfig{URLResolver: &resolverID, OnStartupError: StartupErrorModeSkip},
			wantErr: "url must be set",
		},
		{
			name:    "relative url",
			cfg:     DownloadConfig{URL: "db.tar.gz", OnStartupError: StartupErrorModeSkip},
			wantErr: "url must be an absolute URL",
		},
		{
			name:    "invalid url does not leak credentials",
			cfg:     DownloadConfig{URL: "https://user:secret@[::1", OnStartupError: StartupErrorModeSkip},
			wantErr: "url must be an absolute URL",
		},
		{
			name:    "invalid client_timeout",
			cfg:     DownloadConfig{URL: "https://example.com/db.tar.gz", OnStartupError: StartupErrorModeSkip, ClientTimeout: -1},
			wantErr: "client_timeout must be positive",
		},
		{
			name:    "invalid max_size",
			cfg:     DownloadConfig{URL: "https://example.com/db.tar.gz", OnStartupError: StartupErrorModeSkip, MaxSize: -1},
			wantErr: "max_size must be positive",
		},
		{
			name:    "invalid on_startup_error",
			cfg:     DownloadConfig{URL: "https://example.com/db.tar.gz", OnStartupError: "retry"},
			wantErr: `on_startup_error must be "skip" or "fail", got "retry"`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Zero values take the defaults, so each case sets only what it tests.
			cfg := tc.cfg
			cfg.ClientTimeout = cmp.Or(cfg.ClientTimeout, defaultClientTimeout)
			cfg.MaxSize = cmp.Or(cfg.MaxSize, defaultMaxDownloadSize)
			err := cfg.Validate()
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.wantErr)
			assert.NotContains(t, err.Error(), "secret")
		})
	}
}
