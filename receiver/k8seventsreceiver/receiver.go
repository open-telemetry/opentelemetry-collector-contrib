// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8seventsreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8seventsreceiver"

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiWatch "k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/k8sleaderelector"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/ttlmap"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory"
	watchobserver "github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory/watch"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8seventsreceiver/internal/metadata"
)

// dedupEntryTTLBuffer is added to dedup_interval to derive how long a per-UID
// dedup entry is retained in the cache. The TTL is reset on every emit, so an
// entry only gets evicted after dedup_interval+buffer of no emits for that UID.
// The buffer keeps state alive slightly longer than the throttle window so a
// UID being actively throttled is not evicted mid-window.
const dedupEntryTTLBuffer = 5 * time.Minute

type k8seventsReceiver struct {
	config          *Config
	settings        receiver.Settings
	logsConsumer    consumer.Logs
	stopperChanList []chan struct{}
	startTime       time.Time
	ctx             context.Context
	cancel          context.CancelFunc
	obsrecv         *receiverhelper.ObsReport
	telemetry       *metadata.TelemetryBuilder
	mu              sync.Mutex
	client          dynamic.Interface
	host            component.Host
	storageClient   storage.Client
	wg              sync.WaitGroup
	// dedupCache holds the last-emit time per Event UID. nil unless dedup_interval > 0.
	dedupCache *ttlmap.TTLMap
	stopped    bool
}

// newReceiver creates the Kubernetes events receiver with the given configuration.
func newReceiver(
	set receiver.Settings,
	config *Config,
	consumer consumer.Logs,
) (receiver.Logs, error) {
	transport := "http"

	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             set.ID,
		Transport:              transport,
		ReceiverCreateSettings: set,
	})
	if err != nil {
		return nil, err
	}

	telemetry, err := metadata.NewTelemetryBuilder(set.TelemetrySettings)
	if err != nil {
		return nil, err
	}

	return &k8seventsReceiver{
		settings:     set,
		config:       config,
		logsConsumer: consumer,
		startTime:    time.Now(),
		obsrecv:      obsrecv,
		telemetry:    telemetry,
	}, nil
}

func (kr *k8seventsReceiver) Start(ctx context.Context, host component.Host) error {
	kr.ctx, kr.cancel = context.WithCancel(ctx)

	if kr.config.DedupInterval > 0 {
		kr.settings.Logger.Info("dedup_interval enabled",
			zap.Duration("dedup_interval", kr.config.DedupInterval),
			zap.Duration("entry_ttl", kr.config.DedupInterval+dedupEntryTTLBuffer))
	} else if kr.config.DedupInterval < 0 {
		kr.settings.Logger.Info("dedup_interval is negative; dropping all MODIFIED watch events")
	}

	client, err := kr.config.getDynamicClient()
	if err != nil {
		return err
	}
	kr.client = client
	kr.host = host

	if kr.config.K8sLeaderElector != nil {
		// Only the leader opens storage: replicas sharing a volume use the same
		// storage file, and a standby cannot open it while the leader holds it.
		// See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/54268.
		if kr.config.Storage != nil {
			if _, storageErr := getStorageExtension(host, kr.config.Storage); storageErr != nil {
				return fmt.Errorf("failed to get storage client: %w", storageErr)
			}
		}
		k8sLeaderElector := host.GetExtensions()[*kr.config.K8sLeaderElector]
		if k8sLeaderElector == nil {
			return fmt.Errorf("unknown k8s leader elector %q", kr.config.K8sLeaderElector)
		}

		elector, ok := k8sLeaderElector.(k8sleaderelector.LeaderElection)
		if !ok {
			return fmt.Errorf("the extension %T does not implement k8sleaderelector.LeaderElection", k8sLeaderElector)
		}

		kr.settings.Logger.Info("registering the receiver in leader election")

		// Register callbacks with the leader elector extension. These callbacks remain active
		// for the lifetime of the receiver, allowing it to restart when leadership is regained.
		elector.SetCallBackFuncs(
			func(ctx context.Context) {
				kr.mu.Lock()
				if kr.stopped {
					kr.mu.Unlock()
					return
				}
				cctx, cancel := context.WithCancel(ctx)
				kr.cancel = cancel
				kr.ctx = cctx
				kr.mu.Unlock()
				if storageErr := kr.openStorage(cctx); storageErr != nil {
					kr.settings.Logger.Error("failed to get storage client, watching without a checkpoint", zap.Error(storageErr))
				}
				kr.settings.Logger.Info("Events Receiver started as leader")
				kr.startWatchers()
			},
			func() {
				// Tear down watches on leader loss so a leadership regain
				// can restart cleanly. Storage is closed so the next leader can open it;
				// telemetry stays open.
				kr.settings.Logger.Info("no longer leader, stopping")
				kr.stopWatches()
				kr.closeStorage(context.Background())
			},
		)
		return nil
	}

	if err := kr.openStorage(ctx); err != nil {
		return fmt.Errorf("failed to get storage client: %w", err)
	}

	// No leader election: start immediately.
	kr.settings.Logger.Info("starting to watch namespaces for the events.")
	kr.startWatchers()
	return nil
}

func (kr *k8seventsReceiver) Shutdown(ctx context.Context) error {
	kr.mu.Lock()
	kr.stopped = true
	kr.mu.Unlock()

	kr.stopWatches()
	kr.closeStorage(ctx)

	if kr.telemetry != nil {
		kr.telemetry.Shutdown()
	}
	return nil
}

// stopWatches tears down the current leader term: cancels the term context,
// closes stopper channels, waits for watcher goroutines to exit, and clears the dedup cache.
// It leaves storageClient and telemetry intact so leadership regain can resume cleanly.
func (kr *k8seventsReceiver) stopWatches() {
	kr.mu.Lock()
	cancel := kr.cancel
	kr.cancel = nil
	kr.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	kr.mu.Lock()
	for _, stopperChan := range kr.stopperChanList {
		close(stopperChan)
	}
	kr.stopperChanList = nil
	kr.mu.Unlock()
	kr.wg.Wait()

	kr.mu.Lock()
	if kr.dedupCache != nil {
		kr.dedupCache.Shutdown()
		kr.dedupCache = nil
	}
	kr.mu.Unlock()
}

// openStorage opens the storage client when storage is configured. A client
// opened after Shutdown is closed instead of kept.
func (kr *k8seventsReceiver) openStorage(ctx context.Context) error {
	if kr.config.Storage == nil {
		return nil
	}
	storageClient, err := getStorageClient(ctx, kr.host, kr.config.Storage, kr.settings.ID)
	if err != nil {
		return err
	}

	kr.mu.Lock()
	defer kr.mu.Unlock()
	if kr.stopped {
		if closeErr := storageClient.Close(ctx); closeErr != nil {
			kr.settings.Logger.Error("failed to close storage client", zap.Error(closeErr))
		}
		return nil
	}
	kr.storageClient = storageClient
	return nil
}

// closeStorage closes the storage client, if open.
func (kr *k8seventsReceiver) closeStorage(ctx context.Context) {
	kr.mu.Lock()
	storageClient := kr.storageClient
	kr.storageClient = nil
	kr.mu.Unlock()

	if storageClient == nil {
		return
	}
	if err := storageClient.Close(ctx); err != nil {
		kr.settings.Logger.Error("failed to close storage client", zap.Error(err))
	}
}

// startWatchers creates and starts the k8sinventory watch observer
func (kr *k8seventsReceiver) startWatchers() {
	kr.initDedupCache()

	kr.mu.Lock()
	storageClient := kr.storageClient
	kr.mu.Unlock()

	// Events GVR (GroupVersionResource)
	eventsGVR := schema.GroupVersionResource{
		Group:    "",
		Version:  "v1",
		Resource: "events",
	}

	namespaces := kr.config.Namespaces
	if len(namespaces) == 0 {
		namespaces = []string{""} // Empty string means all namespaces
	}

	observer, err := watchobserver.New(
		kr.client,
		watchobserver.Config{
			Config: k8sinventory.Config{
				Gvr:        eventsGVR,
				Namespaces: namespaces,
			},
			IncludeInitialState: false,                                               // Don't send initial state, only new events
			Exclude:             map[apiWatch.EventType]bool{apiWatch.Deleted: true}, // Skip DELETED events (matches old Informer behavior)
		},
		kr.settings.Logger,
		storageClient,
		func(event *apiWatch.Event) {
			// The k8sinventory watch observer uses dynamic client which returns unstructured objects
			// We need to convert them to corev1.Event
			unstructuredObj, ok := event.Object.(*unstructured.Unstructured)
			if !ok {
				kr.settings.Logger.Warn("Received non-Unstructured object from watch",
					zap.String("type", fmt.Sprintf("%T", event.Object)))
				return
			}

			// Convert unstructured to corev1.Event
			ev := &corev1.Event{}
			err := runtime.DefaultUnstructuredConverter.FromUnstructured(unstructuredObj.Object, ev)
			if err != nil {
				kr.settings.Logger.Error("Failed to convert unstructured object to Event",
					zap.Error(err))
				return
			}

			kr.handleEvent(ev, event.Type)
		},
	)
	if err != nil {
		kr.settings.Logger.Error("Failed to create watch observer", zap.Error(err))
		return
	}

	stopperChan, err := observer.Start(kr.ctx, &kr.wg)
	if err != nil {
		kr.settings.Logger.Error("Failed to start watch observer", zap.Error(err))
		return
	}
	kr.mu.Lock()
	kr.stopperChanList = append(kr.stopperChanList, stopperChan)
	kr.mu.Unlock()
}

// handleEvent always emits ADDED; MODIFIED is gated by dedup_interval.
// The dedup cache is seeded lazily on the first MODIFIED for a UID.
func (kr *k8seventsReceiver) handleEvent(ev *corev1.Event, watchType apiWatch.EventType) {
	if !kr.allowEvent(ev) {
		return
	}

	if watchType == apiWatch.Modified && !kr.shouldEmitModified(ev) {
		kr.telemetry.K8sEventsModifiedFiltered.Add(kr.ctx, 1)
		return
	}

	ld := k8sEventToLogData(kr.settings.Logger, ev, kr.settings.BuildInfo.Version)
	ctx := kr.obsrecv.StartLogsOp(kr.ctx)
	consumerErr := kr.logsConsumer.ConsumeLogs(ctx, ld)
	kr.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 1, consumerErr)
}

// initDedupCache lazily (re)builds the dedup cache when dedup_interval is set.
// No-op when the cache is already alive, so it is safe on every leader regain.
func (kr *k8seventsReceiver) initDedupCache() {
	if kr.config.DedupInterval <= 0 || kr.dedupCache != nil {
		return
	}
	// Entry TTL is derived from dedup_interval so it always outlives the
	// throttle window; see dedupEntryTTLBuffer.
	entryTTL := kr.config.DedupInterval + dedupEntryTTLBuffer
	// Sweep at half the TTL, capped at 60s and floored at 1s (sub-second TTLs
	// would otherwise collapse to a 0s ticker).
	entryTTLSeconds := max(int64(entryTTL/time.Second), 1)
	sweepInterval := min(max(entryTTLSeconds/2, 1), 60)
	kr.dedupCache = ttlmap.New(sweepInterval, entryTTLSeconds, make(chan struct{}))
	kr.dedupCache.Start()
}

func (kr *k8seventsReceiver) shouldEmitModified(ev *corev1.Event) bool {
	interval := kr.config.DedupInterval
	if interval == 0 {
		return true
	}
	if interval < 0 {
		return false
	}

	uid := string(ev.UID)
	val := kr.dedupCache.Get(uid)
	if val == nil {
		// First MODIFIED for this UID (or evicted past the entry TTL): seed and emit.
		kr.dedupCache.Put(uid, time.Now())
		return true
	}

	if time.Since(val.(time.Time)) < interval {
		return false
	}
	kr.dedupCache.Put(uid, time.Now())
	return true
}

// Allow events with eventTimestamp(EventTime/LastTimestamp/FirstTimestamp)
// not older than the receiver start time so that
// event flood can be avoided upon startup.
func (kr *k8seventsReceiver) allowEvent(ev *corev1.Event) bool {
	eventTimestamp := k8sinventory.GetEventTimestamp(ev)
	if eventTimestamp.IsZero() {
		return false
	}
	// With storage, the persisted resourceVersion decides where the watch
	// resumes, so Events replayed from it predate startTime and must be kept.
	if kr.storageClient != nil {
		return true
	}
	return !eventTimestamp.Before(kr.startTime)
}

func getStorageClient(ctx context.Context, host component.Host, storageID *component.ID, componentID component.ID) (storage.Client, error) {
	if storageID == nil {
		return storage.NewNopClient(), nil
	}

	storageExtension, err := getStorageExtension(host, storageID)
	if err != nil {
		return nil, err
	}

	// Make storage immune to component renames that add underscores to the component type.
	// This is a workaround for https://github.com/open-telemetry/opentelemetry-collector/issues/14988.
	normalizedComponentType := strings.ReplaceAll(componentID.Type().String(), "_", "")
	normalizedComponentID := component.MustNewIDWithName(normalizedComponentType, componentID.Name())
	return storageExtension.GetClient(ctx, component.KindReceiver, normalizedComponentID, "")
}

func getStorageExtension(host component.Host, storageID *component.ID) (storage.Extension, error) {
	extension, ok := host.GetExtensions()[*storageID]
	if !ok {
		return nil, fmt.Errorf("storage extension '%s' not found", storageID)
	}

	storageExtension, ok := extension.(storage.Extension)
	if !ok {
		return nil, fmt.Errorf("non-storage extension '%s' found", storageID)
	}
	return storageExtension, nil
}
