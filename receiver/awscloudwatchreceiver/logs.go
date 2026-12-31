// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awscloudwatchreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/awscloudwatchreceiver"

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/adapter"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/awscloudwatchreceiver/internal/metadata"
)

const (
	noStreamName             = "THIS IS INVALID STREAM"
	maxLogGroupsPerDiscovery = int32(50)
	// maxListLogGroupsPerPage is the largest page size accepted by ListLogGroups.
	maxListLogGroupsPerPage = int32(1000)
)

// errLeaderElectionWithoutStorage rejects leader election for logs without shared
// checkpoints: a new leader would restart from the configured start time, which
// duplicates or skips events on every failover.
var errLeaderElectionWithoutStorage = errors.New(
	"logs collection with k8s_leader_elector requires a storage extension that several collectors can use at the same time",
)

type logsReceiver struct {
	settings                      receiver.Settings
	region                        string
	profile                       string
	imdsEndpoint                  string
	pollInterval                  time.Duration
	delay                         time.Duration
	maxEventsPerRequest           int
	initialStartTime              time.Time
	groupNextStartTimes           map[string]time.Time
	groupRequests                 []groupRequest
	autodiscover                  *AutodiscoverConfig
	client                        client
	consumer                      consumer.Logs
	wg                            *sync.WaitGroup
	storageID                     *component.ID
	cloudwatchCheckpointPersister *cloudwatchCheckpointPersister
	accountID                     string
	k8sLeaderElector              *component.ID

	// mu guards the polling lifecycle, which leader election may stop and start repeatedly.
	mu         sync.Mutex
	pollCancel context.CancelFunc
	// shutdown stops leadership callbacks from starting a new loop after Shutdown. The
	// extension keeps them registered, and extensions shut down after receivers.
	shutdown bool
}

type client interface {
	DescribeLogGroups(ctx context.Context, input *cloudwatchlogs.DescribeLogGroupsInput, opts ...func(options *cloudwatchlogs.Options)) (*cloudwatchlogs.DescribeLogGroupsOutput, error)
	ListLogGroups(ctx context.Context, input *cloudwatchlogs.ListLogGroupsInput, opts ...func(options *cloudwatchlogs.Options)) (*cloudwatchlogs.ListLogGroupsOutput, error)
	FilterLogEvents(ctx context.Context, input *cloudwatchlogs.FilterLogEventsInput, opts ...func(options *cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error)
}

type streamNames struct {
	group string
	names []*string
}

var nowFunc = time.Now

func (sn *streamNames) request(limit int, nextToken string, st, et *time.Time) *cloudwatchlogs.FilterLogEventsInput {
	base := &cloudwatchlogs.FilterLogEventsInput{
		LogGroupName: &sn.group,
		StartTime:    aws.Int64(st.UnixMilli()),
		EndTime:      aws.Int64(et.UnixMilli()),
		Limit:        aws.Int32(int32(limit)),
	}
	if len(sn.names) > 0 {
		base.LogStreamNames = aws.ToStringSlice(sn.names)
	}
	if nextToken != "" {
		base.NextToken = aws.String(nextToken)
	}
	return base
}

func (sn *streamNames) groupName() string {
	return sn.group
}

type streamPrefix struct {
	group  string
	prefix *string
}

func (sp *streamPrefix) request(limit int, nextToken string, st, et *time.Time) *cloudwatchlogs.FilterLogEventsInput {
	base := &cloudwatchlogs.FilterLogEventsInput{
		LogGroupName:        &sp.group,
		StartTime:           aws.Int64(st.UnixMilli()),
		EndTime:             aws.Int64(et.UnixMilli()),
		Limit:               aws.Int32(int32(limit)),
		LogStreamNamePrefix: sp.prefix,
	}
	if nextToken != "" {
		base.NextToken = aws.String(nextToken)
	}
	return base
}

func (sp *streamPrefix) groupName() string {
	return sp.group
}

type groupRequest interface {
	request(limit int, nextToken string, st, et *time.Time) *cloudwatchlogs.FilterLogEventsInput
	groupName() string
}

func newLogsReceiver(cfg *Config, settings receiver.Settings, consumer consumer.Logs) *logsReceiver {
	groups := []groupRequest{}
	for logGroupName, sc := range cfg.Logs.Groups.NamedConfigs {
		for _, prefix := range sc.Prefixes {
			groups = append(groups, &streamPrefix{group: logGroupName, prefix: prefix})
		}
		if len(sc.Names) > 0 {
			groups = append(groups, &streamNames{group: logGroupName, names: sc.Names})
		}
		if len(sc.Prefixes) == 0 && len(sc.Names) == 0 {
			groups = append(groups, &streamNames{group: logGroupName})
		}
	}

	// safeguard from using both
	autodiscover := cfg.Logs.Groups.AutodiscoverConfig
	if len(cfg.Logs.Groups.NamedConfigs) > 0 {
		autodiscover = nil
	}

	startTime := time.Unix(0, 0)
	if cfg.Logs.StartFrom != "" {
		parsedTime, err := time.Parse(time.RFC3339, cfg.Logs.StartFrom)
		if err != nil {
			settings.Logger.Error("Unable to parse start time", zap.Error(err))
		} else {
			startTime = parsedTime
		}
	}

	if cfg.Logs.InitialLookback != 0 {
		startTime = nowFunc().Add(-cfg.Logs.InitialLookback)
	}

	return &logsReceiver{
		settings:            settings,
		region:              cfg.Region,
		profile:             cfg.Profile,
		consumer:            consumer,
		maxEventsPerRequest: cfg.Logs.MaxEventsPerRequest,
		imdsEndpoint:        cfg.IMDSEndpoint,
		autodiscover:        autodiscover,
		pollInterval:        cfg.Logs.PollInterval,
		delay:               cfg.Logs.Delay,
		initialStartTime:    startTime,
		groupNextStartTimes: map[string]time.Time{},
		groupRequests:       groups,
		wg:                  &sync.WaitGroup{},
		storageID:           cfg.StorageID,
		k8sLeaderElector:    cfg.K8sLeaderElector,
	}
}

func (l *logsReceiver) Start(ctx context.Context, host component.Host) error {
	if l.cloudwatchCheckpointPersister == nil {
		storageClient, err := adapter.GetStorageClient(ctx, host, l.storageID, l.settings.ID)
		if err != nil {
			l.settings.Logger.Debug("Error connecting to Storage", zap.Error(err))
			return err
		}
		l.cloudwatchCheckpointPersister = newCloudwatchCheckpointPersister(storageClient, l.settings.Logger)
	}

	if l.k8sLeaderElector != nil {
		elector, err := getLeaderElector(host, *l.k8sLeaderElector)
		if err != nil {
			return err
		}
		if l.storageID == nil {
			return errLeaderElectionWithoutStorage
		}
		// The extension invokes the start callback inline when this instance is already the leader.
		elector.SetCallBackFuncs(l.startCollecting, l.stopCollecting)
		return nil
	}

	l.startCollecting(ctx)
	return nil
}

// startCollecting polls until leadership is lost or the receiver is shut down. The context is
// recreated per term, so leadership regained after a loss starts a clean polling loop.
func (l *logsReceiver) startCollecting(ctx context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.shutdown || l.pollCancel != nil || ctx.Err() != nil {
		return
	}

	pollCtx, cancel := context.WithCancel(ctx)
	l.pollCancel = cancel

	l.settings.Logger.Debug("starting to poll for Cloudwatch logs")
	l.wg.Add(1)
	go l.startPolling(pollCtx)
}

func (l *logsReceiver) stopCollecting() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pollCancel == nil {
		return
	}
	l.pollCancel()
	l.pollCancel = nil
	l.wg.Wait()
}

func (l *logsReceiver) Shutdown(ctx context.Context) error {
	l.settings.Logger.Debug("shutting down logs receiver")
	l.mu.Lock()
	l.shutdown = true
	l.mu.Unlock()
	l.stopCollecting()

	if l.cloudwatchCheckpointPersister != nil {
		if err := l.cloudwatchCheckpointPersister.Shutdown(ctx); err != nil {
			l.settings.Logger.Error("failed to close storage client", zap.Error(err))
			return err
		}
	}

	return nil
}

func (l *logsReceiver) startPolling(ctx context.Context) {
	defer l.wg.Done()

	t := time.NewTicker(l.pollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if l.autodiscover != nil {
				discover := l.discoverGroups
				if len(l.autodiscover.Tags) > 0 {
					discover = l.discoverGroupsByTag
				}
				group, err := discover(ctx, l.autodiscover)
				if err != nil {
					if ctx.Err() == nil {
						l.settings.Logger.Error("unable to perform discovery of log groups", zap.Error(err))
					}
					continue
				}
				l.groupRequests = group
			}

			// A poll canceled because collection is stopping is not an error worth reporting.
			if err := l.poll(ctx); err != nil && ctx.Err() == nil {
				l.settings.Logger.Error("there was an error during the poll", zap.Error(err))
			}
		}
	}
}

func (l *logsReceiver) poll(ctx context.Context) error {
	var errs error
	currentGroups := make(map[string]bool)
	// Shift the window end back by delay so events that CloudWatch makes visible late are
	// still inside the window when it is queried.
	endTime := nowFunc().Add(-l.delay)
	for _, r := range l.groupRequests {
		// Collection stopped. The groups left in this cycle were never polled, so there is
		// nothing new to checkpoint for them.
		if ctx.Err() != nil {
			return errs
		}

		groupName := r.groupName()
		currentGroups[groupName] = true
		startTime, ok := l.groupNextStartTimes[groupName]
		if !ok {
			startTime = l.initialStartTime
		}

		// Retrieve the last persisted timestamp for this log group if exists
		if l.cloudwatchCheckpointPersister != nil {
			logGroup := r.groupName()
			checkpoint, err := l.cloudwatchCheckpointPersister.GetCheckpoint(ctx, logGroup)
			if err != nil && ctx.Err() != nil {
				// Collection stopped before the stored position was known. Continuing would
				// write the configured start time over it.
				return errs
			}
			if err == nil && checkpoint != "" {
				parsedTime, parseErr := time.Parse(time.RFC3339, checkpoint)
				if parseErr == nil && parsedTime.After(startTime) {
					startTime = parsedTime
					l.settings.Logger.Info("Resuming from previously known checkpoint(s)",
						zap.String("logGroup", logGroup),
						zap.Time("startTime", startTime))
				} else if parseErr != nil {
					l.settings.Logger.Warn("Failed to parse persisted timestamp, using default start time",
						zap.String("logGroup", logGroup),
						zap.String("checkpoint", checkpoint),
						zap.Error(parseErr))
					if err := l.cloudwatchCheckpointPersister.DeleteCheckpoint(ctx, logGroup); err != nil {
						l.settings.Logger.Error("Failed to delete invalid checkpoint",
							zap.String("logGroup", logGroup),
							zap.String("checkpoint", checkpoint),
							zap.Error(err))
					}
				}
			}
		}

		// With a delay, the window end can be at or before the start (for example right
		// after startup). Skip the group this cycle and keep its start time.
		if !endTime.After(startTime) {
			l.groupNextStartTimes[groupName] = startTime
			continue
		}

		// Poll logs for the current log group
		nextStartTime, err := l.pollForLogs(ctx, r, startTime, endTime)
		if err != nil {
			errs = errors.Join(errs, err)
		}

		// Persist nextStartTime so a restart resumes from the last consumed position.
		if l.cloudwatchCheckpointPersister != nil {
			logGroup := r.groupName()
			newCheckpoint := nextStartTime.UTC().Format(time.RFC3339Nano)
			// The checkpoint covers events already sent downstream, so it has to be written
			// even when the poll was cut short by leadership loss or shutdown. A storage
			// extension that honors cancellation, such as redis_storage, would reject it.
			err := l.cloudwatchCheckpointPersister.SetCheckpoint(context.WithoutCancel(ctx), logGroup, newCheckpoint)
			if err != nil {
				l.settings.Logger.Error("failed to persist timestamp checkpoint",
					zap.String("logGroup", logGroup),
					zap.String("checkpoint", newCheckpoint),
					zap.Error(err))
			}
		}

		// Update the receiver's nextStartTime for the next poll cycle
		l.groupNextStartTimes[groupName] = nextStartTime
	}

	// Clean up stale entries from groupNextStartTimes map
	for groupName := range l.groupNextStartTimes {
		if !currentGroups[groupName] {
			delete(l.groupNextStartTimes, groupName)
			l.settings.Logger.Debug("Cleaned up stale timestamp for removed log group", zap.String("logGroup", groupName))
		}
	}
	return errs
}

func (l *logsReceiver) pollForLogs(ctx context.Context, pc groupRequest, startTime, endTime time.Time) (time.Time, error) {
	// nextStartTime advances past each consumed page. On failure it is the position the next poll retries from.
	nextStartTime := startTime

	err := l.ensureSession()
	if err != nil {
		return nextStartTime, err
	}
	logGroup := pc.groupName()
	nextToken := aws.String("")

	for nextToken != nil {
		select {
		case <-ctx.Done():
			return nextStartTime, nil
		default:
			input := pc.request(l.maxEventsPerRequest, *nextToken, &startTime, &endTime)
			resp, err := l.client.FilterLogEvents(ctx, input)
			if err != nil {
				if _, ok := errors.AsType[*types.ResourceNotFoundException](err); ok {
					l.settings.Logger.Warn("log group no longer exists, skipping",
						zap.String("logGroup", logGroup),
						zap.Error(err))
					return nextStartTime, fmt.Errorf("log group %s no longer exists: %w", logGroup, err)
				}
				return nextStartTime, fmt.Errorf("failed to retrieve logs from log group %s: %w", logGroup, err)
			}

			observedTime := pcommon.NewTimestampFromTime(nowFunc())
			logs := l.processEvents(observedTime, logGroup, resp)
			if logs.LogRecordCount() > 0 {
				// A page already read is delivered even when collection stops mid-export, as
				// scraperhelper does for scrapes. Canceling it would drop the page.
				if err = l.consumer.ConsumeLogs(context.WithoutCancel(ctx), logs); err != nil {
					l.settings.Logger.Error("unable to consume logs",
						zap.String("logGroup", logGroup),
						zap.Error(err))
					return nextStartTime, fmt.Errorf("failed to consume logs from log group %s: %w", logGroup, err)
				}
				// the next timestamp should be 1 more millisecond than the last log
				nextStartTime = time.UnixMilli(*resp.Events[len(resp.Events)-1].Timestamp + 1)
			}
			nextToken = resp.NextToken
		}
	}

	// If no events were observed across any page of this window, advance to
	// endTime so we don't repeatedly re-scan the same empty range.
	if nextStartTime.Equal(startTime) {
		nextStartTime = endTime
	}

	return nextStartTime, nil
}

func (l *logsReceiver) processEvents(now pcommon.Timestamp, logGroupName string, output *cloudwatchlogs.FilterLogEventsOutput) plog.Logs {
	logs := plog.NewLogs()

	resourceMap := map[string]map[string]*plog.ResourceLogs{}

	for _, e := range output.Events {
		if e.Timestamp == nil {
			l.settings.Logger.Error("unable to determine timestamp of event as the timestamp is nil")
			continue
		}

		if e.EventId == nil {
			l.settings.Logger.Error("no event ID was present on the event, skipping entry")
			continue
		}

		if e.Message == nil {
			l.settings.Logger.Error("no message was present on the event", zap.String("event.id", *e.EventId))
			continue
		}

		group, ok := resourceMap[logGroupName]
		if !ok {
			group = map[string]*plog.ResourceLogs{}
			resourceMap[logGroupName] = group
		}

		logStreamName := noStreamName
		if e.LogStreamName != nil {
			logStreamName = *e.LogStreamName
		}

		resourceLogs, ok := group[logStreamName]
		if !ok {
			rl := logs.ResourceLogs().AppendEmpty()
			resourceLogs = &rl
			resourceAttributes := resourceLogs.Resource().Attributes()
			resourceAttributes.PutStr("aws.region", l.region)
			resourceAttributes.PutStr("cloudwatch.log.group.name", logGroupName)
			if l.accountID != "" {
				resourceAttributes.PutStr("cloud.account.id", l.accountID)
			}
			if logStreamName != "" {
				resourceAttributes.PutStr("cloudwatch.log.stream", logStreamName)
			}
			group[logStreamName] = resourceLogs

			scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
			scopeLogs.Scope().SetName(metadata.ScopeName)
			scopeLogs.Scope().SetVersion(l.settings.BuildInfo.Version)
		}

		// Now we know resourceLogs is initialized and has one scopeLogs so we don't have to handle any special cases.

		logRecord := resourceLogs.ScopeLogs().At(0).LogRecords().AppendEmpty()

		logRecord.SetObservedTimestamp(now)
		ts := time.UnixMilli(*e.Timestamp)
		logRecord.SetTimestamp(pcommon.NewTimestampFromTime(ts))
		logRecord.Body().SetStr(*e.Message)
		logRecord.Attributes().PutStr("id", *e.EventId)
	}
	return logs
}

func (l *logsReceiver) discoverGroups(ctx context.Context, auto *AutodiscoverConfig) ([]groupRequest, error) {
	l.settings.Logger.Debug("attempting to discover log groups.", zap.Int("limit", auto.Limit))
	groups := []groupRequest{}
	err := l.ensureSession()
	if err != nil {
		return groups, fmt.Errorf("unable to establish a session to auto discover log groups: %w", err)
	}

	numGroups := 0
	nextToken := aws.String("")
	for nextToken != nil {
		if numGroups >= auto.Limit {
			break
		}

		req := &cloudwatchlogs.DescribeLogGroupsInput{
			Limit: aws.Int32(maxLogGroupsPerDiscovery),
		}

		if *nextToken != "" {
			req.NextToken = nextToken
		}

		if auto.Pattern != "" {
			req.LogGroupNamePattern = &auto.Pattern
		}

		if auto.Prefix != "" {
			req.LogGroupNamePrefix = &auto.Prefix
		}

		if auto.IncludeLinkedAccounts != nil {
			req.IncludeLinkedAccounts = auto.IncludeLinkedAccounts
		}

		if len(auto.AccountIdentifiers) > 0 {
			req.AccountIdentifiers = auto.AccountIdentifiers
		}

		dlgResults, err := l.client.DescribeLogGroups(ctx, req)
		if err != nil {
			return groups, fmt.Errorf("unable to list log groups: %w", err)
		}

		for i := range dlgResults.LogGroups {
			lg := &dlgResults.LogGroups[i]
			if numGroups == auto.Limit {
				l.settings.Logger.Debug("reached limit of the number of log groups to discover."+
					"To increase the number of groups able to be discovered, please increase the autodiscover limit field.",
					zap.Int("groups_discovered", numGroups), zap.Int("limit", auto.Limit))
				break
			}

			numGroups++

			groups = append(groups, groupRequestsFor(*lg.LogGroupName, auto.Streams)...)
		}
		nextToken = dlgResults.NextToken
	}
	return groups, nil
}

// groupRequestsFor builds the stream requests for a discovered log group.
func groupRequestsFor(groupName string, streams StreamConfig) []groupRequest {
	// default behavior is to collect all if not stream filtered
	if len(streams.Names) == 0 && len(streams.Prefixes) == 0 {
		return []groupRequest{&streamNames{group: groupName}}
	}

	var reqs []groupRequest
	for _, prefix := range streams.Prefixes {
		reqs = append(reqs, &streamPrefix{group: groupName, prefix: prefix})
	}

	if len(streams.Names) > 0 {
		reqs = append(reqs, &streamNames{group: groupName, names: streams.Names})
	}
	return reqs
}

// discoverGroupsByTag discovers log groups matching the configured tags using ListLogGroups.
func (l *logsReceiver) discoverGroupsByTag(ctx context.Context, auto *AutodiscoverConfig) ([]groupRequest, error) {
	l.settings.Logger.Debug("attempting to discover log groups by tag.", zap.Int("limit", auto.Limit))
	groups := []groupRequest{}
	if err := l.ensureSession(); err != nil {
		return groups, fmt.Errorf("unable to establish a session to auto discover log groups: %w", err)
	}

	keys := make([]string, 0, len(auto.Tags))
	for k := range auto.Tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	tagFilters := make([]types.TagFilter, 0, len(keys))
	for _, k := range keys {
		tagFilters = append(tagFilters, types.TagFilter{Key: aws.String(k), Values: auto.Tags[k]})
	}

	numGroups := 0
	var nextToken *string
	for numGroups < auto.Limit {
		req := &cloudwatchlogs.ListLogGroupsInput{
			LogGroupTags: tagFilters,
			Limit:        aws.Int32(int32(min(auto.Limit-numGroups, int(maxListLogGroupsPerPage)))),
			NextToken:    nextToken,
		}

		if auto.IncludeLinkedAccounts != nil {
			req.IncludeLinkedAccounts = auto.IncludeLinkedAccounts
		}

		if len(auto.AccountIdentifiers) > 0 {
			req.AccountIdentifiers = auto.AccountIdentifiers
		}

		results, err := l.client.ListLogGroups(ctx, req)
		if err != nil {
			return groups, fmt.Errorf("unable to list log groups by tag: %w", err)
		}

		for i := range results.LogGroups {
			lg := &results.LogGroups[i]
			if numGroups == auto.Limit {
				l.settings.Logger.Debug("reached limit of the number of log groups to discover."+
					"To increase the number of groups able to be discovered, please increase the autodiscover limit field.",
					zap.Int("groups_discovered", numGroups), zap.Int("limit", auto.Limit))
				break
			}
			numGroups++
			groups = append(groups, groupRequestsFor(aws.ToString(lg.LogGroupName), auto.Streams)...)
		}

		nextToken = results.NextToken
		if nextToken == nil || *nextToken == "" {
			break
		}
	}
	return groups, nil
}

func (l *logsReceiver) ensureSession() error {
	if l.client != nil {
		return nil
	}

	cfgOptions := []func(*config.LoadOptions) error{
		config.WithRegion(l.region),
	}

	if l.imdsEndpoint != "" {
		cfgOptions = append(cfgOptions, config.WithEC2IMDSEndpoint(l.imdsEndpoint))
	}

	if l.profile != "" {
		cfgOptions = append(cfgOptions, config.WithSharedConfigProfile(l.profile))
	}

	cfg, err := config.LoadDefaultConfig(context.Background(), cfgOptions...)
	l.client = cloudwatchlogs.NewFromConfig(cfg)

	stsClient := sts.NewFromConfig(cfg)
	stsResult, stsErr := stsClient.GetCallerIdentity(context.Background(), &sts.GetCallerIdentityInput{})
	if stsErr != nil {
		l.settings.Logger.Warn("unable to get AWS account ID", zap.Error(stsErr))
	} else if stsResult != nil {
		l.accountID = aws.ToString(stsResult.Account)
	}

	return err
}
