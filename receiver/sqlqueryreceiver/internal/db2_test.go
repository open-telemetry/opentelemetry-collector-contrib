// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build ((linux || darwin) && (amd64 || arm64)) || (windows && amd64)

package internal

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

func TestOpenDB2WithoutLibrary(t *testing.T) {
	t.Setenv("IBM_DB_HOME", t.TempDir())

	db, err := Open(sqlquery.DriverDB2, "HOSTNAME=127.0.0.1;PORT=1;DATABASE=X;PROTOCOL=TCPIP;UID=u;PWD=topsecret;")
	require.NoError(t, err, "opening must not need the Db2 CLI library")
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	err = db.PingContext(t.Context())
	require.ErrorContains(t, err, "IBM_DB_HOME")
	require.NotContains(t, err.Error(), "topsecret")
}

func TestOpenDB2EnvDefaults(t *testing.T) {
	open := func() {
		db, err := Open(sqlquery.DriverDB2, "DATABASE=X;")
		require.NoError(t, err)
		require.NoError(t, db.Close())
	}

	for name, value := range map[string]string{"IBM_DB_AUTO_DOWNLOAD": "0", "DB2CODEPAGE": "1208"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "1")
			open()
			require.Equal(t, "1", os.Getenv(name), "an explicit choice must be kept")

			// t.Setenv above restores the original value when the test ends.
			require.NoError(t, os.Unsetenv(name))
			open()
			require.Equal(t, value, os.Getenv(name))
		})
	}
}
