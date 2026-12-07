// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package drainprocessor

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension/xextension/storage"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/storagetest"
)

type gatedStorage struct {
	storage.Extension
	entered, canceled, release, closed chan struct{}
	setOnce, closeOnce                 sync.Once
}

func (s *gatedStorage) GetClient(ctx context.Context, kind component.Kind, id component.ID, name string) (storage.Client, error) {
	client, err := s.Extension.GetClient(ctx, kind, id, name)
	if err != nil {
		return nil, err
	}
	return &gatedClient{Client: client, gate: s}, nil
}

type gatedClient struct {
	storage.Client
	gate *gatedStorage
}

func (c *gatedClient) Set(ctx context.Context, key string, value []byte) error {
	first := false
	c.gate.setOnce.Do(func() { first = true })
	if first {
		close(c.gate.entered)
		select {
		case <-ctx.Done():
			close(c.gate.canceled)
			<-c.gate.release
		case <-c.gate.release:
		}
	}
	return c.Client.Set(ctx, key, value)
}

func (c *gatedClient) Close(ctx context.Context) error {
	c.gate.closeOnce.Do(func() { close(c.gate.closed) })
	return c.Client.Close(ctx)
}

func TestShutdownWaitsForPeriodicSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		id := storagetest.NewStorageID("test")
		ext := &gatedStorage{
			Extension: storagetest.NewInMemoryStorageExtension("test"),
			entered:   make(chan struct{}), canceled: make(chan struct{}),
			release: make(chan struct{}), closed: make(chan struct{}),
		}
		var once sync.Once
		release := func() { once.Do(func() { close(ext.release) }) }
		cfg := createDefaultConfig().(*Config)
		cfg.Storage = &id
		cfg.SaveInterval = time.Millisecond
		p := newManualProcessor(t, cfg)
		require.NoError(t, p.Start(ctx, storagetest.NewStorageHost().WithExtension(id, ext)))
		defer func() {
			release()
			p.stopSave()
			<-p.saveDone
		}()
		select {
		case <-ext.entered:
		case <-ctx.Done():
			t.Fatal("periodic save did not start")
		}
		done := make(chan error, 1)
		go func() { done <- p.Shutdown(ctx) }()
		select {
		case <-ext.canceled:
		case <-ctx.Done():
			t.Fatal("worker did not observe shutdown")
		}
		synctest.Wait()
		select {
		case <-ext.closed:
			t.Error("storage closed before the periodic save completed")
		default:
		}
		var shutdownErr error
		returnedEarly := false
		select {
		case shutdownErr = <-done:
			returnedEarly = true
			t.Error("shutdown returned before the periodic save completed")
		default:
		}
		release()
		if !returnedEarly {
			select {
			case shutdownErr = <-done:
			case <-ctx.Done():
				t.Fatal("shutdown did not finish")
			}
		}
		require.NoError(t, shutdownErr)
	})
}

type errorClient struct {
	storage.Client
	setErr, closeErr error
}

func (c *errorClient) Set(context.Context, string, []byte) error { return c.setErr }
func (c *errorClient) Close(context.Context) error               { return c.closeErr }

func TestShutdownAggregatesStorageErrors(t *testing.T) {
	setErr, closeErr := errors.New("set failed"), errors.New("close failed")
	p := newManualProcessor(t, createDefaultConfig().(*Config))
	p.storageClient = &errorClient{setErr: setErr, closeErr: closeErr}
	err := p.Shutdown(t.Context())
	require.ErrorIs(t, err, setErr)
	require.ErrorIs(t, err, closeErr)
}

func TestShutdownBeforeFirstTick(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Storage = storageID()
	cfg.SaveInterval = time.Hour
	p := newManualProcessor(t, cfg)
	require.NoError(t, p.Start(t.Context(), fileBackedStorageHost(t)))
	require.NoError(t, p.Shutdown(t.Context()))
}

func TestShutdownDeadlineDuringPeriodicSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		id := storagetest.NewStorageID("test")
		ext := &gatedStorage{
			Extension: storagetest.NewInMemoryStorageExtension("test"),
			entered:   make(chan struct{}), canceled: make(chan struct{}),
			release: make(chan struct{}), closed: make(chan struct{}),
		}
		var once sync.Once
		release := func() { once.Do(func() { close(ext.release) }) }
		cfg := createDefaultConfig().(*Config)
		cfg.Storage = &id
		cfg.SaveInterval = time.Millisecond
		p := newManualProcessor(t, cfg)
		require.NoError(t, p.Start(t.Context(), storagetest.NewStorageHost().WithExtension(id, ext)))
		defer func() {
			release()
			p.stopSave()
			<-p.saveDone
		}()
		<-ext.entered
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- p.Shutdown(ctx) }()
		<-ext.canceled
		<-ctx.Done()
		synctest.Wait()
		returned := false
		select {
		case err := <-done:
			returned = true
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("shutdown error = %v, want deadline exceeded", err)
			}
		default:
			t.Error("shutdown did not return when its deadline expired")
		}
		select {
		case <-ext.closed:
			t.Error("storage closed while periodic save was blocked")
		default:
		}
		release()
		if !returned {
			if err := <-done; err != nil {
				t.Errorf("shutdown after release: %v", err)
			}
		}
		<-p.saveDone
	})
}
