// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package dockerstatsreceiver

import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/docker"

// defaultDockerAPIVersion is the API version served by the mock Docker daemon
// used in tests. It lives in an untagged file because receiver_test.go is
// excluded on Windows while lifecycle_test.go is not.
var defaultDockerAPIVersion = docker.MustNewAPIVersion("1.44")
