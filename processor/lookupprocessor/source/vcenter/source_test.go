// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package vcenter

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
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
	"github.com/vmware/govmomi/vim25/types"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtls"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"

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
	assert.False(t, cfg.WaitForMetadata)
	assert.Equal(t, 30*time.Second, cfg.WaitForMetadataTimeout)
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
		{name: "credentials in endpoint", mutate: func(c *Config) { c.Endpoint = "https://user:secret@vcenter" }, wantErr: "must not contain credentials"},
		{name: "bad wait timeout", mutate: func(c *Config) { c.WaitForMetadata = true; c.WaitForMetadataTimeout = 0 }, wantErr: "wait_for_metadata_timeout"},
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

func TestAmbiguousKeysAreDropped(t *testing.T) {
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
	assert.Equal(t, []string{"shared"}, snap.ambiguousExamples)
}

func TestAddVMKeys(t *testing.T) {
	vm := func(name, guestHost string) *mo.VirtualMachine {
		return &mo.VirtualMachine{
			ManagedEntity: mo.ManagedEntity{Name: name},
			Guest:         &types.GuestInfo{HostName: guestHost},
		}
	}

	b := newSnapshotBuilder()
	addVM(b, vm("web-vm", "Web-01.corp.example.com"), nil, "dc")
	addVM(b, vm("db-vm", "db-01.corp.example.com"), nil, "dc")
	snap := b.build()

	// The VM is found by its name and by its guest host name, in any case.
	for _, key := range []string{"web-vm", "WEB-01.CORP.EXAMPLE.COM"} {
		require.Contains(t, snap.byKey, normalizeKey(key), key)
		assert.Equal(t, "web-vm", snap.byKey[normalizeKey(key)].fields[fieldVMName])
	}
	assert.Equal(t, "db-vm", snap.byKey["db-01.corp.example.com"].fields[fieldVMName])
	assert.NotContains(t, snap.byKey, "web-01", "a short host name is not a key")
}

func TestBuildEntryResourcePool(t *testing.T) {
	pool := types.ManagedObjectReference{Type: "ResourcePool", Value: "pool-1"}
	vApp := types.ManagedObjectReference{Type: "VirtualApp", Value: "app-1"}
	byRef := map[types.ManagedObjectReference]mo.ManagedEntity{
		pool: {Name: "gold"},
		vApp: {Name: "billing-app"},
	}

	for name, tt := range map[string]struct {
		ref  *types.ManagedObjectReference
		want any
	}{
		"resource pool": {ref: &pool, want: "gold"},
		"vApp":          {ref: &vApp, want: nil},
		"none":          {ref: nil, want: nil},
	} {
		t.Run(name, func(t *testing.T) {
			vm := &mo.VirtualMachine{ResourcePool: tt.ref}
			vm.Name = "vm"
			got := buildEntry(vm, byRef, "dc").fields[fieldResourcePool]
			assert.Equal(t, tt.want, got)
		})
	}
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

func TestWaitForMetadataBlocksStartUntilLoaded(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, _ *govmomi.Client) {
		cfg.WaitForMetadata = true
		cfg.WaitForMetadataTimeout = 10 * time.Second
		src := newTestSource(t, cfg)
		require.NoError(t, src.Start(ctx, componenttest.NewNopHost()))
		t.Cleanup(func() { require.NoError(t, src.Shutdown(ctx)) })

		// No waiting is needed: the inventory is there when Start returns.
		_, found, err := src.Lookup(ctx, clusterVM)
		require.NoError(t, err)
		assert.True(t, found)
	})
}

func TestWaitForMetadataFailsStartWhenNotLoaded(t *testing.T) {
	src := newTestSource(t, &Config{
		Endpoint:               "http://127.0.0.1:1",
		Username:               "user",
		Password:               "pass",
		MinRefreshInterval:     time.Second,
		Timeout:                time.Second,
		WaitForMetadata:        true,
		WaitForMetadataTimeout: 500 * time.Millisecond,
	})

	err := src.Start(t.Context(), componenttest.NewNopHost())
	require.ErrorContains(t, err, "was not loaded within 500ms")
	require.ErrorContains(t, err, "failed to connect to vCenter", "the reason is part of the error")

	// The background goroutine is stopped, so another Shutdown has nothing left to do.
	require.NoError(t, src.Shutdown(t.Context()))
}

func TestWarnsWhenEndpointIsHTTP(t *testing.T) {
	for endpoint, wantWarning := range map[string]bool{
		"http://127.0.0.1:1":  true,
		"https://127.0.0.1:1": false,
	} {
		core, logs := observer.New(zap.WarnLevel)
		src := newTestSource(t, &Config{
			Endpoint:           endpoint,
			Username:           "user",
			Password:           "pass",
			MinRefreshInterval: time.Second,
			Timeout:            time.Second,
		})
		src.logger = zap.New(core)

		require.NoError(t, src.Start(t.Context(), componenttest.NewNopHost()))
		require.NoError(t, src.Shutdown(t.Context()))

		var warned bool
		for _, entry := range logs.All() {
			warned = warned || strings.Contains(entry.Message, "uses http")
		}
		assert.Equal(t, wantWarning, warned, endpoint)
	}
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

func TestVMsWithTheSameNameAreNotFound(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, client *govmomi.Client) {
		// Two VMs can share a name when they are in different folders. Move one into
		// a new folder and give it the name of the other.
		first := findVM(ctx, t, client, clusterVM)
		second := findVM(ctx, t, client, standaloneVM)

		finder := find.NewFinder(client.Client)
		dc, err := finder.DefaultDatacenter(ctx)
		require.NoError(t, err)
		folders, err := dc.Folders(ctx)
		require.NoError(t, err)
		folder, err := folders.VmFolder.CreateFolder(ctx, "other-folder")
		require.NoError(t, err)

		secondVM := object.NewVirtualMachine(client.Client, second.Self)
		task, err := folder.MoveInto(ctx, []types.ManagedObjectReference{secondVM.Reference()})
		require.NoError(t, err)
		require.NoError(t, task.Wait(ctx))
		task, err = secondVM.Rename(ctx, first.Name)
		require.NoError(t, err)
		require.NoError(t, task.Wait(ctx))

		core, logs := observer.New(zap.InfoLevel)
		src := newTestSource(t, cfg)
		src.logger = zap.New(core)
		require.NoError(t, src.Start(ctx, componenttest.NewNopHost()))
		t.Cleanup(func() { require.NoError(t, src.Shutdown(ctx)) })
		// Another VM of the simulator proves that the inventory was loaded.
		waitFound(t, src, "DC0_C0_RP0_VM1")

		// The shared name is reported once, at info level, when the inventory is first loaded.
		// The snapshot is published just before the message, so wait for the message itself.
		require.Eventually(t, func() bool {
			return logs.FilterMessage("loaded the vCenter inventory").Len() == 1
		}, 20*time.Second, 20*time.Millisecond, "the source did not log that it loaded the inventory")
		loaded := logs.FilterMessage("loaded the vCenter inventory").All()
		require.Len(t, loaded, 1)
		fields := loaded[0].ContextMap()
		assert.EqualValues(t, 1, fields["ambiguous_keys_skipped"])
		assert.Equal(t, []any{strings.ToLower(first.Name)}, fields["ambiguous_key_examples"])

		_, found, err := src.Lookup(ctx, first.Name)
		require.NoError(t, err)
		assert.False(t, found, "a name shared by two VMs must not match")
	})
}

func TestWatchSurvivesQuietPeriods(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, client *govmomi.Client) {
		cfg.MinRefreshInterval = 10 * time.Millisecond
		src := newTestSource(t, cfg)
		src.maxWatchWait = time.Second // every wait for changes ends after one second
		require.NoError(t, src.Start(ctx, componenttest.NewNopHost()))
		t.Cleanup(func() { require.NoError(t, src.Shutdown(ctx)) })
		waitFound(t, src, clusterVM)

		// Several waits end without a change. The inventory must stay as it is.
		require.Never(t, func() bool {
			_, found, _ := src.Lookup(ctx, clusterVM)
			return !found
		}, 2500*time.Millisecond, 50*time.Millisecond)

		vm := findVM(ctx, t, client, clusterVM)
		task, err := object.NewVirtualMachine(client.Client, vm.Self).Rename(ctx, "renamed-vm")
		require.NoError(t, err)
		require.NoError(t, task.Wait(ctx))
		waitFound(t, src, "renamed-vm")
	})
}

func TestFailedRefreshIsRetried(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, client *govmomi.Client) {
		g := newGate(t, cfg.Endpoint)
		cfg.Endpoint = g.url
		cfg.TLS = configtls.ClientConfig{}
		cfg.MinRefreshInterval = 10 * time.Millisecond
		src := startSource(t, cfg)
		waitFound(t, src, clusterVM)

		// vCenter reports a rename while reading the inventory fails.
		g.failRetrieve.Store(true)
		vm := findVM(ctx, t, client, clusterVM)
		task, err := object.NewVirtualMachine(client.Client, vm.Self).Rename(ctx, "renamed-vm")
		require.NoError(t, err)
		require.NoError(t, task.Wait(ctx))
		require.Never(t, func() bool {
			_, found, _ := src.Lookup(ctx, "renamed-vm")
			return found
		}, 300*time.Millisecond, 20*time.Millisecond, "the old inventory is used while reading fails")

		// vCenter reports the rename only once, so the source must load again by itself.
		g.failRetrieve.Store(false)
		waitFound(t, src, "renamed-vm")
	})
}

func TestShutdownDoesNotHangWhenVCenterStopsAnswering(t *testing.T) {
	runSimulator(t, func(ctx context.Context, cfg *Config, _ *govmomi.Client) {
		g := newGate(t, cfg.Endpoint)
		cfg.Endpoint = g.url
		cfg.TLS = configtls.ClientConfig{}
		src := newTestSource(t, cfg)
		src.cleanupTimeout = 200 * time.Millisecond
		// The simulator keeps a wait running until it ends, because the gate blocks the call that cancels it.
		src.maxWatchWait = time.Second
		require.NoError(t, src.Start(ctx, componenttest.NewNopHost()))
		waitFound(t, src, clusterVM)

		g.hang.Store(true)
		// Wait until the source is stuck on the silent vCenter.
		require.Eventually(t, func() bool { return g.hung.Load() > 0 }, 10*time.Second, 10*time.Millisecond)

		start := time.Now()
		_ = src.Shutdown(ctx) // the logout fails, which does not matter here
		assert.Less(t, time.Since(start), 3*time.Second)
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

// gate sits between a source and the simulator. It can make requests that read
// properties fail, or stop answering at all, as a vCenter in trouble would.
type gate struct {
	url          string
	failRetrieve atomic.Bool
	hang         atomic.Bool
	hung         atomic.Int32 // requests that were left unanswered
}

func newGate(t *testing.T, endpoint string) *gate {
	t.Helper()
	target, err := url.Parse(endpoint)
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}

	g := &gate{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			http.Error(w, readErr.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		switch {
		case g.hang.Load():
			g.hung.Add(1)
			<-r.Context().Done()
		case g.failRetrieve.Load() && bytes.Contains(body, []byte("<RetrieveProperties")):
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(server.CloseClientConnections)
	g.url = server.URL
	return g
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
