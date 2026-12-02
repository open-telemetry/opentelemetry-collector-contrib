// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver"

import (
	"crypto/tls"
	"crypto/x509"
	"regexp"
	"strings"
	"sync"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver/internal/metadata"
)

const (
	rdsIdentitySourceCertificate   = "tls_certificate"
	rdsIdentitySourceServerAddress = "server_address"
)

// rdsInstanceEndpointRe matches an RDS instance endpoint:
// <identifier>.<hash>.<region>.rds.amazonaws.com (or .com.cn). The hash label
// has no hyphen, so cluster (cluster-xxx), reader (cluster-ro-xxx) and proxy
// (proxy-xxx) endpoints do not match: they do not name a single instance.
var rdsInstanceEndpointRe = regexp.MustCompile(`^([a-z][a-z0-9-]*)\.([a-z0-9]+)\.([a-z]{2}(?:-[a-z]+)+-[0-9]+)\.rds\.amazonaws\.com(?:\.cn)?$`)

// rdsIdentity is the Amazon RDS instance identity of the monitored server.
type rdsIdentity struct {
	identifier string
	region     string
	endpoint   string
	source     string
}

// parseRDSInstanceEndpoint returns the RDS identity encoded in an instance
// endpoint host name.
func parseRDSInstanceEndpoint(host, source string) (rdsIdentity, bool) {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	m := rdsInstanceEndpointRe.FindStringSubmatch(host)
	if m == nil {
		return rdsIdentity{}, false
	}
	return rdsIdentity{identifier: m[1], region: m[3], endpoint: host, source: source}, true
}

// isRDSIssuer reports whether a certificate was issued by an Amazon RDS CA.
func isRDSIssuer(cert *x509.Certificate) bool {
	if !strings.HasPrefix(cert.Issuer.CommonName, "Amazon RDS ") {
		return false
	}
	for _, o := range cert.Issuer.Organization {
		if strings.HasPrefix(o, "Amazon Web Services") {
			return true
		}
	}
	return false
}

// rdsIdentityFromCertificate returns the RDS identity named by an RDS server
// certificate. It checks the subject CN first, then the DNS SANs.
func rdsIdentityFromCertificate(cert *x509.Certificate) (rdsIdentity, bool) {
	if cert == nil || !isRDSIssuer(cert) {
		return rdsIdentity{}, false
	}
	for _, name := range append([]string{cert.Subject.CommonName}, cert.DNSNames...) {
		if id, ok := parseRDSInstanceEndpoint(name, rdsIdentitySourceCertificate); ok {
			return id, true
		}
	}
	return rdsIdentity{}, false
}

// rdsIdentityHolder keeps the identity seen in the most recent TLS handshake.
type rdsIdentityHolder struct {
	mu     sync.RWMutex
	id     rdsIdentity
	ok     bool
	logger *zap.Logger
}

func (h *rdsIdentityHolder) observe(certs []*x509.Certificate) {
	if h == nil || len(certs) == 0 {
		return
	}
	id, ok := rdsIdentityFromCertificate(certs[0])
	h.mu.Lock()
	changed := ok != h.ok || id != h.id
	h.id, h.ok = id, ok
	h.mu.Unlock()
	if changed && ok && h.logger != nil {
		h.logger.Info("Identified Amazon RDS instance from the server TLS certificate",
			zap.String("identifier", id.identifier), zap.String("region", id.region), zap.String("endpoint", id.endpoint))
	}
}

func (h *rdsIdentityHolder) get() (rdsIdentity, bool) {
	if h == nil {
		return rdsIdentity{}, false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.id, h.ok
}

// newRDSAwareConnector parses the DSN and, when the connection uses TLS (which
// includes the default login-only encryption), hooks the handshake so the
// server certificate can be inspected. Verification behavior is unchanged.
func newRDSAwareConnector(dsn string, holder *rdsIdentityHolder) (*mssql.Connector, error) {
	cfg, err := msdsn.Parse(dsn)
	if err != nil {
		return nil, err
	}
	if cfg.TLSConfig != nil {
		prev := cfg.TLSConfig.VerifyConnection
		cfg.TLSConfig.VerifyConnection = func(cs tls.ConnectionState) error {
			if prev != nil {
				if err := prev(cs); err != nil {
					return err
				}
			}
			holder.observe(cs.PeerCertificates)
			return nil
		}
	}
	return mssql.NewConnectorConfig(cfg), nil
}

// isRDSIdentityEnabled reports whether any RDS identity resource attribute is enabled.
func isRDSIdentityEnabled(ra *metadata.ResourceAttributesConfig) bool {
	return ra.AwsRdsDbInstanceIdentifier.Enabled || ra.AwsRdsEndpoint.Enabled ||
		ra.CloudPlatform.Enabled || ra.CloudProvider.Enabled || ra.CloudRegion.Enabled
}

// setRDSIdentity writes the RDS identity resource attributes.
func setRDSIdentity(rb *metadata.ResourceBuilder, id rdsIdentity) {
	rb.SetCloudProvider("aws")
	rb.SetCloudPlatform("aws_rds")
	rb.SetCloudRegion(id.region)
	rb.SetAwsRdsDbInstanceIdentifier(id.identifier)
	rb.SetAwsRdsEndpoint(id.endpoint)
}
