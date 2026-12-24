// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal"

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig/k8sconfigtypes"
)

// ErrNotInKubernetes reports that the Kubernetes API is not available.
var ErrNotInKubernetes = errors.New("not running in Kubernetes")

// ServiceAccountTokenPath is where Kubernetes mounts the service account token that
// auth_type serviceAccount authenticates with, see
// https://kubernetes.io/docs/tasks/run-application/access-api-from-pod/.
var ServiceAccountTokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token" //#nosec G101 -- a file path, not a credential

// CheckInCluster returns ErrNotInKubernetes when apiConf can only reach the API
// server from inside a pod and the in-cluster service environment or token is missing.
func CheckInCluster(apiConf k8sconfigtypes.APIConfig) error {
	// Only auth_type kubeConfig can reach a cluster from outside.
	if apiConf.AuthType == k8sconfigtypes.AuthTypeKubeConfig {
		return nil
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") == "" || os.Getenv("KUBERNETES_SERVICE_PORT") == "" {
		return fmt.Errorf("%w: KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT are not set", ErrNotInKubernetes)
	}
	if apiConf.AuthType == k8sconfigtypes.AuthTypeServiceAccount {
		if _, err := os.Stat(ServiceAccountTokenPath); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: no service account token mounted: %w", ErrNotInKubernetes, err)
		}
	}
	return nil
}
