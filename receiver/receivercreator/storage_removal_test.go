// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package receivercreator

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension/xextension/storage"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer"
)

// fakeStorage keeps the data of each component in memory.
type fakeStorage struct {
	component.Component
	data   map[component.ID]map[string][]byte
	opened int
	closed int
}

func (f *fakeStorage) GetClient(_ context.Context, kind component.Kind, id component.ID, name string) (storage.Client, error) {
	if kind != component.KindReceiver || name != "" {
		return nil, errors.New("unexpected client")
	}
	if f.data[id] == nil {
		f.data[id] = map[string][]byte{}
	}
	f.opened++
	return &fakeClient{storage: f, data: f.data[id]}, nil
}

type fakeClient struct {
	storage.Client
	storage *fakeStorage
	data    map[string][]byte
}

func (c *fakeClient) Walk(_ context.Context, fn storage.WalkFunc) error {
	for key, value := range c.data {
		ops, err := fn(key, value)
		if err != nil {
			return err
		}
		for _, op := range ops {
			if op.Type == storage.Delete {
				delete(c.data, op.Key)
			}
		}
	}
	return nil
}

func (c *fakeClient) Close(context.Context) error {
	c.storage.closed++
	return nil
}

func TestRemoveStorageOnEndpointRemoval(t *testing.T) {
	storageID := component.MustNewIDWithName("file_storage", "logs")
	for _, test := range []struct {
		name      string
		enabled   bool
		config    userConfigMap
		extension component.Component
		removed   bool
	}{
		{
			name:      "enabled",
			enabled:   true,
			config:    userConfigMap{"storage": storageID.String()},
			extension: &fakeStorage{data: map[component.ID]map[string][]byte{}},
			removed:   true,
		},
		{
			name:      "disabled by default",
			config:    userConfigMap{"storage": storageID.String()},
			extension: &fakeStorage{data: map[component.ID]map[string][]byte{}},
		},
		{
			name:      "receiver without storage",
			enabled:   true,
			config:    userConfigMap{},
			extension: &fakeStorage{data: map[component.ID]map[string][]byte{}},
		},
		{
			name:      "extension that is not a storage extension",
			enabled:   true,
			config:    userConfigMap{"storage": storageID.String()},
			extension: struct{ component.Component }{},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, r := newOnChangeHandler(t, "with_endpoint", `type == "port"`, test.config)
			handler.config.RemoveStorageOnEndpointRemoval = test.enabled
			r.host.(*mockHost).extensions = map[component.ID]component.Component{storageID: test.extension}

			handler.OnAdd([]observer.Endpoint{portEndpoint})
			require.NoError(t, r.lastError)

			// A restart for a changed config keeps the data.
			handler.OnChange([]observer.Endpoint{changedPortEndpoint(func(e *observer.Endpoint, _ *observer.Port) { e.Target = "localhost:4321" })})
			require.NotSame(t, r.shutdownComponent, r.startedComponent)
			running := r.startedComponent.(*wrappedReceiver)
			stripped := withoutTypeUnderscores(running.id)
			clients := 1
			if stripped != running.id {
				clients = 2
			}
			fake, _ := test.extension.(*fakeStorage)
			if fake != nil {
				assert.Zero(t, fake.opened)
				fake.data[running.id] = map[string][]byte{"offset": []byte("1")}
				fake.data[stripped] = map[string][]byte{"offset": []byte("2")}
			}

			handler.OnRemove([]observer.Endpoint{portEndpoint})
			assert.Same(t, running, r.shutdownComponent)
			if fake == nil {
				return
			}
			if test.removed {
				assert.Empty(t, fake.data[running.id])
				assert.Empty(t, fake.data[stripped])
				assert.Equal(t, clients, fake.opened)
			} else {
				assert.Len(t, fake.data[running.id], 1)
				assert.Zero(t, fake.opened)
			}
			assert.Equal(t, fake.opened, fake.closed)
		})
	}
}

func TestWithoutTypeUnderscores(t *testing.T) {
	assert.Equal(t, component.MustNewIDWithName("filelog", "a/b"), withoutTypeUnderscores(component.MustNewIDWithName("file_log", "a/b")))
	assert.Equal(t, component.MustNewIDWithName("filelog", "a"), withoutTypeUnderscores(component.MustNewIDWithName("filelog", "a")))
}

func TestStorageID(t *testing.T) {
	id := component.MustNewIDWithName("file_storage", "logs")
	for _, test := range []struct {
		name  string
		value any
		ok    bool
	}{
		{name: "string", value: "file_storage/logs", ok: true},
		{name: "id", value: id, ok: true},
		{name: "pointer", value: &id, ok: true},
		{name: "nil pointer", value: (*component.ID)(nil)},
		{name: "empty", value: ""},
		{name: "invalid", value: "not a/valid/id"},
		{name: "missing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := map[string]any{}
			if test.value != nil {
				cfg["storage"] = test.value
			}
			got, ok := storageID(cfg)
			assert.Equal(t, test.ok, ok)
			if test.ok {
				assert.Equal(t, id, got)
			}
		})
	}
}
