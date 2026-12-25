// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package signingprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/signingprocessor"

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"go.uber.org/zap"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

func getK8sClient() (kubernetes.Interface, error) {
	var config *rest.Config
	var err error

	kubeconfig := os.Getenv("KUBECONFIG")
	if kubeconfig == "" {
		home := os.Getenv("HOME")
		if home == "" {
			home = os.Getenv("USERPROFILE")
		}
		if home != "" {
			kubeconfig = filepath.Join(home, ".kube", "config")
		}
	}

	if kubeconfig != "" {
		if _, statErr := os.Stat(kubeconfig); statErr == nil {
			config, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
			if err != nil {
				return nil, fmt.Errorf("failed to build config from kubeconfig: %w", err)
			}
		}
	}

	if config == nil {
		config, err = rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("failed to get in-cluster config (trying to use service account token): %w", err)
		}
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	return clientset, nil
}

// isTransientK8sError reports whether reading a Secret may succeed on a later
// attempt. A Secret that does not exist yet is transient because it is often
// created by another workload (for example cert-manager) shortly after the
// collector starts. Authorization and validation failures are permanent.
func isTransientK8sError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if apierrors.IsNotFound(err) ||
		apierrors.IsTimeout(err) ||
		apierrors.IsServerTimeout(err) ||
		apierrors.IsTooManyRequests(err) ||
		apierrors.IsServiceUnavailable(err) ||
		apierrors.IsInternalError(err) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func logK8sTransientError(logger *zap.Logger, err error, secretRef, namespace, secretName string) {
	if apierrors.IsNotFound(err) {
		logger.Warn("Secret not found; will retry in case it is created later. If this persists, check the secret name and namespace in key_source.k8s_secret",
			zap.String("secret", secretRef),
			zap.String("namespace", namespace),
			zap.String("name", secretName),
			zap.Error(err),
		)
		return
	}
	logger.Warn("Transient error reading secret",
		zap.String("secret", secretRef),
		zap.Error(err),
	)
}

// fetchSecretDataWithClient reads one key of a Kubernetes Secret in a single
// attempt. Transient API failures are marked so that loadWithRetry can retry them.
func fetchSecretDataWithClient(ctx context.Context, client kubernetes.Interface, secretName, namespace, key string, logger *zap.Logger) ([]byte, error) {
	secretRef := fmt.Sprintf("%s/%s", namespace, secretName)
	if logger != nil {
		logger.Info("Fetching secret data",
			zap.String("secret", secretRef),
			zap.String("key", key),
		)
	}

	secret, err := client.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		getErr := fmt.Errorf("failed to get secret %s: %w", secretRef, err)
		if isTransientK8sError(err) {
			if logger != nil {
				logK8sTransientError(logger, err, secretRef, namespace, secretName)
			}
			return nil, markTransient(getErr)
		}
		if logger != nil {
			logger.Error("Failed to get secret",
				zap.Error(err),
				zap.String("secret", secretRef),
			)
		}
		return nil, getErr
	}

	data, exists := secret.Data[key]
	if !exists {
		availableKeys := make([]string, 0, len(secret.Data))
		for k := range secret.Data {
			availableKeys = append(availableKeys, k)
		}
		keyErr := fmt.Errorf("key %s not found in secret %s (available keys: %v)", key, secretRef, availableKeys)
		if logger != nil {
			logger.Error("Key not found in secret",
				zap.String("key", key),
				zap.String("secret", secretRef),
				zap.Strings("available_keys", availableKeys),
			)
		}
		return nil, keyErr
	}
	if logger != nil {
		logger.Info("Successfully fetched secret data",
			zap.String("secret", secretRef),
			zap.String("key", key),
			zap.Int("data_length", len(data)),
		)
	}
	return data, nil
}
