// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlquery

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configopaque"
)

func TestBuildDataSourceStringDB2(t *testing.T) {
	base := Config{Driver: DriverDB2, Host: "db2.example", Port: 50000, Database: "SAMPLE"}

	got, err := BuildDataSourceString(base)
	require.NoError(t, err)
	require.Equal(t, "HOSTNAME=db2.example;PORT=50000;DATABASE=SAMPLE;PROTOCOL=TCPIP;", got)

	// Special characters are kept as they are, and parameters have a stable order.
	full := base
	full.Username = "monitor"
	full.Password = configopaque.String("p@ss#w%rd=1")
	full.AdditionalParams = map[string]any{"Security": "SSL", "ConnectTimeout": 10}
	got, err = BuildDataSourceString(full)
	require.NoError(t, err)
	require.Equal(t, "HOSTNAME=db2.example;PORT=50000;DATABASE=SAMPLE;PROTOCOL=TCPIP;"+
		"UID=monitor;PWD=p@ss#w%rd=1;ConnectTimeout=10;Security=SSL;", got)
}

func TestBuildDataSourceStringDB2RejectsSeparator(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"host":        func(c *Config) { c.Host = "h;x" },
		"database":    func(c *Config) { c.Database = "d;x" },
		"username":    func(c *Config) { c.Username = "u;x" },
		"outer space": func(c *Config) { c.Password = " topsecret" },
		"password":    func(c *Config) { c.Password = "topsecret;x" },
		"param value": func(c *Config) { c.AdditionalParams = map[string]any{"Security": "SSL;x"} },
		"param name":  func(c *Config) { c.AdditionalParams = map[string]any{"a=b": "x"} },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{Driver: DriverDB2, Host: "h", Port: 50000, Database: "d", Username: "u", Password: "p"}
			change(&cfg)
			got, err := BuildDataSourceString(cfg)
			require.Error(t, err)
			require.Empty(t, got)
			require.NotContains(t, err.Error(), "topsecret")
		})
	}
}

func TestWithDB2Timeouts(t *testing.T) {
	for _, tt := range []struct {
		name, dsn, want string
		timeout         time.Duration
	}{
		{"defaults", "DATABASE=d", "DATABASE=d;QueryTimeout=60;ReceiveTimeout=90;", 0},
		{"receiver timeout, rounded up", "DATABASE=d;", "DATABASE=d;QueryTimeout=2;ReceiveTimeout=32;", 1500 * time.Millisecond},
		{"explicit values win", "querytimeout=300; CONNECTTIMEOUT = 5;", "querytimeout=300; CONNECTTIMEOUT = 5;ReceiveTimeout=330;", time.Second},
		{"explicitly unlimited", "QueryTimeout=0;", "QueryTimeout=0;", time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, WithDB2Timeouts(tt.dsn, tt.timeout))
		})
	}
}

func TestDB2QueryTimeout(t *testing.T) {
	require.Equal(t, 7*time.Second, DB2QueryTimeout("DATABASE=d; querytimeout = 7;"))
	for _, dsn := range []string{"", "DATABASE=d;", "QueryTimeout=0;", "QueryTimeout=x;", "QueryTimeout=-1;"} {
		require.Zero(t, DB2QueryTimeout(dsn), dsn)
	}
}
