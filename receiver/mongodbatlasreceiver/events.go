// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbatlasreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbatlasreceiver"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mongodb.org/atlas/mongodbatlas"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	rcvr "go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbatlasreceiver/internal"
)

const (
	eventStorageKey       = "last_recorded_event"
	defaultEventsMaxPages = 25
	defaultEventsPageSize = 100
	defaultPollInterval   = time.Minute
)

type eventsClient interface {
	GetProject(ctx context.Context, groupID string) (*mongodbatlas.Project, error)
	GetProjectEvents(ctx context.Context, groupID string, opts *internal.GetEventsOptions) (ret []*mongodbatlas.Event, nextPage bool, err error)
	GetOrganization(ctx context.Context, orgID string) (*mongodbatlas.Organization, error)
	GetOrganizationEvents(ctx context.Context, orgID string, opts *internal.GetEventsOptions) (ret []*mongodbatlas.Event, nextPage bool, err error)
	Shutdown() error
}

type eventsReceiver struct {
	client        eventsClient
	logger        *zap.Logger
	storageClient storage.Client
	cfg           *Config
	consumer      consumer.Logs

	maxPages     int
	pageSize     int
	pollInterval time.Duration
	wg           *sync.WaitGroup
	record       *eventRecord // this record is used for checkpointing last processed events
	cancel       context.CancelFunc
}

type eventRecord struct {
	// NextStartTime is the checkpoint of earlier versions, which was shared by all projects and organizations. It is
	// only read, as the start time of the projects and organizations that have no checkpoint of their own yet.
	NextStartTime         *time.Time           `mapstructure:"next_start_time"`
	ProjectNextStartTimes map[string]time.Time `mapstructure:"project_next_start_times"`
	OrgNextStartTimes     map[string]time.Time `mapstructure:"org_next_start_times"`
}

// nextStartTime returns the start time of the next poll for the project or organization with the given checkpoints
// and ID, or ok false if there is no checkpoint for it.
func (r *eventRecord) nextStartTime(checkpoints map[string]time.Time, id string) (time.Time, bool) {
	if t, ok := checkpoints[id]; ok {
		return t, true
	}
	if r.NextStartTime != nil {
		return *r.NextStartTime, true
	}
	return time.Time{}, false
}

func newEventsReceiver(settings rcvr.Settings, c *Config, consumer consumer.Logs) (*eventsReceiver, error) {
	client, err := internal.NewMongoDBAtlasClient(c.BaseURL, c.PublicKey, string(c.PrivateKey), c.BackOffConfig, settings.Logger, settings.BuildInfo)
	if err != nil {
		return nil, fmt.Errorf("failed to create MongoDB Atlas client for events receiver: %w", err)
	}

	r := &eventsReceiver{
		client:        client,
		cfg:           c,
		logger:        settings.Logger,
		consumer:      consumer,
		pollInterval:  c.Events.Get().PollInterval,
		wg:            &sync.WaitGroup{},
		maxPages:      int(c.Events.Get().MaxPages),
		pageSize:      int(c.Events.Get().PageSize),
		storageClient: storage.NewNopClient(),
	}

	if r.maxPages == 0 {
		r.maxPages = defaultEventsMaxPages
	}

	if r.pageSize == 0 {
		r.pageSize = defaultEventsPageSize
	}

	if r.pollInterval == 0 {
		r.pollInterval = time.Minute
	}

	return r, nil
}

func (er *eventsReceiver) Start(ctx context.Context, _ component.Host, storageClient storage.Client) error {
	er.logger.Debug("Starting up events receiver")
	cancelCtx, cancel := context.WithCancel(ctx)
	er.cancel = cancel
	er.storageClient = storageClient
	er.loadCheckpoint(cancelCtx)

	return er.startPolling(cancelCtx)
}

func (er *eventsReceiver) Shutdown(ctx context.Context) error {
	er.logger.Debug("Shutting down events receiver")
	er.cancel()
	er.wg.Wait()

	var err []error
	err = append(err, er.client.Shutdown(), er.checkpoint(ctx))

	return errors.Join(err...)
}

func (er *eventsReceiver) startPolling(ctx context.Context) error {
	t := time.NewTicker(er.pollInterval)
	er.wg.Go(func() {
		for {
			select {
			case <-t.C:
				if err := er.pollEvents(ctx); err != nil {
					er.logger.Error("error while polling for events", zap.Error(err))
				}
			case <-ctx.Done():
				return
			}
		}
	})

	return nil
}

// pollEvents polls the events of every project and organization. Each one has its own checkpoint, which only moves
// forward when its events were fetched and delivered, so a failed poll is retried from the same start time without
// holding back the others. Events that the consumer rejected permanently are not requested again.
func (er *eventsReceiver) pollEvents(ctx context.Context) error {
	defaultStart := pcommon.NewTimestampFromTime(time.Now().Add(-er.pollInterval)).AsTime()
	et := time.Now()
	if er.record.ProjectNextStartTimes == nil {
		er.record.ProjectNextStartTimes = map[string]time.Time{}
	}
	if er.record.OrgNextStartTimes == nil {
		er.record.OrgNextStartTimes = map[string]time.Time{}
	}

	var errs []error
	for _, pc := range er.cfg.Events.Get().Projects {
		project, err := er.client.GetProject(ctx, pc.Name)
		if err != nil {
			er.logger.Error("error retrieving project information for "+pc.Name+":", zap.Error(err))
			errs = append(errs, err)
			continue
		}
		st, ok := er.record.nextStartTime(er.record.ProjectNextStartTimes, project.ID)
		if !ok {
			st = defaultStart
		}
		err = er.pollProject(ctx, project, pc, st, et)
		if err == nil || consumererror.IsPermanent(err) {
			er.record.ProjectNextStartTimes[project.ID] = et
		}
		if err != nil {
			errs = append(errs, err)
		}
	}

	for _, pc := range er.cfg.Events.Get().Organizations {
		org, err := er.client.GetOrganization(ctx, pc.ID)
		if err != nil {
			er.logger.Error("error retrieving org information for "+pc.ID+":", zap.Error(err))
			errs = append(errs, err)
			continue
		}
		st, ok := er.record.nextStartTime(er.record.OrgNextStartTimes, org.ID)
		if !ok {
			st = defaultStart
		}
		err = er.pollOrg(ctx, org, pc, st, et)
		if err == nil || consumererror.IsPermanent(err) {
			er.record.OrgNextStartTimes[org.ID] = et
		}
		if err != nil {
			errs = append(errs, err)
		}
	}

	// Once a poll succeeds for every project and organization, they all have a checkpoint of their own. The shared
	// checkpoint of earlier versions is then dropped, so a project or organization added later does not start from it.
	if len(errs) == 0 {
		er.record.NextStartTime = nil
	}

	return errors.Join(append(errs, er.checkpoint(ctx))...)
}

// pollProject fetches and delivers the events of a project, page by page. It stops at the first error, except for
// a permanent consumer error: the events of that page are dropped, the next pages are still polled, and the
// permanent error is returned at the end.
func (er *eventsReceiver) pollProject(ctx context.Context, project *mongodbatlas.Project, p *ProjectConfig, startTime, now time.Time) error {
	var permanentErr error
	for pageN := 1; pageN <= er.maxPages; pageN++ {
		opts := &internal.GetEventsOptions{
			PageNum:    pageN,
			EventTypes: er.cfg.Events.Get().Types,
			MaxDate:    now,
			MinDate:    startTime,
		}

		projectEvents, hasNext, err := er.client.GetProjectEvents(ctx, project.ID, opts)
		if err != nil {
			er.logger.Error("unable to get events for project", zap.Error(err), zap.String("project", p.Name))
			return err
		}

		now := pcommon.NewTimestampFromTime(now)
		logs := er.transformProjectEvents(now, projectEvents, project)

		if logs.LogRecordCount() > 0 {
			if err = er.consumer.ConsumeLogs(ctx, logs); err != nil {
				er.logger.Error("error consuming project events", zap.Error(err))
				if !consumererror.IsPermanent(err) {
					return err
				}
				permanentErr = errors.Join(permanentErr, err)
			}
		}

		if !hasNext {
			break
		}
	}
	return permanentErr
}

// pollOrg fetches and delivers the events of an organization, page by page, with the same error handling as
// pollProject.
func (er *eventsReceiver) pollOrg(ctx context.Context, org *mongodbatlas.Organization, p *OrgConfig, startTime, now time.Time) error {
	var permanentErr error
	for pageN := 1; pageN <= er.maxPages; pageN++ {
		opts := &internal.GetEventsOptions{
			PageNum:    pageN,
			EventTypes: er.cfg.Events.Get().Types,
			MaxDate:    now,
			MinDate:    startTime,
		}

		organizationEvents, hasNext, err := er.client.GetOrganizationEvents(ctx, org.ID, opts)
		if err != nil {
			er.logger.Error("unable to get events for organization", zap.Error(err), zap.String("organization", p.ID))
			return err
		}

		now := pcommon.NewTimestampFromTime(now)
		logs := er.transformOrgEvents(now, organizationEvents, org)

		if logs.LogRecordCount() > 0 {
			if err = er.consumer.ConsumeLogs(ctx, logs); err != nil {
				er.logger.Error("error consuming organization events", zap.Error(err))
				if !consumererror.IsPermanent(err) {
					return err
				}
				permanentErr = errors.Join(permanentErr, err)
			}
		}

		if !hasNext {
			break
		}
	}
	return permanentErr
}

func (er *eventsReceiver) transformProjectEvents(now pcommon.Timestamp, events []*mongodbatlas.Event, p *mongodbatlas.Project) plog.Logs {
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	ra := resourceLogs.Resource().Attributes()
	ra.PutStr("mongodbatlas.project.name", p.Name)
	ra.PutStr("mongodbatlas.org.id", p.OrgID)
	er.transformEvents(now, events, &resourceLogs)
	return logs
}

func (er *eventsReceiver) transformOrgEvents(now pcommon.Timestamp, events []*mongodbatlas.Event, o *mongodbatlas.Organization) plog.Logs {
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	ra := resourceLogs.Resource().Attributes()
	ra.PutStr("mongodbatlas.org.id", o.ID)
	er.transformEvents(now, events, &resourceLogs)
	return logs
}

func (er *eventsReceiver) transformEvents(now pcommon.Timestamp, events []*mongodbatlas.Event, resourceLogs *plog.ResourceLogs) {
	for _, event := range events {
		logRecord := resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		bodyBytes, err := json.Marshal(event)
		if err != nil {
			er.logger.Error("unable to unmarshal event into body string", zap.Error(err))
			continue
		}
		logRecord.Body().SetStr(string(bodyBytes))

		// ISO-8601 formatted
		ts, err := time.Parse(time.RFC3339, event.Created)
		if err != nil {
			er.logger.Warn("unable to interpret when an event was created, expecting a RFC3339 timestamp", zap.String("timestamp", event.Created), zap.String("event", event.ID))
			logRecord.SetTimestamp(now)
		} else {
			logRecord.SetTimestamp(pcommon.NewTimestampFromTime(ts))
		}
		logRecord.SetObservedTimestamp(now)

		attrs := logRecord.Attributes()
		// always present attributes
		attrs.PutStr("event.domain", "mongodbatlas")
		attrs.PutStr("type", event.EventTypeName)
		attrs.PutStr("id", event.ID)
		attrs.PutStr("group.id", event.GroupID)

		parseOptionalAttributes(&attrs, event)
	}
}

func (er *eventsReceiver) checkpoint(ctx context.Context) error {
	marshalBytes, err := json.Marshal(er.record)
	if err != nil {
		return fmt.Errorf("unable to write checkpoint: %w", err)
	}
	return er.storageClient.Set(ctx, eventStorageKey, marshalBytes)
}

func (er *eventsReceiver) loadCheckpoint(ctx context.Context) {
	cBytes, err := er.storageClient.Get(ctx, eventStorageKey)
	if err != nil {
		er.logger.Info("unable to load checkpoint from storage client, continuing without a previous checkpoint", zap.Error(err))
		er.record = &eventRecord{}
		return
	}

	if cBytes == nil {
		er.record = &eventRecord{}
		return
	}

	var record eventRecord
	if err = json.Unmarshal(cBytes, &record); err != nil {
		er.logger.Error("unable to decode stored record for events, continuing without a checkpoint", zap.Error(err))
		er.record = &eventRecord{}
		return
	}
	er.record = &record
}

func parseOptionalAttributes(m *pcommon.Map, event *mongodbatlas.Event) {
	if event.AlertID != "" {
		m.PutStr("alert.id", event.AlertID)
	}

	if event.AlertConfigID != "" {
		m.PutStr("alert.config.id", event.AlertConfigID)
	}

	if event.Collection != "" {
		m.PutStr("collection", event.Collection)
	}

	if event.Database != "" {
		m.PutStr("database", event.Database)
	}

	if event.Hostname != "" {
		m.PutStr("net.peer.name", event.Hostname)
	}

	if event.Port != 0 {
		m.PutInt("net.peer.port", int64(event.Port))
	}

	if event.InvoiceID != "" {
		m.PutStr("invoice.id", event.InvoiceID)
	}

	if event.Username != "" {
		m.PutStr("user.name", event.Username)
	}

	if event.TargetUsername != "" {
		m.PutStr("target.user.name", event.TargetUsername)
	}

	if event.UserID != "" {
		m.PutStr("user.id", event.UserID)
	}

	if event.TeamID != "" {
		m.PutStr("team.id", event.TeamID)
	}

	if event.RemoteAddress != "" {
		m.PutStr("remote.ip", event.RemoteAddress)
	}

	if event.MetricName != "" {
		m.PutStr("metric.name", event.MetricName)
	}

	if event.OpType != "" {
		m.PutStr("event.op_type", event.OpType)
	}

	if event.PaymentID != "" {
		m.PutStr("payment.id", event.PaymentID)
	}

	if event.ReplicaSetName != "" {
		m.PutStr("replica_set.name", event.ReplicaSetName)
	}

	if event.CurrentValue != nil {
		m.PutDouble("metric.value", *event.CurrentValue.Number)
		m.PutStr("metric.units", event.CurrentValue.Units)
	}

	if event.ShardName != "" {
		m.PutStr("shard.name", event.ShardName)
	}
}
