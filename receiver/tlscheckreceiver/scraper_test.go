// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package tlscheckreceiver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	keystorego "github.com/pavlo-v-chernykh/keystore-go/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"software.sslmate.com/src/go-pkcs12"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/tlscheckreceiver/internal/metadata"
)

func mockGetConnectionStateValid(_ context.Context, _ string) (tls.ConnectionState, error) {
	cert := &x509.Certificate{
		NotBefore: time.Now().Add(-1 * time.Hour),
		NotAfter:  time.Now().Add(24 * time.Hour),
		Subject:   pkix.Name{CommonName: "valid.com"},
		Issuer:    pkix.Name{CommonName: "ValidIssuer"},
		DNSNames:  []string{"foo.example.com", "bar.example.com", "*.example.com"},
	}
	return tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{cert},
	}, nil
}

func mockGetConnectionStateExpired(_ context.Context, _ string) (tls.ConnectionState, error) {
	cert := &x509.Certificate{
		NotBefore: time.Now().Add(-48 * time.Hour),
		NotAfter:  time.Now().Add(-24 * time.Hour),
		Subject:   pkix.Name{CommonName: "expired.com"},
		Issuer:    pkix.Name{CommonName: "ExpiredIssuer"},
	}
	return tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{cert},
	}, nil
}

func mockGetConnectionStateNotYetValid(_ context.Context, _ string) (tls.ConnectionState, error) {
	cert := &x509.Certificate{
		NotBefore: time.Now().Add(24 * time.Hour),
		NotAfter:  time.Now().Add(48 * time.Hour),
		Subject:   pkix.Name{CommonName: "notyetvalid.com"},
		Issuer:    pkix.Name{CommonName: "NotYetValidIssuer"},
	}
	return tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{cert},
	}, nil
}

func mockGetConnectionStateMultipleCerts(_ context.Context, _ string) (tls.ConnectionState, error) {
	leaf := &x509.Certificate{
		NotBefore: time.Now().Add(-1 * time.Hour),
		NotAfter:  time.Now().Add(24 * time.Hour),
		Subject:   pkix.Name{CommonName: "leaf.example.com"},
		Issuer:    pkix.Name{CommonName: "IntermediateCA"},
		DNSNames:  []string{"leaf.example.com"},
	}
	intermediate := &x509.Certificate{
		NotBefore: time.Now().Add(-1 * time.Hour),
		NotAfter:  time.Now().Add(365 * 24 * time.Hour),
		Subject:   pkix.Name{CommonName: "IntermediateCA"},
		Issuer:    pkix.Name{CommonName: "RootCA"},
	}
	root := &x509.Certificate{
		NotBefore: time.Now().Add(-1 * time.Hour),
		NotAfter:  time.Now().Add(10 * 365 * 24 * time.Hour),
		Subject:   pkix.Name{CommonName: "RootCA"},
		Issuer:    pkix.Name{CommonName: "RootCA"},
	}
	return tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{leaf, intermediate, root},
	}, nil
}

func createMockCertFile(t *testing.T, expiry time.Time) string {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	// issuer cert
	issuerTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(123456789),
		Subject:      pkix.Name{CommonName: "FooIssuer"},
		NotBefore:    time.Now(),
		NotAfter:     expiry,
		IsCA:         true,
	}
	issuerCertBytes, err := x509.CreateCertificate(rand.Reader, issuerTemplate, issuerTemplate, &privateKey.PublicKey, privateKey)
	require.NoError(t, err)
	issuerCert, err := x509.ParseCertificate(issuerCertBytes)
	require.NoError(t, err)

	// leaf cert
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(123456789),
		NotBefore:    time.Now(),
		NotAfter:     expiry,
		Subject:      pkix.Name{CommonName: "test.example.com"},
		Issuer:       pkix.Name{CommonName: "FooIssuer"},
	}
	leafCertBytes, err := x509.CreateCertificate(rand.Reader, leafTemplate, issuerTemplate, &privateKey.PublicKey, privateKey)
	require.NoError(t, err)
	leafCert, err := x509.ParseCertificate(leafCertBytes)
	require.NoError(t, err)
	tmpFile, err := os.CreateTemp(t.TempDir(), "test-cert-*.pem")
	require.NoError(t, err)
	t.Cleanup(func() { os.Remove(tmpFile.Name()) })

	for _, cert := range []*x509.Certificate{leafCert, issuerCert} {
		err = pem.Encode(tmpFile, &pem.Block{
			Type:  "CERTIFICATE",
			Bytes: cert.Raw,
		})
		require.NoError(t, err)
	}

	err = tmpFile.Close()
	require.NoError(t, err)

	return tmpFile.Name()
}

// createMockCertsWithSharedIdentity creates two certificates that share the same common
// name, issuer and SANs, but that have different serial numbers and public keys.
func createMockCertsWithSharedIdentity(t *testing.T) []*x509.Certificate {
	t.Helper()

	issuerKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	issuerTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "shared.example.com"},
		DNSNames:     []string{"shared.example.com", "*.shared.example.com"},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IsCA:         true,
	}
	issuerCertDER, err := x509.CreateCertificate(rand.Reader, issuerTemplate, issuerTemplate, &issuerKey.PublicKey, issuerKey)
	require.NoError(t, err)
	issuerCert, err := x509.ParseCertificate(issuerCertDER)
	require.NoError(t, err)

	leafKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	leafTemplate := &x509.Certificate{
		// Only the serial number and the public key differ between the two certs.
		SerialNumber: big.NewInt(int64(100)),
		Subject:      pkix.Name{CommonName: "shared.example.com"},
		DNSNames:     []string{"shared.example.com", "*.shared.example.com"},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	leafCertDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, issuerCert, &leafKey.PublicKey, issuerKey)
	require.NoError(t, err)
	leafCert, err := x509.ParseCertificate(leafCertDER)
	require.NoError(t, err)

	return []*x509.Certificate{leafCert, issuerCert}
}

// createMockJKSFile creates a JKS keystore containing a single TrustedCertificateEntry
// and returns its absolute path.
func createMockJKSFile(t *testing.T, expiry time.Time, password string, numTrustedCerts, numPrivateKeys int) string {
	t.Helper()

	ks := keystorego.New()

	for i := range numTrustedCerts {
		privKey, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)

		template := &x509.Certificate{
			SerialNumber: big.NewInt(int64(i + 1)),
			Subject:      pkix.Name{CommonName: fmt.Sprintf("jks-trusted-%d.example.com", i)},
			Issuer:       pkix.Name{CommonName: "JKSIssuer"},
			NotBefore:    time.Now().Add(-1 * time.Hour),
			NotAfter:     expiry,
		}
		certDER, err := x509.CreateCertificate(rand.Reader, template, template, &privKey.PublicKey, privKey)
		require.NoError(t, err)

		err = ks.SetTrustedCertificateEntry(fmt.Sprintf("trusted-alias-%d", i), keystorego.TrustedCertificateEntry{
			Certificate: keystorego.Certificate{
				Type:    "X.509",
				Content: certDER,
			},
		})
		require.NoError(t, err)
	}

	for i := range numPrivateKeys {
		issuerKey, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)

		issuerTemplate := &x509.Certificate{
			SerialNumber: big.NewInt(1),
			Subject:      pkix.Name{CommonName: "JKSIssuer"},
			Issuer:       pkix.Name{CommonName: "JKSIssuer"},
			NotBefore:    time.Now().Add(-1 * time.Hour),
			NotAfter:     expiry,
		}
		issuerCertDER, err := x509.CreateCertificate(rand.Reader, issuerTemplate, issuerTemplate, &issuerKey.PublicKey, issuerKey)
		require.NoError(t, err)

		issuerCert, err := x509.ParseCertificate(issuerCertDER)
		require.NoError(t, err)

		privKey, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)

		template := &x509.Certificate{
			SerialNumber: big.NewInt(int64(numTrustedCerts + i + 1)),
			Subject:      pkix.Name{CommonName: fmt.Sprintf("jks-private-%d.example.com", i)},
			Issuer:       pkix.Name{CommonName: "JKSIssuer"},
			NotBefore:    time.Now().Add(-1 * time.Hour),
			NotAfter:     expiry,
		}
		certDER, err := x509.CreateCertificate(rand.Reader, template, issuerCert, &privKey.PublicKey, issuerKey)
		require.NoError(t, err)

		privKeyDER, err := x509.MarshalPKCS8PrivateKey(privKey)
		require.NoError(t, err)

		err = ks.SetPrivateKeyEntry(fmt.Sprintf("private-alias-%d", i), keystorego.PrivateKeyEntry{
			PrivateKey: privKeyDER,
			CertificateChain: []keystorego.Certificate{
				{Type: "X.509", Content: certDER},
				{Type: "X.509", Content: issuerCertDER},
			},
		}, []byte(password))
		require.NoError(t, err)
	}

	tmpFile, err := os.CreateTemp(t.TempDir(), "test-keystore-*.jks")
	require.NoError(t, err)
	t.Cleanup(func() { os.Remove(tmpFile.Name()) })

	require.NoError(t, ks.Store(tmpFile, []byte(password)))
	require.NoError(t, tmpFile.Close())

	return tmpFile.Name()
}

// createMockPKCS12File creates a PKCS#12 keystore with a self-signed leaf certificate
// and returns its absolute path.
func createMockPKCS12File(t *testing.T, expiry time.Time, password string) string {
	t.Helper()

	issuerKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	issuerTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "PKCS12Issuer"},
		Issuer:       pkix.Name{CommonName: "PKCS12Issuer"},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     expiry,
	}
	issuerCertDER, err := x509.CreateCertificate(rand.Reader, issuerTemplate, issuerTemplate, &issuerKey.PublicKey, issuerKey)
	require.NoError(t, err)

	issuerCert, err := x509.ParseCertificate(issuerCertDER)
	require.NoError(t, err)

	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "pkcs12-test.example.com"},
		Issuer:       pkix.Name{CommonName: "PKCS12Issuer"},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     expiry,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, issuerCert, &privKey.PublicKey, issuerKey)
	require.NoError(t, err)

	cert, err := x509.ParseCertificate(certDER)
	require.NoError(t, err)

	pfxData, err := pkcs12.Modern.Encode(privKey, cert, []*x509.Certificate{issuerCert}, password)
	require.NoError(t, err)

	tmpFile, err := os.CreateTemp(t.TempDir(), "test-keystore-*.p12")
	require.NoError(t, err)
	t.Cleanup(func() { os.Remove(tmpFile.Name()) })

	_, err = tmpFile.Write(pfxData)
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	return tmpFile.Name()
}

// createMockJKSFileWithMismatchedEntryPassword creates a JKS whose store-level MAC
// uses storePassword but whose single PrivateKeyEntry is encrypted with entryPassword.
// Loading with storePassword succeeds; GetPrivateKeyEntry with storePassword fails on
// decrypt, exercising the else-branch in scrapeJKS.
func createMockJKSFileWithMismatchedEntryPassword(t *testing.T, storePassword, entryPassword string) string {
	t.Helper()

	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "jks-pke-test.example.com"},
		Issuer:       pkix.Name{CommonName: "JKSPKEIssuer"},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &privKey.PublicKey, privKey)
	require.NoError(t, err)

	privKeyDER, err := x509.MarshalPKCS8PrivateKey(privKey)
	require.NoError(t, err)

	ks := keystorego.New()
	err = ks.SetPrivateKeyEntry("test-pke-alias", keystorego.PrivateKeyEntry{
		PrivateKey: privKeyDER,
		CertificateChain: []keystorego.Certificate{
			{Type: "X.509", Content: certDER},
		},
	}, []byte(entryPassword))
	require.NoError(t, err)

	tmpFile, err := os.CreateTemp(t.TempDir(), "test-keystore-pke-*.jks")
	require.NoError(t, err)
	t.Cleanup(func() { os.Remove(tmpFile.Name()) })

	require.NoError(t, ks.Store(tmpFile, []byte(storePassword)))
	require.NoError(t, tmpFile.Close())

	return tmpFile.Name()
}

func TestScrape_ExpiredEndpointCertificate(t *testing.T) {
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				TCPAddrConfig: confignet.TCPAddrConfig{
					Endpoint: "expired.com:443",
				},
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, mockGetConnectionStateExpired)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)

	assert.Equal(t, 1, metrics.DataPointCount())

	rm := metrics.ResourceMetrics().At(0)
	ilms := rm.ScopeMetrics().At(0)
	metric := ilms.Metrics().At(0)
	dp := metric.Gauge().DataPoints().At(0)

	attributes := dp.Attributes()
	issuer, _ := attributes.Get("tlscheck.x509.issuer")
	commonName, _ := attributes.Get("tlscheck.x509.cn")

	assert.Equal(t, "CN=ExpiredIssuer", issuer.AsString())
	assert.Equal(t, "expired.com", commonName.AsString())

	// Ensure that timeLeft is negative for an expired cert
	timeLeft := dp.IntValue()
	assert.Negative(t, timeLeft, "Time left should be negative for an expired certificate")
}

func TestScrape_NotYetValidEndpointCertificate(t *testing.T) {
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				TCPAddrConfig: confignet.TCPAddrConfig{
					Endpoint: "expired.com:443",
				},
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, mockGetConnectionStateNotYetValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)

	assert.Equal(t, 1, metrics.DataPointCount())

	rm := metrics.ResourceMetrics().At(0)
	ilms := rm.ScopeMetrics().At(0)
	metric := ilms.Metrics().At(0)
	dp := metric.Gauge().DataPoints().At(0)

	attributes := dp.Attributes()
	issuer, _ := attributes.Get("tlscheck.x509.issuer")
	commonName, _ := attributes.Get("tlscheck.x509.cn")

	assert.Equal(t, "CN=NotYetValidIssuer", issuer.AsString())
	assert.Equal(t, "notyetvalid.com", commonName.AsString())

	// Ensure that timeLeft is positive for a not-yet-valid cert
	timeLeft := dp.IntValue()
	assert.Positive(t, timeLeft, "Time left should be positive for a not-yet-valid cert")
}

func TestScrape_MultipleEndpoints(t *testing.T) {
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				TCPAddrConfig: confignet.TCPAddrConfig{
					Endpoint: "example1.com:443",
				},
			},
			{
				TCPAddrConfig: confignet.TCPAddrConfig{
					Endpoint: "example2.com:443",
				},
			},
			{
				TCPAddrConfig: confignet.TCPAddrConfig{
					Endpoint: "example3.com:443",
				},
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)

	// Verify we have metrics for all endpoints
	assert.Equal(t, 3, metrics.ResourceMetrics().Len(), "Should have metrics for all endpoints")

	// Create a map of endpoints to their expected metrics
	expectedMetrics := map[string]struct {
		issuer     string
		commonName string
	}{
		"example1.com:443": {
			issuer:     "CN=ValidIssuer",
			commonName: "valid.com",
		},
		"example2.com:443": {
			issuer:     "CN=ValidIssuer",
			commonName: "valid.com",
		},
		"example3.com:443": {
			issuer:     "CN=ValidIssuer",
			commonName: "valid.com",
		},
	}

	// Check each resource metric
	for i := 0; i < metrics.ResourceMetrics().Len(); i++ {
		rm := metrics.ResourceMetrics().At(i)

		// Get the target resource attribute
		target, exists := rm.Resource().Attributes().Get("tlscheck.target")
		require.True(t, exists, "Resource should have tlscheck.target attribute")

		targetStr := target.AsString()
		expected, ok := expectedMetrics[targetStr]
		require.True(t, ok, "Unexpected target found: %s", targetStr)

		// Remove the target from expected metrics as we've found it
		delete(expectedMetrics, targetStr)

		// Verify we have the expected metrics for this target
		ilms := rm.ScopeMetrics().At(0)
		metric := ilms.Metrics().At(0)
		dp := metric.Gauge().DataPoints().At(0)

		// Verify the metric attributes
		attributes := dp.Attributes()
		issuer, _ := attributes.Get("tlscheck.x509.issuer")
		commonName, _ := attributes.Get("tlscheck.x509.cn")

		assert.Equal(t, expected.issuer, issuer.AsString(), "Incorrect issuer for target %s", targetStr)
		assert.Equal(t, expected.commonName, commonName.AsString(), "Incorrect common name for target %s", targetStr)
	}

	// Verify we found all expected endpoints
	assert.Empty(t, expectedMetrics, "All expected endpoints should have been found")
}

func TestScrape_EndpointDialDeadline(t *testing.T) {
	for _, tt := range []struct {
		name          string
		dialTimeout   time.Duration
		scrapeTimeout time.Duration
	}{
		{name: "default"},
		{name: "configured", dialTimeout: 15 * time.Second},
		{name: "shorter scrape timeout", dialTimeout: time.Minute, scrapeTimeout: 30 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{
				Targets: []*CertificateTarget{
					{TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint:     "example.com:443",
						DialerConfig: confignet.DialerConfig{Timeout: tt.dialTimeout},
					}},
				},
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
			}
			var deadline time.Time
			var hasDeadline bool
			settings := receivertest.NewNopSettings(receivertest.NewNopFactory().Type())
			s := newScraper(cfg, settings, func(ctx context.Context, endpoint string) (tls.ConnectionState, error) {
				deadline, hasDeadline = ctx.Deadline()
				return mockGetConnectionStateValid(ctx, endpoint)
			})

			ctx := t.Context()
			if tt.scrapeTimeout > 0 {
				scrapeCtx, cancel := context.WithTimeout(ctx, tt.scrapeTimeout)
				defer cancel()
				ctx = scrapeCtx
			}
			start := time.Now()
			metrics, err := s.scrape(ctx)
			require.NoError(t, err)
			require.True(t, hasDeadline)
			assert.Equal(t, 1, metrics.DataPointCount())

			if tt.scrapeTimeout > 0 {
				scrapeDeadline, _ := ctx.Deadline()
				assert.Equal(t, scrapeDeadline, deadline)
				return
			}
			timeout := tt.dialTimeout
			if timeout == 0 {
				timeout = defaultDialTimeout
			}
			assert.WithinRange(t, deadline, start.Add(timeout), time.Now().Add(timeout))
		})
	}
}

func TestScrape_CanceledEndpointReportsPartialError(t *testing.T) {
	cfg := &Config{
		Targets: []*CertificateTarget{
			{TCPAddrConfig: confignet.TCPAddrConfig{Endpoint: "example.com:443"}},
			{FilePath: createMockCertFile(t, time.Now().Add(time.Hour))},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	settings := receivertest.NewNopSettings(receivertest.NewNopFactory().Type())
	s := newScraper(cfg, settings, func(ctx context.Context, _ string) (tls.ConnectionState, error) {
		return tls.ConnectionState{}, ctx.Err()
	})

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	metrics, err := s.scrape(ctx)
	require.ErrorContains(t, err, context.Canceled.Error())
	var partialErr scrapererror.PartialScrapeError
	require.ErrorAs(t, err, &partialErr)
	assert.Equal(t, 1, partialErr.Failed)
	assert.Equal(t, 1, metrics.DataPointCount())
}

func TestScrape_ExpiredFilepathCertificate(t *testing.T) {
	caCertFile := createMockCertFile(t, time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC))
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath: caCertFile,
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, metrics.ResourceMetrics().Len())

	rm := metrics.ResourceMetrics().At(0)
	ilms := rm.ScopeMetrics().At(0)
	metric := ilms.Metrics().At(0)
	dp := metric.Gauge().DataPoints().At(0)
	target, exists := rm.Resource().Attributes().Get("tlscheck.target")
	require.True(t, exists)
	assert.Equal(t, caCertFile, target.AsString())

	// Verify negative time left on cert
	timeLeft := dp.IntValue()
	assert.Negative(t, timeLeft, "Time left should be negative for an expired cert")
}

func TestScrape_ValidFilepathCertificate(t *testing.T) {
	caCertFile := createMockCertFile(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC))
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath: caCertFile,
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, metrics.ResourceMetrics().Len())

	rm := metrics.ResourceMetrics().At(0)
	ilms := rm.ScopeMetrics().At(0)
	metric := ilms.Metrics().At(0)
	assert.Equal(t, 1, metric.Gauge().DataPoints().Len())
	dp := metric.Gauge().DataPoints().At(0)
	target, exists := rm.Resource().Attributes().Get("tlscheck.target")
	require.True(t, exists)
	assert.Equal(t, caCertFile, target.AsString())

	// Verify the metric attributes
	attributes := dp.Attributes()
	issuer, _ := attributes.Get("tlscheck.x509.issuer")
	commonName, _ := attributes.Get("tlscheck.x509.cn")
	assert.Equal(t, "CN=FooIssuer", issuer.AsString(), "Incorrect issuer for target %s", caCertFile)
	assert.Equal(t, "test.example.com", commonName.AsString(), "Incorrect common name for target %s", caCertFile)

	// Verify positive time left on cert
	timeLeft := dp.IntValue()
	assert.Positive(t, timeLeft, "Time left should be positive for a valid cert")
}

func TestScrape_ValidJKSCertificate(t *testing.T) {
	jksFile := createMockJKSFile(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), "changeit", 1, 0)
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath:   jksFile,
				FileFormat: FileFormatJKS,
				Password:   configopaque.String("changeit"),
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())

	rm := metrics.ResourceMetrics().At(0)
	target, exists := rm.Resource().Attributes().Get("tlscheck.target")
	require.True(t, exists)
	require.Equal(t, jksFile, target.AsString())

	dp := rm.ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
	commonName, _ := dp.Attributes().Get("tlscheck.x509.cn")
	require.Equal(t, "jks-trusted-0.example.com", commonName.AsString())

	timeLeft := dp.IntValue()
	require.Positive(t, timeLeft, "Time left should be positive for a valid JKS cert")
}

func TestScrape_ExpiredJKSCertificate(t *testing.T) {
	jksFile := createMockJKSFile(t, time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC), "changeit", 1, 0)
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath:   jksFile,
				FileFormat: FileFormatJKS,
				Password:   configopaque.String("changeit"),
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	s := newScraper(cfg, receivertest.NewNopSettings(factory.Type()), mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())

	dp := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
	require.Negative(t, dp.IntValue(), "Time left should be negative for an expired JKS cert")
}

func TestScrape_WrongPasswordJKS(t *testing.T) {
	jksFile := createMockJKSFile(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), "correct-password", 1, 0)
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath:   jksFile,
				FileFormat: FileFormatJKS,
				Password:   configopaque.String("wrong-password"),
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	s := newScraper(cfg, receivertest.NewNopSettings(factory.Type()), mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.Error(t, err)
	require.Equal(t, 0, metrics.DataPointCount())
}

func TestScrape_JKSMultipleAliases(t *testing.T) {
	testCases := []struct {
		scrapeAllCerts bool
		expectedCNs    map[string]bool
	}{
		{
			scrapeAllCerts: false,
			expectedCNs: map[string]bool{
				"jks-trusted-0.example.com": true,
				"jks-trusted-1.example.com": true,
				"jks-private-0.example.com": true,
			},
		},
		{
			scrapeAllCerts: true,
			expectedCNs: map[string]bool{
				"jks-trusted-0.example.com": true,
				"jks-trusted-1.example.com": true,
				"jks-private-0.example.com": true,
				"JKSIssuer":                 true,
			},
		},
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprint("ScrapeAllCerts=", tc.scrapeAllCerts), func(t *testing.T) {
			jksFile := createMockJKSFile(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), "changeit", 2, 1)
			cfg := &Config{
				Targets: []*CertificateTarget{
					{
						FilePath:       jksFile,
						FileFormat:     FileFormatJKS,
						Password:       configopaque.String("changeit"),
						ScrapeAllCerts: tc.scrapeAllCerts,
					},
				},
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
			}
			factory := receivertest.NewNopFactory()
			settings := receivertest.NewNopSettings(factory.Type())
			s := newScraper(cfg, settings, mockGetConnectionStateValid)

			metrics, err := s.scrape(t.Context())
			require.NoError(t, err)
			require.Equal(t, len(tc.expectedCNs), metrics.ResourceMetrics().Len())

			commonNames := make(map[string]bool)
			for i := range metrics.ResourceMetrics().Len() {
				rm := metrics.ResourceMetrics().At(i)
				target, exists := rm.Resource().Attributes().Get("tlscheck.target")
				require.True(t, exists)
				require.Equal(t, jksFile, target.AsString())

				dps := rm.ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints()
				require.Equal(t, 1, dps.Len())
				dp := dps.At(0)
				cn, _ := dp.Attributes().Get("tlscheck.x509.cn")
				commonNames[cn.AsString()] = true
				require.Positive(t, dp.IntValue(), "Time left should be positive for a valid JKS cert")
			}
			require.Equal(t, tc.expectedCNs, commonNames)
		})
	}
}

func TestScrape_ValidPKCS12Certificate(t *testing.T) {
	p12File := createMockPKCS12File(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), "test-pass")
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath:   p12File,
				FileFormat: FileFormatPKCS12,
				Password:   configopaque.String("test-pass"),
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	s := newScraper(cfg, receivertest.NewNopSettings(factory.Type()), mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())

	dp := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
	commonName, _ := dp.Attributes().Get("tlscheck.x509.cn")
	require.Equal(t, "pkcs12-test.example.com", commonName.AsString())
	require.Positive(t, dp.IntValue(), "Time left should be positive for a valid PKCS#12 cert")
}

func TestScrape_ExpiredPKCS12Certificate(t *testing.T) {
	p12File := createMockPKCS12File(t, time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC), "test-pass")
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath:   p12File,
				FileFormat: FileFormatPKCS12,
				Password:   configopaque.String("test-pass"),
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	s := newScraper(cfg, receivertest.NewNopSettings(factory.Type()), mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())

	dp := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
	require.Negative(t, dp.IntValue(), "Time left should be negative for an expired PKCS#12 cert")
}

func TestScrape_WrongPasswordPKCS12(t *testing.T) {
	p12File := createMockPKCS12File(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), "correct")
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath:   p12File,
				FileFormat: FileFormatPKCS12,
				Password:   configopaque.String("wrong"),
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	s := newScraper(cfg, receivertest.NewNopSettings(factory.Type()), mockGetConnectionStateValid)

	_, err := s.scrape(t.Context())
	require.Error(t, err)
}

func TestScrape_AutoDetectJKSByExtension(t *testing.T) {
	jksFile := createMockJKSFile(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), "changeit", 1, 0)
	// FileFormat deliberately omitted; resolveFileFormat infers JKS from ".jks" extension
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath: jksFile,
				Password: configopaque.String("changeit"),
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	s := newScraper(cfg, receivertest.NewNopSettings(factory.Type()), mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())
}

func TestScrape_AutoDetectPKCS12ByExtension(t *testing.T) {
	p12File := createMockPKCS12File(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), "pass")
	// FileFormat deliberately omitted; resolveFileFormat infers PKCS12 from ".p12" extension
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath: p12File,
				Password: configopaque.String("pass"),
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	s := newScraper(cfg, receivertest.NewNopSettings(factory.Type()), mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())
}

func TestScrape_AllEndpointCertificates(t *testing.T) {
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				TCPAddrConfig: confignet.TCPAddrConfig{
					Endpoint: "leaf.example.com:443",
				},
				ScrapeAllCerts: true,
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, mockGetConnectionStateMultipleCerts)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 3, metrics.ResourceMetrics().Len())

	expectedAttrs := []struct {
		issuer     string
		commonName string
	}{
		{issuer: "CN=IntermediateCA", commonName: "leaf.example.com"},
		{issuer: "CN=RootCA", commonName: "IntermediateCA"},
		{issuer: "CN=RootCA", commonName: "RootCA"},
	}
	for i, expected := range expectedAttrs {
		rm := metrics.ResourceMetrics().At(i)
		target, exists := rm.Resource().Attributes().Get("tlscheck.target")
		require.True(t, exists)
		assert.Equal(t, "leaf.example.com:443", target.AsString())

		metric := rm.ScopeMetrics().At(0).Metrics().At(0)
		assert.Equal(t, 1, metric.Gauge().DataPoints().Len())

		dp := metric.Gauge().DataPoints().At(0)
		attributes := dp.Attributes()
		issuer, _ := attributes.Get("tlscheck.x509.issuer")
		commonName, _ := attributes.Get("tlscheck.x509.cn")
		assert.Equal(t, expected.issuer, issuer.AsString(), "Incorrect issuer for cert %d", i)
		assert.Equal(t, expected.commonName, commonName.AsString(), "Incorrect common name for cert %d", i)
		assert.Positive(t, dp.IntValue(), "Time left should be positive for a valid cert %d", i)
	}
}

func TestScrape_DefaultEndpointOnlyLeafCert(t *testing.T) {
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				TCPAddrConfig: confignet.TCPAddrConfig{
					Endpoint: "leaf.example.com:443",
				},
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, mockGetConnectionStateMultipleCerts)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())

	rm := metrics.ResourceMetrics().At(0)
	metric := rm.ScopeMetrics().At(0).Metrics().At(0)
	assert.Equal(t, 1, metric.Gauge().DataPoints().Len(), "Without ScrapeAllCerts, only the leaf cert should be scraped")

	dp := metric.Gauge().DataPoints().At(0)
	commonName, _ := dp.Attributes().Get("tlscheck.x509.cn")
	assert.Equal(t, "leaf.example.com", commonName.AsString())
}

func TestScrape_AllPEMCertificates(t *testing.T) {
	caCertFile := createMockCertFile(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC))
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath:       caCertFile,
				ScrapeAllCerts: true,
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, mockGetConnectionStateValid)

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, metrics.ResourceMetrics().Len())

	expectedAttrs := []struct {
		issuer     string
		commonName string
	}{
		{
			issuer:     "CN=FooIssuer",
			commonName: "test.example.com",
		},
		{
			issuer:     "CN=FooIssuer",
			commonName: "FooIssuer",
		},
	}
	for i, attrs := range expectedAttrs {
		rm := metrics.ResourceMetrics().At(i)
		ilms := rm.ScopeMetrics().At(0)
		metric := ilms.Metrics().At(0)

		target, exists := rm.Resource().Attributes().Get("tlscheck.target")
		require.True(t, exists)
		assert.Equal(t, caCertFile, target.AsString())
		assert.Equal(t, 1, metric.Gauge().DataPoints().Len())
		dp := metric.Gauge().DataPoints().At(0)

		// Verify the metric attributes
		attributes := dp.Attributes()
		issuer, _ := attributes.Get("tlscheck.x509.issuer")
		commonName, _ := attributes.Get("tlscheck.x509.cn")
		assert.Equal(t, attrs.issuer, issuer.AsString(), "Incorrect issuer for target %s", caCertFile)
		assert.Equal(t, attrs.commonName, commonName.AsString(), "Incorrect common name for target %s", caCertFile)

		// Verify positive time left on cert
		timeLeft := dp.IntValue()
		assert.Positive(t, timeLeft, "Time left should be positive for a valid cert")
	}
}

func TestScrape_SameIdentityCertificatesHaveDifferentFingerprints(t *testing.T) {
	certs := createMockCertsWithSharedIdentity(t)

	// The SAN and fingerprint attributes are opt-in, so enable them explicitly.
	mbCfg := metadata.NewDefaultMetricsBuilderConfig()
	mbCfg.Metrics.TlscheckTimeLeft.EnabledAttributes = []metadata.TlscheckTimeLeftMetricAttributeKey{
		metadata.TlscheckTimeLeftMetricAttributeKeyTlscheckX509Issuer,
		metadata.TlscheckTimeLeftMetricAttributeKeyTlscheckX509Cn,
		metadata.TlscheckTimeLeftMetricAttributeKeyTlscheckX509San,
		metadata.TlscheckTimeLeftMetricAttributeKeyTlscheckX509Fingerprint,
	}

	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				TCPAddrConfig: confignet.TCPAddrConfig{
					Endpoint: "shared.example.com:443",
				},
				ScrapeAllCerts: true,
			},
		},
		MetricsBuilderConfig: mbCfg,
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	s := newScraper(cfg, settings, func(context.Context, string) (tls.ConnectionState, error) {
		return tls.ConnectionState{PeerCertificates: certs}, nil
	})

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, metrics.ResourceMetrics().Len())

	fingerprints := make(map[string]bool)
	for i := range metrics.ResourceMetrics().Len() {
		dps := metrics.ResourceMetrics().At(i).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints()
		require.Equal(t, 1, dps.Len())
		attributes := dps.At(0).Attributes()

		// The certs are indistinguishable by common name, issuer and SANs
		issuer, _ := attributes.Get("tlscheck.x509.issuer")
		assert.Equal(t, "CN=shared.example.com", issuer.AsString())
		commonName, _ := attributes.Get("tlscheck.x509.cn")
		assert.Equal(t, "shared.example.com", commonName.AsString())
		sans, ok := attributes.Get("tlscheck.x509.san")
		require.True(t, ok)
		assert.Equal(t, []any{"shared.example.com", "*.shared.example.com"}, sans.Slice().AsRaw())

		fingerprint, ok := attributes.Get("tlscheck.x509.fingerprint")
		require.True(t, ok, "Certificate %d should have a fingerprint attribute", i)
		require.NotEmpty(t, fingerprint.AsString(), "Certificate %d should have a non-empty fingerprint", i)
		fingerprints[fingerprint.AsString()] = true
	}

	require.Len(t, fingerprints, 2, "Certificates with different serial numbers and public keys should have different fingerprints")
}

func TestValidateEndpoint(t *testing.T) {
	testCases := []struct {
		desc        string
		endpoint    string
		expectedErr string
	}{
		{
			desc:        "valid endpoint",
			endpoint:    "example.com:443",
			expectedErr: "",
		},
		{
			desc:        "invalid endpoint - bad port",
			endpoint:    "bad-endpoint:12efg",
			expectedErr: "provided port is not a number: 12efg",
		},
		{
			desc:        "endpoint with scheme",
			endpoint:    "https://example.com:443",
			expectedErr: "endpoint contains a scheme, which is not allowed",
		},
		{
			desc:        "port out of range",
			endpoint:    "example.com:67000",
			expectedErr: "provided port is out of valid range [1, 65535]: 67000",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			err := validateEndpoint(tc.endpoint)
			if tc.expectedErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expectedErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestValidateFilepath(t *testing.T) {
	// Create a temporary certificate file for testing
	tmpFile, err := os.CreateTemp(t.TempDir(), "test-cert-*.pem")
	require.NoError(t, err)
	tmpFile.Close()

	// Create a temporary directory for testing
	tmpDir := t.TempDir()

	testCases := []struct {
		desc        string
		filePath    string
		expectedErr string
	}{
		{
			desc:        "valid file path",
			filePath:    tmpFile.Name(),
			expectedErr: "",
		},
		{
			desc:        "relative file path",
			filePath:    "cert.pem",
			expectedErr: "error accessing certificate file",
		},
		{
			desc:        "nonexistent file",
			filePath:    "D:/nonexistent/path/cert.pem",
			expectedErr: "error accessing certificate file",
		},
		{
			desc:        "directory instead of file",
			filePath:    tmpDir,
			expectedErr: "path is a directory, not a file",
		},
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		unreadable := filepath.Join(t.TempDir(), "unreadable.pem")
		require.NoError(t, os.WriteFile(unreadable, []byte("cert"), 0o000))
		testCases = append(testCases, struct {
			desc        string
			filePath    string
			expectedErr string
		}{desc: "unreadable file", filePath: unreadable, expectedErr: "certificate file is not readable"})
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			err := validateFilepath(tc.filePath)
			if tc.expectedErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expectedErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestScrape_JKSAliasFailsBothLookups(t *testing.T) {
	// Create a JKS where the store password is "store-pass" but the private key entry
	// was encrypted with "entry-pass". ks.Load succeeds with "store-pass", but
	// GetPrivateKeyEntry("alias", "store-pass") fails on decrypt, and
	// GetTrustedCertificateEntry("alias") fails with ErrWrongEntryType.
	// This exercises the else-branch in scrapeJKS.
	jksFile := createMockJKSFileWithMismatchedEntryPassword(t, "store-pass", "entry-pass")

	observerCore, observedLogs := observer.New(zap.DebugLevel)
	cfg := &Config{
		Targets: []*CertificateTarget{
			{
				FilePath:   jksFile,
				FileFormat: FileFormatJKS,
				Password:   configopaque.String("store-pass"),
			},
		},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	factory := receivertest.NewNopFactory()
	settings := receivertest.NewNopSettings(factory.Type())
	settings.Logger = zap.New(observerCore)

	s := newScraper(cfg, settings, mockGetConnectionStateValid)
	metrics, err := s.scrape(t.Context())
	require.Error(t, err)
	require.ErrorContains(t, err, "no parseable certificates found in JKS keystore")
	require.ErrorContains(t, err, "last alias error")
	require.Equal(t, 0, metrics.DataPointCount())

	debugLogs := observedLogs.FilterMessage("Failed to read alias from JKS keystore")
	require.Equal(t, 1, debugLogs.Len())
	fields := debugLogs.All()[0].ContextMap()
	require.Equal(t, jksFile, fields["file_path"])
	require.Equal(t, "test-pke-alias", fields["alias"])
}

func TestScrape_PEMFileTooLarge(t *testing.T) {
	certFile := filepath.Join(t.TempDir(), "certs.pem")
	require.NoError(t, os.WriteFile(certFile, make([]byte, maxPEMFileSize+1), 0o600))
	cfg := &Config{
		Targets:              []*CertificateTarget{{FilePath: certFile}},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	s := newScraper(cfg, receivertest.NewNopSettings(receivertest.NewNopFactory().Type()), mockGetConnectionStateValid)

	_, err := s.scrape(t.Context())
	require.ErrorContains(t, err, boundedio.ErrTooLarge.Error())
}
