// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package vcenter

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/mo"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtls"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

const (
	// clusterVM runs on a host that belongs to a cluster in the simulator.
	clusterVM = "DC0_C0_RP0_VM0"
	// standaloneVM runs on a host that is not part of a cluster in the simulator.
	standaloneVM = "DC0_H0_VM0"
)

func TestNewFactory(t *testing.T) {
	factory := NewFactory()
	require.NotNil(t, factory)
	assert.Equal(t, "vcenter", factory.Type())

	cfg, ok := factory.CreateDefaultConfig().(*Config)
	require.True(t, ok)
	assert.Equal(t, time.Minute, cfg.MinRefreshInterval)
	assert.Equal(t, 30*time.Second, cfg.Timeout)
}

func TestConfigValidate(t *testing.T) {
	valid := func() *Config {
		return &Config{
			Endpoint:           "https://vcenter.example.com",
			Username:           "user",
			Password:           "pass",
			MinRefreshInterval: time.Second,
			Timeout:            time.Second,
		}
	}

	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{name: "valid", mutate: func(*Config) {}},
		{name: "missing endpoint", mutate: func(c *Config) { c.Endpoint = "" }, wantErr: "endpoint is required"},
		{name: "bad scheme", mutate: func(c *Config) { c.Endpoint = "ftp://vcenter" }, wantErr: "scheme must be http or https"},
		{name: "missing host", mutate: func(c *Config) { c.Endpoint = "https://" }, wantErr: "must include a host"},
		{name: "unparsable endpoint", mutate: func(c *Config) { c.Endpoint = "https://[::1" }, wantErr: "invalid endpoint"},
		{name: "missing username", mutate: func(c *Config) { c.Username = "" }, wantErr: "username is required"},
		{name: "missing password", mutate: func(c *Config) { c.Password = "" }, wantErr: "password is required"},
		{name: "bad refresh interval", mutate: func(c *Config) { c.MinRefreshInterval = 0 }, wantErr: "min_refresh_interval"},
		{name: "bad timeout", mutate: func(c *Config) { c.Timeout = 0 }, wantErr: "timeout must be greater than 0"},
		{
			name: "bad tls",
			mutate: func(c *Config) {
				c.TLS = configtls.ClientConfig{Config: configtls.Config{CAFile: "/does/not/exist.pem"}}
			},
			wantErr: "invalid tls configuration",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := valid()
			tt.mutate(cfg)
			err := cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestNormalizeKey(t *testing.T) {
	assert.Equal(t, "node-1", normalizeKey("  Node-1 "))
	assert.Empty(t, normalizeKey(""))
}

func TestSnapshotBuilder(t *testing.T) {
	first := &entry{fields: map[string]any{fieldVMName: "first"}}
	second := &entry{fields: map[string]any{fieldVMName: "second"}}

	b := newSnapshotBuilder()
	b.add("unique", first)
	b.add("Same-VM", first)
	b.add("same-vm", first) // the same VM under the same key, for example name equal to hostname
	b.add("shared", first)
	b.add("SHARED", second) // another VM with the same key
	b.add("shared", first)  // stays out once it was found ambiguous
	b.add("", second)

	snap := b.build()
	assert.Equal(t, first, snap.byKey["unique"])
	assert.Equal(t, first, snap.byKey["same-vm"])
	assert.NotContains(t, snap.byKey, "shared")
	assert.NotContains(t, snap.byKey, "")
	assert.Equal(t, 1, snap.ambiguous)
}

func TestLookupBeforeStart(t *testing.T) {
	src := &vcenterSource{cfg: &Config{}, logger: zap.NewNop()}
	_, found, err := src.Lookup(t.Context(), "anything")
	require.NoError(t, err)
	assert.False(t, found)
}

func TestStartDoesNotFailWithoutServer(t *testing.T) {
	src := newTestSource(t, &Config{
		Endpoint:           "http://127.0.0.1:1",
		Username:           "user",
		Password:           "pass",
		MinRefreshInterval: time.Second,
		Timeout:            time.Second,
	})

	require.NoError(t, src.Start(t.Context(), componenttest.NewNopHost()))

	// Until vCenter can be reached, nothing is found and nothing fails.
	_, found, err := src.Lookup(t.Context(), "anything")
	require.NoError(t, err)
	assert.False(t, found)

	start := time.Now()
	require.NoError(t, src.Shutdown(t.Context()))
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestConnectionTimesOutWhenServerDoesNotAnswer(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		<-release
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	src := newTestSource(t, &Config{
		Endpoint:           server.URL,
		Username:           "user",
		Password:           "pass",
		MinRefreshInterval: time.Second,
		Timeout:            100 * time.Millisecond,
	})

	start := time.Now()
	require.Error(t, src.ensureConnection(t.Context()))
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestEnsureConnectionReusesValidSession(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, _ *govmomi.Client) {
		src := newTestSource(t, cfg)

		require.NoError(t, src.ensureConnection(ctx))
		first := src.client
		require.NotNil(t, first)

		// A valid session is reused, so no second session is opened.
		require.NoError(t, src.ensureConnection(ctx))
		assert.Same(t, first, src.client)

		// After the session ended, a new one is opened.
		require.NoError(t, src.sessions.Logout(ctx))
		require.NoError(t, src.ensureConnection(ctx))
		assert.NotSame(t, first, src.client)
	})
}

func TestLookup(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, client *govmomi.Client) {
		src := startSource(t, cfg)
		vm := findVM(ctx, t, client, clusterVM)

		waitFound(t, src, clusterVM)

		// Keys are not case sensitive.
		result, found, err := src.Lookup(ctx, strings.ToUpper(clusterVM))
		require.NoError(t, err)
		require.True(t, found)
		fields, ok := result.(map[string]any)
		require.True(t, ok)

		assert.Equal(t, vm.Name, fields[fieldVMName])
		assert.Equal(t, vm.Config.InstanceUuid, fields[fieldVMID])
		assert.NotEmpty(t, fields[fieldHostName])
		assert.NotEmpty(t, fields[fieldClusterName])
		assert.Equal(t, "DC0", fields[fieldDatacenterName])
		assert.NotEmpty(t, fields[fieldResourcePool])

		// The instance UUID is a result field, not a lookup key.
		_, found, err = src.Lookup(ctx, vm.Config.InstanceUuid)
		require.NoError(t, err)
		assert.False(t, found)

		// An unknown key is not an error.
		_, found, err = src.Lookup(ctx, "no-such-vm")
		require.NoError(t, err)
		assert.False(t, found)
	})
}

func TestLookupStandaloneHost(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, client *govmomi.Client) {
		src := startSource(t, cfg)
		vm := findVM(ctx, t, client, standaloneVM)

		waitFound(t, src, standaloneVM)
		result, found, err := src.Lookup(ctx, vm.Name)
		require.NoError(t, err)
		require.True(t, found)
		fields, ok := result.(map[string]any)
		require.True(t, ok)

		// A host outside a cluster has no cluster, and the field is left out.
		assert.Equal(t, "DC0_H0", fields[fieldHostName])
		assert.Equal(t, "DC0", fields[fieldDatacenterName])
		assert.NotContains(t, fields, fieldClusterName)
	})
}

func TestLookupSeveralDatacenters(t *testing.T) {
	model := simulator.VPX()
	model.Datacenter = 2

	runSimulatorWith(t, model, func(ctx context.Context, cfg *Config, _ *govmomi.Client) {
		src := startSource(t, cfg)

		for name, datacenter := range map[string]string{"DC0_C0_RP0_VM0": "DC0", "DC1_C0_RP0_VM0": "DC1"} {
			waitFound(t, src, name)
			result, _, err := src.Lookup(ctx, name)
			require.NoError(t, err)
			fields, ok := result.(map[string]any)
			require.True(t, ok)
			assert.Equal(t, datacenter, fields[fieldDatacenterName], name)
		}
	})
}

func TestTemplatesAreSkipped(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, client *govmomi.Client) {
		vm := findVM(ctx, t, client, clusterVM)
		obj := object.NewVirtualMachine(client.Client, vm.Self)
		task, err := obj.PowerOff(ctx)
		require.NoError(t, err)
		require.NoError(t, task.Wait(ctx))
		require.NoError(t, obj.MarkAsTemplate(ctx))

		src := startSource(t, cfg)
		waitFound(t, src, standaloneVM)

		_, found, err := src.Lookup(ctx, clusterVM)
		require.NoError(t, err)
		assert.False(t, found, "a template must not be in the inventory")
	})
}

func TestInventoryChangeIsPickedUp(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, client *govmomi.Client) {
		cfg.MinRefreshInterval = 10 * time.Millisecond
		src := startSource(t, cfg)
		waitFound(t, src, clusterVM)

		vm := findVM(ctx, t, client, clusterVM)
		task, err := object.NewVirtualMachine(client.Client, vm.Self).Rename(ctx, "renamed-vm")
		require.NoError(t, err)
		require.NoError(t, task.Wait(ctx))

		waitFound(t, src, "renamed-vm")
		_, found, err := src.Lookup(ctx, clusterVM)
		require.NoError(t, err)
		assert.False(t, found, "the old name must be gone")
	})
}

func TestDeletedVMIsRemoved(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, client *govmomi.Client) {
		cfg.MinRefreshInterval = 10 * time.Millisecond
		src := startSource(t, cfg)
		waitFound(t, src, clusterVM)

		vm := findVM(ctx, t, client, clusterVM)
		obj := object.NewVirtualMachine(client.Client, vm.Self)
		task, err := obj.PowerOff(ctx)
		require.NoError(t, err)
		require.NoError(t, task.Wait(ctx))
		task, err = obj.Destroy(ctx)
		require.NoError(t, err)
		require.NoError(t, task.Wait(ctx))

		require.Eventually(t, func() bool {
			_, found, _ := src.Lookup(ctx, clusterVM)
			return !found
		}, 10*time.Second, 20*time.Millisecond)
	})
}

func TestStartRetriesUntilVCenterIsAvailable(t *testing.T) {
	runSimulator(t, func(_ context.Context, cfg *Config, _ *govmomi.Client) {
		target, err := url.Parse(cfg.Endpoint)
		require.NoError(t, err)
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}

		// The first requests fail, as if vCenter were still starting.
		var requests atomic.Int32
		gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) <= 3 {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			proxy.ServeHTTP(w, r)
		}))
		t.Cleanup(gate.Close)

		cfg.Endpoint = gate.URL
		cfg.TLS = configtls.ClientConfig{}
		src := startSource(t, cfg)

		waitFound(t, src, clusterVM)
		assert.Greater(t, requests.Load(), int32(3))
	})
}

// newTestSource creates a source that retries quickly.
func newTestSource(t *testing.T, cfg *Config) *vcenterSource {
	t.Helper()
	src, err := createSource(t.Context(), lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}, cfg)
	require.NoError(t, err)
	vs, ok := src.(*vcenterSource)
	require.True(t, ok)
	vs.logger = zaptest.NewLogger(t)
	vs.initialRetryDelay = 10 * time.Millisecond
	vs.maxRetryDelay = 50 * time.Millisecond
	return vs
}

// startSource starts a source and stops it when the test ends.
func startSource(t *testing.T, cfg *Config) *vcenterSource {
	t.Helper()
	src := newTestSource(t, cfg)
	require.NoError(t, src.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, src.Shutdown(t.Context())) })
	return src
}

// waitFound waits until the source can find key.
func waitFound(t *testing.T, src *vcenterSource, key string) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, found, err := src.Lookup(t.Context(), key)
		return err == nil && found
	}, 20*time.Second, 20*time.Millisecond, "the source did not find %q", key)
}

// findVM returns a virtual machine of the simulated inventory by name.
func findVM(ctx context.Context, t *testing.T, client *govmomi.Client, name string) mo.VirtualMachine {
	t.Helper()
	finder := find.NewFinder(client.Client)
	dc, err := finder.DefaultDatacenter(ctx)
	require.NoError(t, err)
	finder.SetDatacenter(dc)
	found, err := finder.VirtualMachine(ctx, name)
	require.NoError(t, err)

	var vm mo.VirtualMachine
	require.NoError(t, found.Properties(ctx, found.Reference(), []string{"name", "config.instanceUuid"}, &vm))
	require.NotNil(t, vm.Config)
	return vm
}

// runSimulator starts a simulated vCenter and calls fn with a config pointing at it.
func runSimulator(t *testing.T, fn func(ctx context.Context, cfg *Config, client *govmomi.Client)) {
	t.Helper()
	runSimulatorWith(t, simulator.VPX(), fn)
}

func runSimulatorWith(t *testing.T, model *simulator.Model, fn func(ctx context.Context, cfg *Config, client *govmomi.Client)) {
	t.Helper()

	require.NoError(t, model.Create())
	t.Cleanup(model.Remove)

	server := model.Service.NewServer()
	t.Cleanup(server.Close)

	password, _ := server.URL.User.Password()
	endpoint := url.URL{Scheme: server.URL.Scheme, Host: server.URL.Host}
	cfg := &Config{
		Endpoint:           endpoint.String(),
		Username:           server.URL.User.Username(),
		Password:           configopaque.String(password),
		TLS:                configtls.ClientConfig{Insecure: true},
		MinRefreshInterval: time.Second,
		Timeout:            10 * time.Second,
	}

	client, err := govmomi.NewClient(t.Context(), server.URL, true)
	require.NoError(t, err)
	// Best effort: the simulator is torn down right after, so a failed logout does not matter.
	t.Cleanup(func() { _ = client.Logout(t.Context()) })

	fn(t.Context(), cfg, client)
}
