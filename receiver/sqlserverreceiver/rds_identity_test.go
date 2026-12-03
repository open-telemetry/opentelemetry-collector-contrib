// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"testing"

	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRDSInstanceEndpoint(t *testing.T) {
	tests := []struct {
		host       string
		ok         bool
		identifier string
		region     string
	}{
		{host: "orders-db.cwkewkrhrxtj.us-east-2.rds.amazonaws.com", ok: true, identifier: "orders-db", region: "us-east-2"},
		{host: "Orders-DB.CWKEWKRHRXTJ.us-east-2.rds.amazonaws.com.", ok: true, identifier: "orders-db", region: "us-east-2"},
		{host: "db1.abcdef123456.ap-southeast-1.rds.amazonaws.com", ok: true, identifier: "db1", region: "ap-southeast-1"},
		{host: "db1.abcdef123456.us-gov-west-1.rds.amazonaws.com", ok: true, identifier: "db1", region: "us-gov-west-1"},
		{host: "db1.abcdef123456.cn-north-1.rds.amazonaws.com.cn", ok: true, identifier: "db1", region: "cn-north-1"},
		{host: "mycluster.cluster-abcdef123456.us-east-1.rds.amazonaws.com"},
		{host: "mycluster.cluster-ro-abcdef123456.us-east-1.rds.amazonaws.com"},
		{host: "myproxy.proxy-abcdef123456.us-east-1.rds.amazonaws.com"},
		{host: "listener.orders-db.cwkewkrhrxtj.us-east-2.rds.amazonaws.com"},
		{host: "192.168.200.138"},
		{host: "sql01.corp.example.com"},
		{host: ""},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			id, ok := parseRDSInstanceEndpoint(tt.host, rdsIdentitySourceServerAddress)
			require.Equal(t, tt.ok, ok)
			if tt.ok {
				assert.Equal(t, tt.identifier, id.identifier)
				assert.Equal(t, tt.region, id.region)
				assert.Equal(t, rdsIdentitySourceServerAddress, id.source)
			}
		})
	}
}

func rdsIssuer() pkix.Name {
	return pkix.Name{
		CommonName:   "Amazon RDS us-east-2 Subordinate CA RSA2048 G1.A.1",
		Organization: []string{"Amazon Web Services, Inc."},
	}
}

func TestRDSIdentityFromCertificate(t *testing.T) {
	endpoint := "rdmp4085-probe-mssql.cwkewkrhrxtj.us-east-2.rds.amazonaws.com"

	t.Run("rds certificate", func(t *testing.T) {
		cert := &x509.Certificate{
			Issuer:   rdsIssuer(),
			Subject:  pkix.Name{CommonName: endpoint},
			DNSNames: []string{endpoint, "listener." + endpoint},
		}
		id, ok := rdsIdentityFromCertificate(cert)
		require.True(t, ok)
		assert.Equal(t, rdsIdentity{
			identifier: "rdmp4085-probe-mssql",
			region:     "us-east-2",
			endpoint:   endpoint,
			source:     rdsIdentitySourceCertificate,
		}, id)
	})

	t.Run("endpoint only in SAN", func(t *testing.T) {
		cert := &x509.Certificate{Issuer: rdsIssuer(), Subject: pkix.Name{CommonName: "something"}, DNSNames: []string{endpoint}}
		id, ok := rdsIdentityFromCertificate(cert)
		require.True(t, ok)
		assert.Equal(t, "rdmp4085-probe-mssql", id.identifier)
	})

	t.Run("not issued by RDS", func(t *testing.T) {
		cert := &x509.Certificate{
			Issuer:  pkix.Name{CommonName: "Corp Issuing CA", Organization: []string{"Example Corp"}},
			Subject: pkix.Name{CommonName: endpoint},
		}
		_, ok := rdsIdentityFromCertificate(cert)
		assert.False(t, ok)
	})

	t.Run("self-signed SQL Server certificate", func(t *testing.T) {
		cert := &x509.Certificate{
			Issuer:  pkix.Name{CommonName: "SSL_Self_Signed_Fallback"},
			Subject: pkix.Name{CommonName: "SSL_Self_Signed_Fallback"},
		}
		_, ok := rdsIdentityFromCertificate(cert)
		assert.False(t, ok)
	})

	t.Run("nil", func(t *testing.T) {
		_, ok := rdsIdentityFromCertificate(nil)
		assert.False(t, ok)
	})
}

func TestRDSIdentityPrecedence(t *testing.T) {
	fromAddress, ok := parseRDSInstanceEndpoint("orders-db.cwkewkrhrxtj.us-east-2.rds.amazonaws.com", rdsIdentitySourceServerAddress)
	require.True(t, ok)

	s := &sqlServerScraperHelper{rdsFromAddress: fromAddress, rdsFromAddressOK: true}
	id, ok := s.rdsIdentity()
	require.True(t, ok)
	assert.Equal(t, rdsIdentitySourceServerAddress, id.source)

	// A certificate seen in a handshake wins over server.address.
	s.rdsFromCertificate = &rdsIdentityHolder{}
	s.rdsFromCertificate.observe([]*x509.Certificate{{
		Issuer:  rdsIssuer(),
		Subject: pkix.Name{CommonName: "other-db.cwkewkrhrxtj.us-east-2.rds.amazonaws.com"},
	}})
	id, ok = s.rdsIdentity()
	require.True(t, ok)
	assert.Equal(t, "other-db", id.identifier)
	assert.Equal(t, rdsIdentitySourceCertificate, id.source)

	// No certificate identity and no RDS server.address: nothing.
	empty := &sqlServerScraperHelper{rdsFromCertificate: &rdsIdentityHolder{}}
	_, ok = empty.rdsIdentity()
	assert.False(t, ok)
}

func TestHookRDSIdentity(t *testing.T) {
	endpoint := "rdmp4085-probe-mssql.cwkewkrhrxtj.us-east-2.rds.amazonaws.com"
	state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{{
		Issuer:  rdsIssuer(),
		Subject: pkix.Name{CommonName: endpoint},
	}}}

	t.Run("default encryption reports the certificate", func(t *testing.T) {
		cfg, err := msdsn.Parse("server=192.168.200.12;user id=u;password=p;port=1433")
		require.NoError(t, err)
		require.NotNil(t, cfg.TLSConfig)
		holder := &rdsIdentityHolder{}
		hookRDSIdentity(&cfg, holder)
		require.NotNil(t, cfg.TLSConfig.VerifyConnection)
		require.NoError(t, cfg.TLSConfig.VerifyConnection(state))
		id, ok := holder.get()
		require.True(t, ok)
		assert.Equal(t, "rdmp4085-probe-mssql", id.identifier)
	})

	t.Run("existing verification still runs", func(t *testing.T) {
		cfg, err := msdsn.Parse("server=db;user id=u;password=p;encrypt=true")
		require.NoError(t, err)
		errVerify := errors.New("rejected")
		cfg.TLSConfig.VerifyConnection = func(tls.ConnectionState) error { return errVerify }
		holder := &rdsIdentityHolder{}
		hookRDSIdentity(&cfg, holder)
		require.ErrorIs(t, cfg.TLSConfig.VerifyConnection(state), errVerify)
		_, ok := holder.get()
		assert.False(t, ok)
	})

	t.Run("no TLS", func(t *testing.T) {
		cfg, err := msdsn.Parse("server=db;user id=u;password=p;encrypt=disable")
		require.NoError(t, err)
		hookRDSIdentity(&cfg, &rdsIdentityHolder{})
		assert.Nil(t, cfg.TLSConfig)
	})

	t.Run("nil holder leaves the config unchanged", func(t *testing.T) {
		cfg, err := msdsn.Parse("server=db;user id=u;password=p")
		require.NoError(t, err)
		hookRDSIdentity(&cfg, nil)
		assert.Nil(t, cfg.TLSConfig.VerifyConnection)
	})
}
