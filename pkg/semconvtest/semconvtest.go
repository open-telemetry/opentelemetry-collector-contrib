// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package semconvtest // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/semconvtest"

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"golang.org/x/mod/semver"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const (
	weaverOTLPListenerPort = "4317/tcp"
	weaverStopPort         = "4320/tcp"

	sendTimeout     = 10 * time.Second
	stopTimeout     = 10 * time.Second
	shutdownTimeout = 10 * time.Second

	// minWeaverVersion is the oldest otel/weaver version supported by this
	// package: v0.22.1 introduced the --output=http flag that returns the
	// live-check report in the /stop response.
	minWeaverVersion = "v0.22.1"

	// reportEndpointVersion is the otel/weaver version that changed the
	// live-check HTTP lifecycle: POST /stop no longer returns the report or
	// terminates the process. The report must be read separately from
	// GET /report, and the process must be told to exit via POST /shutdown.
	// See https://github.com/open-telemetry/weaver/releases/tag/v0.27.0.
	reportEndpointVersion = "v0.27.0"

	// defaultWeaverVersion is the otel/weaver image version used when a test
	// does not select one with WithVersion. Renovate watches the line below
	// and opens an update PR when a new Weaver release appears.
	//
	// renovate: datasource=github-releases depName=open-telemetry/weaver
	defaultWeaverVersion = "v0.29.0"

	// defaultRegistryVersion is the semantic-conventions release that the
	// live-check validates against when a test does not select a registry
	// with WithRegistry. The pin keeps registry changes out of unrelated CI
	// runs: semantic-conventions main can adopt syntax that needs a newer
	// Weaver than the pinned one on the day that Weaver releases. Renovate
	// watches the line below and opens an update PR for each new release.
	//
	// renovate: datasource=github-releases depName=open-telemetry/semantic-conventions
	defaultRegistryVersion = "v1.45.0"

	// defaultRegistryTemplate is Weaver's default registry (the
	// semantic-conventions Git repository, "model" sub-folder), pinned to a
	// release tag with Weaver's @refspec syntax.
	defaultRegistryTemplate = "https://github.com/open-telemetry/semantic-conventions.git@%s[model]"

	// schemaURLPrefix is the prefix of OpenTelemetry schema URLs, which
	// WithSchemaURL maps to semantic-conventions release registries.
	schemaURLPrefix = "https://opentelemetry.io/schemas/"

	// strictYAMLWeaverVersion is the otel/weaver version that switched to a
	// strict YAML 1.2 parser and dropped support for semantic-conventions
	// releases before v1.28.0. See
	// https://github.com/open-telemetry/weaver/releases/tag/v0.29.0.
	strictYAMLWeaverVersion = "v0.29.0"

	// minRegistryVersion is the oldest semantic-conventions release that any
	// supported Weaver (v0.22.1+) can load: earlier releases use the pre-1.26
	// "constraints" syntax that Weaver rejects at startup.
	minRegistryVersion = "v1.26.0"

	// strictYAMLMinRegistryVersion is the oldest release that Weaver versions
	// from strictYAMLWeaverVersion on can load: v1.26.0 and v1.27.0 contain
	// multiline scalar indentation that the strict YAML 1.2 parser rejects,
	// fixed in v1.28.0.
	strictYAMLMinRegistryVersion = "v1.28.0"
)

// WeaverOption configures the Weaver container used for a live-check test.
type WeaverOption func(*weaverOptions)

// WithVersion selects the otel/weaver image version to use.
// Defaults to defaultWeaverVersion, a pinned version tested with this
// package; must be v0.22.1+ (the first version with --output=http
// support). Semver versions older than that fail the test immediately;
// non-semver tags (e.g. "latest") are passed to Docker as-is. An empty
// string selects the default.
func WithVersion(version string) WeaverOption {
	return func(o *weaverOptions) { o.version = version }
}

// WithRegistry sets the semantic convention registry passed to Weaver's
// --registry flag. When unset, the package uses the semantic-conventions
// release pinned in defaultRegistryVersion. Pass an empty string to restore
// Weaver's own default: the unreleased registry on semantic-conventions main.
func WithRegistry(registry string) WeaverOption {
	return func(o *weaverOptions) {
		o.registry = registry
		o.registrySet = true
	}
}

// WithSchemaURL selects the semantic-conventions release registry that
// matches the given OpenTelemetry schema URL, so the live-check validates
// against the conventions version the component declares. Pass the
// component's schema URL constant (for example semconv.SchemaURL). Only
// https://opentelemetry.io/schemas/<version> URLs are supported; for any
// other registry, use WithRegistry. Combining both options fails the test.
// The minimum schema version depends on the selected Weaver version: 1.28.0
// for Weaver v0.29.0 and newer (including the pinned default), 1.26.0 for
// v0.22.1 through v0.28.x.
func WithSchemaURL(schemaURL string) WeaverOption {
	return func(o *weaverOptions) {
		o.schemaURL = schemaURL
		o.schemaURLSet = true
	}
}

type weaverOptions struct {
	version      string
	registry     string
	registrySet  bool
	schemaURL    string
	schemaURLSet bool
}

// normalizeWeaverVersion converts a Docker tag into a "v"-prefixed string
// for semver comparison. ok is false for tags that aren't valid semver
// (e.g. "latest"), which Docker resolves on its own.
func normalizeWeaverVersion(version string) (normalized string, ok bool) {
	normalized = version
	if !strings.HasPrefix(normalized, "v") {
		normalized = "v" + normalized
	}
	return normalized, semver.IsValid(normalized)
}

// validateWeaverVersion rejects semver versions older than minWeaverVersion.
// Tags that don't parse as semver (e.g. "latest") are passed through so
// Docker can resolve them.
func validateWeaverVersion(version string) error {
	if version == "" || version == "latest" {
		return nil
	}
	normalized, ok := normalizeWeaverVersion(version)
	if !ok {
		return nil
	}
	if semver.Compare(normalized, minWeaverVersion) < 0 {
		return fmt.Errorf("weaver version %q is not supported: this package relies on --output=http, which requires %s or newer", version, minWeaverVersion)
	}
	return nil
}

// schemaURLVersion extracts the "v"-prefixed semantic-conventions version
// from an OpenTelemetry schema URL (for example v1.34.0 from
// https://opentelemetry.io/schemas/1.34.0). Only opentelemetry.io schema
// URLs correspond to a release registry; anything else is an error, and
// the caller should use WithRegistry instead.
func schemaURLVersion(schemaURL string) (string, error) {
	version, ok := strings.CutPrefix(schemaURL, schemaURLPrefix)
	if !ok {
		return "", fmt.Errorf("schema URL %q is not an opentelemetry.io schema URL (%s<version>); use WithRegistry to select a custom registry", schemaURL, schemaURLPrefix)
	}
	// Schema versions are full MAJOR.MINOR.PATCH. Canonical rejects semver
	// shorthand (1.34), build metadata, and invalid input; Prerelease
	// rejects suffixes like -rc.1, which Canonical keeps.
	v := "v" + version
	if semver.Canonical(v) != v || semver.Prerelease(v) != "" {
		return "", fmt.Errorf("schema URL %q does not end in a valid semantic-conventions version (MAJOR.MINOR.PATCH)", schemaURL)
	}
	return v, nil
}

// registryFloor returns the oldest semantic-conventions release that the
// given otel/weaver version can load. "latest" is assumed to track the
// newest behavior; other non-semver tags get the conservative older floor,
// so client-side validation never falsely rejects a custom image.
func registryFloor(weaverVersion string) string {
	if weaverVersion == "latest" {
		return strictYAMLMinRegistryVersion
	}
	if normalized, ok := normalizeWeaverVersion(weaverVersion); ok && semver.Compare(normalized, strictYAMLWeaverVersion) >= 0 {
		return strictYAMLMinRegistryVersion
	}
	return minRegistryVersion
}

// weaverUsesReportEndpoint reports whether version uses the GET /report +
// POST /shutdown live-check lifecycle introduced in reportEndpointVersion,
// as opposed to the older lifecycle where POST /stop alone returned the
// report and ended the process. Non-semver tags (e.g. "latest") are assumed
// to track the newest behavior.
func weaverUsesReportEndpoint(version string) bool {
	if version == "" || version == "latest" {
		return true
	}
	normalized, ok := normalizeWeaverVersion(version)
	if !ok {
		return true
	}
	return semver.Compare(normalized, reportEndpointVersion) >= 0
}

// TestLogs validates the provided logs against semantic conventions using
// Weaver live-check. It starts a Weaver container, sends the logs to it over
// OTLP gRPC, and fails tb with one error per violation-level finding. The
// violation findings are returned for further inspection.
func TestLogs(tb testing.TB, logs plog.Logs, opts ...WeaverOption) []PolicyFinding {
	tb.Helper()
	return runLiveCheck(tb, opts, func(ctx context.Context, clients *pdataClients) error {
		_, err := clients.exportLogs(ctx, logs)
		return err
	})
}

// TestMetrics validates the provided metrics against semantic conventions
// using Weaver live-check. It starts a Weaver container, sends the metrics to
// it over OTLP gRPC, and fails tb with one error per violation-level finding.
// The violation findings are returned for further inspection.
func TestMetrics(tb testing.TB, metrics pmetric.Metrics, opts ...WeaverOption) []PolicyFinding {
	tb.Helper()
	return runLiveCheck(tb, opts, func(ctx context.Context, clients *pdataClients) error {
		_, err := clients.exportMetrics(ctx, metrics)
		return err
	})
}

// TestTraces validates the provided traces against semantic conventions using
// Weaver live-check. It starts a Weaver container, sends the traces to it over
// OTLP gRPC, and fails tb with one error per violation-level finding. The
// violation findings are returned for further inspection.
func TestTraces(tb testing.TB, traces ptrace.Traces, opts ...WeaverOption) []PolicyFinding {
	tb.Helper()
	return runLiveCheck(tb, opts, func(ctx context.Context, clients *pdataClients) error {
		_, err := clients.exportTraces(ctx, traces)
		return err
	})
}

// resolveWeaverOptions applies the options to the defaults, validates the
// Weaver version, and resolves a schema URL into its release registry. It
// returns errors instead of failing a testing.TB so the resolution rules
// are testable from the external test package.
func resolveWeaverOptions(opts []WeaverOption) (*weaverOptions, error) {
	options := &weaverOptions{
		version:  defaultWeaverVersion,
		registry: fmt.Sprintf(defaultRegistryTemplate, defaultRegistryVersion),
	}
	for _, opt := range opts {
		opt(options)
	}
	if options.version == "" {
		options.version = defaultWeaverVersion
	}

	if err := validateWeaverVersion(options.version); err != nil {
		return nil, err
	}

	if options.schemaURLSet {
		if options.registrySet {
			return nil, errors.New("WithSchemaURL and WithRegistry cannot be combined: pick one registry source")
		}
		schemaVersion, err := schemaURLVersion(options.schemaURL)
		if err != nil {
			return nil, err
		}
		// The oldest loadable registry depends on the Weaver version, so the
		// floor is checked here, where the resolved version is known.
		if floor := registryFloor(options.version); semver.Compare(schemaVersion, floor) < 0 {
			return nil, fmt.Errorf("schema URL %q maps to semantic-conventions release %s, which weaver %s cannot load (minimum %s)", options.schemaURL, schemaVersion, options.version, floor)
		}
		options.registry = fmt.Sprintf(defaultRegistryTemplate, schemaVersion)
	}

	return options, nil
}

// runLiveCheck performs the full live-check lifecycle: start a Weaver
// container, send telemetry, stop the listener, parse the report, and fail tb
// for every violation-level finding. The violation findings are returned.
func runLiveCheck(tb testing.TB, opts []WeaverOption, send func(context.Context, *pdataClients) error) []PolicyFinding {
	tb.Helper()

	options, err := resolveWeaverOptions(opts)
	if err != nil {
		tb.Fatal(err)
	}

	ctx := tb.Context()

	session, err := startWeaver(ctx, options)
	if err != nil {
		tb.Fatalf("failed to start weaver container: %v", err)
	}
	tb.Cleanup(func() {
		// tb.Context() is already canceled by the time cleanup functions
		// run, so shutdown gets a non-cancelable context.
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		if shutdownErr := session.shutdown(shutdownCtx); shutdownErr != nil {
			tb.Errorf("failed to shut down weaver container: %v", shutdownErr)
		}
	})

	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if sendErr := send(sendCtx, session.clients); sendErr != nil {
		tb.Fatalf("failed to send telemetry to weaver: %v", sendErr)
	}

	content, err := session.stop(ctx)
	if err != nil {
		tb.Fatalf("failed to stop weaver listener: %v", err)
	}

	report, err := ParseLiveCheckReport(content)
	if err != nil {
		tb.Fatalf("failed to parse live-check report: %v", err)
	}

	violations := report.GetViolations()
	for _, violation := range violations {
		tb.Errorf("semantic convention violation [%s]: %s", violation.ID, violation.Message)
	}

	// Safety net: Weaver's own statistics count violation-level findings
	// independently of our sample traversal. If the statistics report
	// violations that the traversal did not surface (e.g. inside a sample
	// type this package does not recognize yet), fail rather than pass
	// silently.
	if len(violations) == 0 && report.HasViolations() {
		tb.Errorf("live-check statistics report violation-level findings, but none were found in the samples; the report may contain a sample type unknown to this package")
	}

	return violations
}

// weaverSession holds the running Weaver container and the clients used to
// talk to it.
type weaverSession struct {
	container         *testcontainers.DockerContainer
	clients           *pdataClients
	stopEndpoint      string
	reportEndpoint    string
	shutdownEndpoint  string
	useReportEndpoint bool
}

// startWeaver starts a Weaver live-check container and constructs the OTLP
// clients and stop endpoint from the container's mapped ports.
func startWeaver(ctx context.Context, opts *weaverOptions) (*weaverSession, error) {
	container, err := testcontainers.Run(
		ctx,
		fmt.Sprintf("otel/weaver:%s", opts.version),
		opts.testContainerOptions()...,
	)
	if err != nil {
		return nil, err
	}

	cleanup := func(startErr error) error {
		return stopWeaverAfterStartupFailure(ctx, container.Stop, startErr)
	}

	host, err := container.Host(ctx)
	if err != nil {
		return nil, cleanup(err)
	}
	mappedOTLPPort, err := container.MappedPort(ctx, weaverOTLPListenerPort)
	if err != nil {
		return nil, cleanup(err)
	}
	mappedStopPort, err := container.MappedPort(ctx, weaverStopPort)
	if err != nil {
		return nil, cleanup(err)
	}

	clients, err := newPdataClients(fmt.Sprintf("%s:%s", host, mappedOTLPPort.Port()))
	if err != nil {
		return nil, cleanup(err)
	}

	useReportEndpoint := weaverUsesReportEndpoint(opts.version)

	return &weaverSession{
		container:         container,
		clients:           clients,
		stopEndpoint:      fmt.Sprintf("http://%s:%s/stop", host, mappedStopPort.Port()),
		reportEndpoint:    fmt.Sprintf("http://%s:%s/report", host, mappedStopPort.Port()),
		shutdownEndpoint:  fmt.Sprintf("http://%s:%s/shutdown", host, mappedStopPort.Port()),
		useReportEndpoint: useReportEndpoint,
	}, nil
}

func stopWeaverAfterStartupFailure(ctx context.Context, stop func(context.Context, *time.Duration) error, startErr error) error {
	timeout := shutdownTimeout
	if stopErr := stop(ctx, &timeout); stopErr != nil {
		return errors.Join(startErr, fmt.Errorf("stop Weaver container: %w", stopErr))
	}
	return startErr
}

// doRequest performs an HTTP request with no body against one of Weaver's
// control endpoints and returns the response body, failing on a non-200
// status.
func doRequest(ctx context.Context, method, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create %s request: %w", method, err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to call %s %s: %w", method, url, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s response: %w", method, err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s returned status %d: %s", method, url, resp.StatusCode, body)
	}

	return body, nil
}

// stop ends the Weaver live-check run and returns the report body.
//
// Before reportEndpointVersion, POST /stop returns the live-check report
// directly. From reportEndpointVersion on, POST /stop only ends the run; the
// report must be fetched separately from GET /report.
func (s *weaverSession) stop(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()

	stopBody, err := doRequest(ctx, http.MethodPost, s.stopEndpoint)
	if err != nil {
		return nil, fmt.Errorf("failed to call stop endpoint: %w", err)
	}

	if !s.useReportEndpoint {
		return stopBody, nil
	}

	report, err := doRequest(ctx, http.MethodGet, s.reportEndpoint)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch live-check report: %w", err)
	}
	return report, nil
}

// shutdown closes the OTLP clients and stops the Weaver container.
//
// From reportEndpointVersion on, the Weaver process no longer exits once
// stop has read the report; it waits for an explicit POST /shutdown before
// doing so, and --inactivity-timeout is ignored in this mode. Without that
// call, the container.Stop below sends SIGTERM to a process that stays
// idle, and testcontainers has to force-kill it once shutdownTimeout lapses.
func (s *weaverSession) shutdown(ctx context.Context) error {
	var errs []error
	if s.clients != nil {
		errs = append(errs, s.clients.close())
	}
	if s.useReportEndpoint {
		if _, err := doRequest(ctx, http.MethodPost, s.shutdownEndpoint); err != nil {
			errs = append(errs, fmt.Errorf("failed to call shutdown endpoint: %w", err))
		}
	}
	timeout := shutdownTimeout
	errs = append(errs, s.container.Stop(ctx, &timeout))
	return errors.Join(errs...)
}

// testContainerOptions translates the weaver options to testcontainer
// options.
func (opts *weaverOptions) testContainerOptions() []testcontainers.ContainerCustomizer {
	containerOpts := []testcontainers.ContainerCustomizer{
		testcontainers.WithCmdArgs(opts.cmdArgs()...),
		// Expose the required ports on the container and wait for Weaver's
		// /health endpoint before returning. A plain port check is not
		// reliable here: Docker's port proxy accepts connections on the host
		// side before the process inside the container listens.
		testcontainers.WithExposedPorts(weaverOTLPListenerPort, weaverStopPort),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/health").WithPort(weaverStopPort)),
	}
	return containerOpts
}

// cmdArgs constructs the weaver command args to provide to the container.
// The weaver command we want to run is `weaver registry live-check`.
// Usage docs: https://github.com/open-telemetry/weaver/blob/main/docs/usage.md#registry-live-check
func (opts *weaverOptions) cmdArgs() []string {
	args := []string{"registry", "live-check"}
	if opts.registry != "" {
		args = append(args, "--registry", opts.registry)
	}
	// Weaver v0.26.0 changed the default bind address of the OTLP and admin
	// listeners to 127.0.0.1, which makes the container's mapped ports
	// unreachable. Bind all interfaces instead; the flag exists in all
	// supported versions (v0.22.1+), where this was also the default.
	// The bind applies inside the container's network namespace only, so it
	// does not reintroduce the host-level exposure that the v0.26.0 change
	// addressed.
	args = append(args, "--output", "http", "--format", "json", "--otlp-grpc-address", "0.0.0.0")
	return args
}

type pdataClients struct {
	clientConn *grpc.ClientConn
	logs       plogotlp.GRPCClient
	metrics    pmetricotlp.GRPCClient
	traces     ptraceotlp.GRPCClient
}

func newPdataClients(endpoint string) (*pdataClients, error) {
	clientConn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}

	clients := pdataClients{
		clientConn: clientConn,
	}
	clients.logs = plogotlp.NewGRPCClient(clients.clientConn)
	clients.metrics = pmetricotlp.NewGRPCClient(clients.clientConn)
	clients.traces = ptraceotlp.NewGRPCClient(clients.clientConn)

	return &clients, nil
}

func (clients *pdataClients) exportLogs(ctx context.Context, logs plog.Logs) (plogotlp.ExportResponse, error) {
	plogReq := plogotlp.NewExportRequestFromLogs(logs)
	return clients.logs.Export(ctx, plogReq)
}

func (clients *pdataClients) exportMetrics(ctx context.Context, metrics pmetric.Metrics) (pmetricotlp.ExportResponse, error) {
	pmetricReq := pmetricotlp.NewExportRequestFromMetrics(metrics)
	return clients.metrics.Export(ctx, pmetricReq)
}

func (clients *pdataClients) exportTraces(ctx context.Context, traces ptrace.Traces) (ptraceotlp.ExportResponse, error) {
	ptraceReq := ptraceotlp.NewExportRequestFromTraces(traces)
	return clients.traces.Export(ctx, ptraceReq)
}

func (clients *pdataClients) close() error {
	return clients.clientConn.Close()
}
