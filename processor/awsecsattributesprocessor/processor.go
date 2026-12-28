// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsecsattributesprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/awsecsattributesprocessor"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/awsecsattributesprocessor/internal/metadata"
)

// metadataHTTPTimeout bounds calls to the per-container metadata endpoint.
const (
	metadataHTTPTimeout = 15 * time.Second

	// maxContainerMetadataResponseBytes bounds the size of a per-container metadata response.
	maxContainerMetadataResponseBytes = 1 << 20

	// failedFetchCooldown briefly suppresses repeated fetches for a container whose
	// metadata lookup failed, preventing a failing endpoint from being hammered on
	// every incoming telemetry record.
	failedFetchCooldown = 15 * time.Second
)

type coreOption func(*ecsCore)

// ecsCore holds the state and behavior shared by all four signal processors:
// the metadata cache, the Docker/ECS sync machinery, and the resource enrichment
// logic. Each signal processor embeds a *ecsCore and adds its typed Consume method.
type ecsCore struct {
	sync.RWMutex
	// syncMu serializes metadata fetches so concurrent syncs don't request the same container.
	syncMu sync.Mutex

	cfg         *Config
	logger      *zap.Logger
	endpoints   endpointsFn
	httpClient  *http.Client
	validateURL func(string) error
	now         func() time.Time

	// attrExpressions holds the compiled cfg.Attributes patterns, used by
	// allowAttr to filter the enrichment attributes.
	attrExpressions []*regexp.Regexp

	// newDockerClient creates the Docker client used for container discovery and
	// event subscription. It is a field so tests can substitute a fake.
	newDockerClient func() (*client.Client, error)

	// metadata is the container-ID keyed cache of pre-built enrichment
	// attributes. Storing pcommon.Map (already filtered by allowAttr) lets the
	// enrichment hot path copy values directly instead of re-flattening and
	// stringifying the metadata on every telemetry item.
	metadata map[string]pcommon.Map
	// failedUntil records a brief negative-cache deadline for containers whose
	// metadata fetch failed.
	failedUntil map[string]time.Time
	// metadataAge tracks when the cache was last evicted of stale entries.
	metadataAge time.Time

	// dockerClient is retained only when the daemon answered Ping, so it can be
	// closed on shutdown.
	dockerClient *client.Client

	stop chan struct{}
}

func newCore(logger *zap.Logger, cfg *Config, endpoints endpointsFn, opts ...coreOption) (*ecsCore, error) {
	attrExpressions := make([]*regexp.Regexp, 0, len(cfg.Attributes))
	for _, expr := range cfg.Attributes {
		re, err := regexp.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("invalid expression found under attributes pattern %s - %w", expr, err)
		}
		attrExpressions = append(attrExpressions, re)
	}

	c := &ecsCore{
		cfg:             cfg,
		logger:          logger,
		endpoints:       endpoints,
		httpClient:      newMetadataHTTPClient(metadataHTTPTimeout),
		validateURL:     validateMetadataURL,
		now:             time.Now,
		attrExpressions: attrExpressions,
		newDockerClient: func() (*client.Client, error) {
			return client.New(client.WithHostFromEnv())
		},
		metadata:    make(map[string]pcommon.Map),
		failedUntil: make(map[string]time.Time),
		metadataAge: time.Now(),
		stop:        make(chan struct{}),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

// allowAttr reports whether the attribute key matches any configured pattern.
// When no patterns are configured, all attributes are allowed.
func (e *ecsCore) allowAttr(k string) bool {
	if len(e.attrExpressions) == 0 {
		return true
	}

	for _, re := range e.attrExpressions {
		if re.MatchString(k) {
			return true
		}
	}
	return false
}

// Capabilities reports that the processor mutates resource attributes.
func (*ecsCore) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: true}
}

// Start initializes the Docker client (when reachable), performs an initial
// metadata sync, and launches the background sync goroutine.
func (e *ecsCore) Start(ctx context.Context, _ component.Host) error {
	var eventsClient *client.Client
	if cli, err := e.newDockerClient(); err != nil {
		if !isDockerClientCreationRecoverable(err) {
			return fmt.Errorf("failed to initialize Docker API client: %w", err)
		}
		e.logger.Warn("failed to initialize Docker API client; using ECS task metadata when available", zap.Error(err))
	} else {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, pingErr := cli.Ping(pingCtx, client.PingOptions{})
		cancel()
		if pingErr != nil {
			e.logger.Debug("docker daemon unreachable; skipping Docker events", zap.Error(pingErr))
			_ = cli.Close()
		} else {
			e.dockerClient = cli
			eventsClient = cli
		}
	}

	if err := e.runsync(ctx); err != nil {
		e.logger.Error("failed to sync metadata", zap.Error(err))
		return err
	}

	startDockerMetadataSync(e.logger, eventsClient, e.stop, func() error {
		return e.runsync(context.Background())
	})
	return nil
}

// Shutdown stops the background sync goroutine and closes the Docker client.
func (e *ecsCore) Shutdown(context.Context) error {
	close(e.stop)
	if e.dockerClient != nil {
		_ = e.dockerClient.Close()
	}
	return nil
}

// get returns the cached enrichment attributes for key, triggering a sync if the
// key is absent and not currently in negative-cache cooldown.
func (e *ecsCore) get(ctx context.Context, key string) (pcommon.Map, error) {
	e.RLock()
	val, ok := e.metadata[key]
	if !ok {
		if until, failed := e.failedUntil[key]; failed && e.now().Before(until) {
			e.RUnlock()
			return pcommon.Map{}, fmt.Errorf("metadata fetch recently failed for container id: %s", key)
		}
	}
	e.RUnlock()
	if ok {
		return val, nil
	}

	if err := e.runsync(ctx); err != nil {
		return pcommon.Map{}, fmt.Errorf("failed to sync metadata: %w", err)
	}

	e.RLock()
	val, ok = e.metadata[key]
	e.RUnlock()
	if !ok {
		return pcommon.Map{}, fmt.Errorf("metadata not found for container id after sync: %s", key)
	}
	return val, nil
}

// cacheAttrs builds the enrichment attributes for md, keeping only the keys
// permitted by the configured attributes patterns. The result is stored in the
// cache so enrichment only copies pcommon values on the hot path.
func (e *ecsCore) cacheAttrs(md containerMetadata) pcommon.Map {
	attrs := md.buildAttributes()
	if len(e.attrExpressions) == 0 {
		return attrs
	}

	filtered := pcommon.NewMap()
	filtered.EnsureCapacity(attrs.Len())
	for k, v := range attrs.All() {
		if e.allowAttr(k) {
			v.CopyTo(filtered.PutEmpty(k))
		}
	}
	return filtered
}

// runsync refreshes the metadata cache from the discovered endpoints. Transient
// ECS metadata outages preserve the last-known-good cache rather than erroring.
func (e *ecsCore) runsync(ctx context.Context) error {
	endpoints, preload, err := e.endpoints(ctx, e.logger)
	if err != nil {
		if errors.Is(err, errECSTaskMetadataUnavailable) {
			return nil
		}
		return fmt.Errorf("failed to fetch metadata endpoints: %w", err)
	}

	if len(preload) > 0 {
		e.Lock()
		e.mergeIntoMetadataCache(preload)
		e.Unlock()
	}

	if err := e.syncMetadata(ctx, endpoints); err != nil {
		return fmt.Errorf("failed to update metadata endpoints: %w", err)
	}

	e.logger.Debug("metadata sync complete",
		zap.String("processor", metadata.Type.String()),
		zap.Int("endpoint_count", len(endpoints)))
	return nil
}

// syncMetadata fetches metadata for any newly seen endpoints outside the cache
// lock, verifies the returned DockerId matches the inspected container, caches
// failures briefly, and evicts stale entries once the cache TTL has elapsed.
func (e *ecsCore) syncMetadata(ctx context.Context, endpoints map[string][]string) error {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()

	type pendingFetch struct {
		key  string
		urls []string
	}

	now := e.now()
	var pending []pendingFetch

	e.RLock()
	for k, urls := range endpoints {
		if _, ok := e.metadata[k]; ok {
			continue // already cached
		}
		if len(urls) == 0 {
			continue // ECS task path: metadata supplied via preload
		}
		if until, failed := e.failedUntil[k]; failed && now.Before(until) {
			continue // in negative-cache cooldown
		}
		pending = append(pending, pendingFetch{key: k, urls: urls})
	}
	e.RUnlock()

	fetched := make(map[string]pcommon.Map, len(pending))
	var failedKeys []string

	for _, item := range pending {
		selectedURL := e.selectAllowedURL(item.key, item.urls)
		if selectedURL == "" {
			failedKeys = append(failedKeys, item.key)
			continue
		}

		md, err := e.fetchMetadata(ctx, selectedURL)
		if err != nil {
			e.logger.Error("failed to fetch container metadata", zap.String("container_id", item.key), zap.Error(err))
			failedKeys = append(failedKeys, item.key)
			continue
		}

		if md.DockerID == "" || containerMetadataCacheKey(md.DockerID) != item.key {
			e.logger.Error("container metadata DockerId mismatch; rejecting response",
				zap.String("container_id", item.key),
				zap.String("response_docker_id", md.DockerID))
			failedKeys = append(failedKeys, item.key)
			continue
		}

		fetched[item.key] = e.cacheAttrs(md)
	}

	now = e.now()
	e.Lock()
	defer e.Unlock()

	for k, attrs := range fetched {
		e.metadata[k] = attrs
		delete(e.failedUntil, k)
	}
	for _, k := range failedKeys {
		if _, ok := e.metadata[k]; !ok {
			e.failedUntil[k] = now.Add(failedFetchCooldown)
		}
	}

	// remove keys no longer present in the current endpoint view, once per TTL.
	if now.Sub(e.metadataAge) > time.Duration(e.cfg.CacheTTL)*time.Second {
		e.logger.Debug("evicting stale metadata")
		for k := range e.metadata {
			if _, ok := endpoints[k]; !ok {
				delete(e.metadata, k)
			}
		}
		for k, until := range e.failedUntil {
			if _, ok := endpoints[k]; !ok || !now.Before(until) {
				delete(e.failedUntil, k)
			}
		}
		e.metadataAge = now
	}

	return nil
}

// selectAllowedURL picks the first URL in urls permitted by e.validateURL.
func (e *ecsCore) selectAllowedURL(containerID string, urls []string) string {
	for _, rawURL := range urls {
		if err := e.validateURL(rawURL); err != nil {
			e.logger.Warn("ignoring disallowed container metadata endpoint",
				zap.String("container_id", containerID),
				zap.Error(err))
			continue
		}
		return rawURL
	}
	return ""
}

// enrichResource reads the container ID from the resource attributes, looks up the
// cached metadata, and writes the configured attributes onto the resource.
func (e *ecsCore) enrichResource(ctx context.Context, res pcommon.Resource) {
	containerID := containerIDFromAttrs(res.Attributes(), e.cfg.ContainerID.Sources...)
	if containerID == "" {
		// No container ID on this resource: enrichment cannot succeed, so skip it
		// rather than triggering a (cache-missing) metadata sync per resource.
		return
	}

	attrs, err := e.get(ctx, containerID)
	if err != nil {
		e.logger.Debug("unable to retrieve metadata",
			zap.String("container.id", containerID),
			zap.String("processor", metadata.Type.String()),
			zap.Error(err))
		return
	}

	// attrs is pre-built and already filtered by allowAttr, so the hot path only
	// copies the cached values onto the resource.
	dst := res.Attributes()
	for k, v := range attrs.All() {
		v.CopyTo(dst.PutEmpty(k))
	}
}

// fetchMetadata validates, retrieves, and decodes a containerMetadata document from rawURL.
func (e *ecsCore) fetchMetadata(ctx context.Context, rawURL string) (containerMetadata, error) {
	var md containerMetadata
	if err := e.validateURL(rawURL); err != nil {
		return md, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return md, err
	}

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return md, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Avoid decoding/caching an error body (e.g. a 4xx/5xx page) as metadata.
		body, _ := boundedio.ReadAll(resp.Body, maxMetadataErrorBodyBytes) //nolint:errcheck // the body only adds detail to the error
		return md, fmt.Errorf("container metadata endpoint returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	body, err := boundedio.ReadAll(resp.Body, maxContainerMetadataResponseBytes)
	if errors.Is(err, boundedio.ErrTooLarge) {
		return md, errors.New("container metadata response exceeds maximum allowed size")
	}
	if err != nil {
		return md, err
	}

	if err := json.Unmarshal(body, &md); err != nil {
		return md, err
	}
	return md, nil
}

// containerIDFromAttrs reads the container ID from the first present source
// attribute and normalizes it to the 64-character Docker ID when possible.
func containerIDFromAttrs(attrs pcommon.Map, sources ...string) string {
	var id string
	for _, s := range sources {
		if v, ok := attrs.Get(s); ok {
			id = v.AsString()
			break
		}
	}
	return idReg.FindString(id)
}
