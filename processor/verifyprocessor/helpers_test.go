// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package verifyprocessor

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap"
)

func TestConfigValidate(t *testing.T) {
	t.Run("defaults filled", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}}}
		require.NoError(t, cfg.Validate())
		assert.Equal(t, modeSync, cfg.Mode)
		assert.Equal(t, failureModeStrict, cfg.FailureMode)
		assert.Equal(t, defaultProfile, cfg.VerificationProfile)
	})

	t.Run("invalid mode", func(t *testing.T) {
		cfg := &Config{Mode: "async", KeySource: KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}}}
		assert.ErrorIs(t, cfg.Validate(), errInvalidMode)
	})

	t.Run("invalid failure mode", func(t *testing.T) {
		cfg := &Config{FailureMode: "ignore", KeySource: KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}}}
		assert.ErrorIs(t, cfg.Validate(), errInvalidFailureMode)
	})

	t.Run("unknown key source", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: "vault"}}
		assert.ErrorIs(t, cfg.Validate(), errInvalidKeySourceType)
	})

	t.Run("env missing block", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: keySourceEnv}}
		assert.ErrorIs(t, cfg.Validate(), errMissingKeySourceConfig)
	})

	t.Run("file missing block", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: keySourceFile}}
		assert.ErrorIs(t, cfg.Validate(), errMissingKeySourceConfig)
	})

	t.Run("k8s missing block", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: keySourceK8sSecret}}
		assert.ErrorIs(t, cfg.Validate(), errMissingKeySourceConfig)
	})

	t.Run("k8s missing name", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: keySourceK8sSecret, K8sSecret: &K8sSecretConfig{SecretConfig: SecretConfig{HMACKey: "k"}}}}
		require.Error(t, cfg.Validate())
	})

	t.Run("k8s default namespace", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: keySourceK8sSecret, K8sSecret: &K8sSecretConfig{Name: "sec", SecretConfig: SecretConfig{HMACKey: "k"}}}}
		require.NoError(t, cfg.Validate())
		assert.Equal(t, "default", cfg.KeySource.K8sSecret.Namespace)
	})

	t.Run("bao missing block", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: keySourceBao}}
		assert.ErrorIs(t, cfg.Validate(), errMissingKeySourceConfig)
	})

	t.Run("bao missing secret path", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: keySourceBao, Bao: &BaoKeyConfig{SecretConfig: SecretConfig{HMACKey: "k"}}}}
		require.Error(t, cfg.Validate())
	})

	t.Run("bao default mount", func(t *testing.T) {
		cfg := &Config{KeySource: KeySourceConfig{Type: keySourceBao, Bao: &BaoKeyConfig{SecretPath: "verify", SecretConfig: SecretConfig{HMACKey: "k"}}}}
		require.NoError(t, cfg.Validate())
		assert.Equal(t, defaultBaoMountPath, cfg.KeySource.Bao.MountPath)
	})

	t.Run("dead letter needs storage", func(t *testing.T) {
		cfg := &Config{
			KeySource:  KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}},
			DeadLetter: DeadLetterConfig{Enabled: true},
		}
		assert.ErrorIs(t, cfg.Validate(), errDeadLetterNeedsStorage)
	})

	t.Run("dead letter defaults and modes", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.KeySource = KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}}
		cfg.DeadLetter.Enabled = true
		cfg.DeadLetter.StorageID = new(component.MustNewID("file"))
		cfg.DeadLetter.FailureModes = []string{failureModeStrict, failureModeDrop}
		require.NoError(t, cfg.Validate())
		assert.Equal(t, defaultDeadLetterKeyPrefix, cfg.DeadLetter.KeyPrefix)
		assert.Equal(t, defaultMaxEntrySizeBytes, cfg.DeadLetter.MaxEntrySizeBytes)
	})

	t.Run("dead letter zero size rejected", func(t *testing.T) {
		cfg := &Config{
			KeySource: KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}},
			DeadLetter: DeadLetterConfig{
				Enabled:   true,
				StorageID: new(component.MustNewID("file")),
			},
		}
		assert.ErrorIs(t, cfg.Validate(), errInvalidDeadLetterSize)
	})

	t.Run("dead letter invalid size", func(t *testing.T) {
		cfg := &Config{
			KeySource: KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}},
			DeadLetter: DeadLetterConfig{
				Enabled:           true,
				StorageID:         new(component.MustNewID("file")),
				MaxEntrySizeBytes: -1,
			},
		}
		assert.ErrorIs(t, cfg.Validate(), errInvalidDeadLetterSize)
	})

	t.Run("dead letter size below minimum", func(t *testing.T) {
		cfg := &Config{
			KeySource: KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}},
			DeadLetter: DeadLetterConfig{
				Enabled:           true,
				StorageID:         new(component.MustNewID("file")),
				MaxEntrySizeBytes: minEntrySizeBytes - 1,
			},
		}
		assert.ErrorIs(t, cfg.Validate(), errInvalidDeadLetterSize)
	})

	t.Run("dead letter unknown reason", func(t *testing.T) {
		cfg := &Config{
			KeySource: KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}},
			DeadLetter: DeadLetterConfig{
				Enabled:           true,
				StorageID:         new(component.MustNewID("file")),
				MaxEntrySizeBytes: defaultMaxEntrySizeBytes,
				Reasons:           []string{"nope"},
			},
		}
		assert.ErrorIs(t, cfg.Validate(), errInvalidDeadLetterReason)
	})

	t.Run("dead letter storage options accepted", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.KeySource = KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}}
		cfg.DeadLetter.Enabled = true
		cfg.DeadLetter.StorageID = new(component.MustNewID("file"))
		cfg.DeadLetter.TTL = time.Hour
		cfg.DeadLetter.DeduplicateByRecordID = true
		cfg.DeadLetter.MaintainIndex = true
		cfg.DeadLetter.PartitionByStream = true
		require.NoError(t, cfg.Validate())
	})

	t.Run("dead letter ttl boundaries", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.KeySource = KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}}
		cfg.DeadLetter.Enabled = true
		cfg.DeadLetter.StorageID = new(component.MustNewID("file"))

		for _, ttl := range []time.Duration{0, minDeadLetterTTL, 24 * time.Hour} {
			cfg.DeadLetter.TTL = ttl
			require.NoError(t, cfg.Validate(), ttl.String())
		}
		for _, ttl := range []time.Duration{-time.Second, time.Nanosecond, minDeadLetterTTL - 1} {
			cfg.DeadLetter.TTL = ttl
			assert.ErrorIs(t, cfg.Validate(), errInvalidDeadLetterTTL, ttl.String())
		}
	})

	t.Run("dead letter options ignored when disabled", func(t *testing.T) {
		cfg := &Config{
			KeySource:  KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}},
			DeadLetter: DeadLetterConfig{TTL: time.Second, PartitionByStream: true},
		}
		require.NoError(t, cfg.Validate())
	})

	t.Run("dead letter invalid mode", func(t *testing.T) {
		cfg := &Config{
			KeySource: KeySourceConfig{Type: keySourceEnv, Env: &EnvKeyConfig{HMACKey: "k"}},
			DeadLetter: DeadLetterConfig{
				Enabled:           true,
				StorageID:         new(component.MustNewID("file")),
				MaxEntrySizeBytes: defaultMaxEntrySizeBytes,
				FailureModes:      []string{"pass"},
			},
		}
		assert.ErrorIs(t, cfg.Validate(), errInvalidDeadLetterMode)
	})
}

func TestDeadLetterConfigFromYAML(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	sub, err := cm.Sub("verify/dead_letter")
	require.NoError(t, err)
	cfg := createDefaultConfig().(*Config)
	require.NoError(t, sub.Unmarshal(cfg))
	require.NoError(t, cfg.Validate())

	require.NotNil(t, cfg.DeadLetter.StorageID)
	assert.Equal(t, component.MustNewID("file_storage"), *cfg.DeadLetter.StorageID)
	assert.Equal(t, "audit_verify_dlq/", cfg.DeadLetter.KeyPrefix)
	assert.Equal(t, 1048576, cfg.DeadLetter.MaxEntrySizeBytes)
	assert.Equal(t, []string{reasonIntegrityMismatch, reasonMissingIntegrityValue}, cfg.DeadLetter.Reasons)
	require.NotNil(t, cfg.DeadLetter.FailOnStorageError)
	assert.True(t, *cfg.DeadLetter.FailOnStorageError)
	assert.Equal(t, failureModeMark, cfg.FailureMode)
	assert.False(t, cfg.DeadLetter.PartitionByStream)
	assert.False(t, cfg.DeadLetter.DeduplicateByRecordID)
	assert.False(t, cfg.DeadLetter.MaintainIndex)
	assert.Zero(t, cfg.DeadLetter.TTL)
}

func TestDeadLetterStorageOptionsFromYAML(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	sub, err := cm.Sub("verify/dead_letter_storage_options")
	require.NoError(t, err)
	cfg := createDefaultConfig().(*Config)
	require.NoError(t, sub.Unmarshal(cfg))
	require.NoError(t, cfg.Validate())

	assert.True(t, cfg.DeadLetter.PartitionByStream)
	assert.True(t, cfg.DeadLetter.DeduplicateByRecordID)
	assert.True(t, cfg.DeadLetter.MaintainIndex)
	assert.Equal(t, 72*time.Hour, cfg.DeadLetter.TTL)
}

func TestDeadLetterInvalidTTLFromYAML(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config_invalid.yaml"))
	require.NoError(t, err)
	sub, err := cm.Sub("verify/bad_dead_letter_ttl")
	require.NoError(t, err)
	cfg := createDefaultConfig().(*Config)
	require.NoError(t, sub.Unmarshal(cfg))
	assert.ErrorIs(t, cfg.Validate(), errInvalidDeadLetterTTL)
}

func TestFactoryAndProviderErrors(t *testing.T) {
	factory := NewFactory()
	settings := processortest.NewNopSettings(typ)

	_, err := factory.CreateLogs(t.Context(), settings, "not-config", consumertest.NewNop())
	require.Error(t, err)

	cfg := factory.CreateDefaultConfig().(*Config)
	_, err = factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
	require.Error(t, err)

	_, err = newKeyMaterialProvider(t.Context(), &Config{KeySource: KeySourceConfig{Type: "unknown"}}, zap.NewNop())
	require.Error(t, err)

	_, err = newInlineKeyMaterialProvider(&EnvKeyConfig{})
	require.Error(t, err)

	_, err = newInlineKeyMaterialProvider(&EnvKeyConfig{Certificate: "not-pem"})
	require.Error(t, err)

	_, err = newFileKeyMaterialProvider(&FileKeyConfig{HMACKey: filepath.Join(t.TempDir(), "missing.key")})
	require.Error(t, err)

	cfg = factory.CreateDefaultConfig().(*Config)
	cfg.KeySource = KeySourceConfig{Type: keySourceFile, File: &FileKeyConfig{HMACKey: "testdata/dev_hmac_key.txt"}}
	cfg.DeadLetter.Enabled = true
	cfg.DeadLetter.StorageID = new(component.MustNewID("file"))
	proc, err := factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.Error(t, proc.Start(t.Context(), nil))
	require.NoError(t, proc.Shutdown(t.Context()))
}

func TestCertificateHelpers(t *testing.T) {
	assert.Nil(t, decodeIfBase64(nil))
	assert.Equal(t, []byte("plain"), decodeIfBase64([]byte("plain")))

	_, _, certPEM := newTestRSA(t)
	encoded := []byte(base64.StdEncoding.EncodeToString(certPEM))
	decoded := decodeIfBase64(encoded)
	assert.Contains(t, string(decoded), "-----BEGIN")

	encodedNotPEM := []byte(base64.StdEncoding.EncodeToString([]byte("hello")))
	assert.Equal(t, encodedNotPEM, decodeIfBase64(encodedNotPEM))

	_, err := parseCertificatePEM(nil)
	require.Error(t, err)
	_, err = parseCertificatePEM([]byte("no pem here"))
	require.Error(t, err)
	_, err = parseCertificatePEM([]byte("-----BEGIN CERTIFICATE-----\nnot-a-cert\n-----END CERTIFICATE-----"))
	require.Error(t, err)

	assert.False(t, certificateRefMatches(nil, "x"))
	err = certificateMatchesAlgorithm(nil, algorithmRS256)
	require.Error(t, err)

	_, cert, _ := newTestRSA(t)
	full := base64.StdEncoding.EncodeToString(cert.Raw)
	assert.True(t, certificateRefMatches(cert, full))
	// TrimSpace: a ref with surrounding whitespace (e.g. from an env var) must still match.
	assert.True(t, certificateRefMatches(cert, "  "+full+"\n"))
	assert.True(t, certificateRefMatches(cert, "\t"+fingerprint(cert)+" "))
}

func TestResourceKeyMaterialAndErrorFormatting(t *testing.T) {
	p := newVerifyProc(t, &Config{FailureMode: failureModeMark, VerificationProfile: "default"}, &staticProvider{})
	ld := makeLogs("a", nil, algorithmHMACSHA256, "", "YWJjZA==")
	require.NoError(t, p.ConsumeLogs(t.Context(), ld))
	reason, ok := ld.ResourceLogs().At(0).Resource().Attributes().Get(attrVerificationReason)
	require.True(t, ok)
	assert.Equal(t, reasonKeyMaterialMismatch, reason.Str())

	p = newVerifyProc(t, &Config{FailureMode: failureModeMark, VerificationProfile: "default"}, &staticProvider{hmacKey: []byte("k")})
	ld = makeLogs("a", nil, "RSA-PSS", "", "YWJjZA==")
	require.NoError(t, p.ConsumeLogs(t.Context(), ld))
	reason, ok = ld.ResourceLogs().At(0).Resource().Attributes().Get(attrVerificationReason)
	require.True(t, ok)
	assert.Equal(t, reasonUnsupportedAlgorithm, reason.Str())

	fail := &verifyFailure{reason: reasonMissingAlgorithm}
	assert.Equal(t, reasonMissingAlgorithm, fail.Error())
	fail = &verifyFailure{reason: reasonKeyMaterialMismatch, err: errors.New("no key")}
	assert.Contains(t, fail.Error(), reasonKeyMaterialMismatch)
	assert.Contains(t, fail.Error(), "no key")

	p = newVerifyProc(t, &Config{FailureMode: failureModeStrict, VerificationProfile: "default"}, &staticProvider{hmacKey: []byte("k")})
	ld = plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr(attrIntegrityAlgorithm, algorithmHMACSHA256)
	records := rl.ScopeLogs().AppendEmpty().LogRecords()
	for i := range maxFailureDetails + 1 {
		rec := records.AppendEmpty()
		rec.Body().SetStr("x")
		rec.Attributes().PutStr(attrIntegrityValue, "YmFk")
		_ = i
	}
	err := p.ConsumeLogs(t.Context(), ld)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "and 1 more")
}

func TestMixedFailureReasonsStampWithoutReason(t *testing.T) {
	hmacKey := []byte("mix-key")
	p := newVerifyProc(t, &Config{FailureMode: failureModeMark, VerificationProfile: "default"}, &staticProvider{hmacKey: hmacKey})
	ld := makeLogs("a", nil, algorithmHMACSHA256, "", "")
	rl := ld.ResourceLogs().At(0)
	records := rl.ScopeLogs().At(0).LogRecords()
	records.At(0).Attributes().PutStr(attrIntegrityValue, "YmFk")
	missing := records.AppendEmpty()
	missing.Body().SetStr("b")

	require.NoError(t, p.ConsumeLogs(t.Context(), ld))
	requireStatus(t, rl.Resource().Attributes(), statusFailed)
	_, ok := rl.Resource().Attributes().Get(attrVerificationReason)
	assert.False(t, ok)
}

func TestEmptyResourceAndProfileWithoutAttr(t *testing.T) {
	p := newVerifyProc(t, &Config{FailureMode: failureModeMark, VerificationProfile: "default"}, &staticProvider{hmacKey: []byte("k")})
	ld := plog.NewLogs()
	ld.ResourceLogs().AppendEmpty()
	require.NoError(t, p.ConsumeLogs(t.Context(), ld))

	ld = makeLogs("a", map[string]string{attrVerificationStatus: statusVerified}, algorithmHMACSHA256, "", "YmFk")
	require.NoError(t, p.ConsumeLogs(t.Context(), ld))
	reason, ok := ld.ResourceLogs().At(0).Resource().Attributes().Get(attrVerificationReason)
	require.True(t, ok)
	assert.Equal(t, reasonIntegrityMismatch, reason.Str())
}

func TestES256BadSignature(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(9),
		Subject:      pkix.Name{CommonName: "ec-bad"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)

	p := newVerifyProc(t, &Config{FailureMode: failureModeMark, VerificationProfile: "default"}, &staticProvider{cert: cert})
	ld := makeLogs("ec-body", nil, algorithmES256, fingerprint(cert), "YWJjZA==")
	require.NoError(t, p.ConsumeLogs(t.Context(), ld))
	reason, ok := ld.ResourceLogs().At(0).Resource().Attributes().Get(attrVerificationReason)
	require.True(t, ok)
	assert.Equal(t, reasonIntegrityMismatch, reason.Str())
}

func TestFileCertificateInvalidPEM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.pem")
	require.NoError(t, os.WriteFile(path, []byte("-----BEGIN CERTIFICATE-----\nxxxx\n-----END CERTIFICATE-----"), 0o600))
	_, err := newFileKeyMaterialProvider(&FileKeyConfig{Certificate: path})
	require.Error(t, err)
}
