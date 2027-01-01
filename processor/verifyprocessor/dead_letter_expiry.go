// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package verifyprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/verifyprocessor"

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.uber.org/zap"
)

const (
	deadLetterRecordedAtField = "recorded_at"
	minDeadLetterSweepEvery   = 15 * time.Second
	maxDeadLetterSweepEvery   = 10 * time.Minute
)

var errDeadLetterNoWalker = errors.New("dead_letter.ttl requires a storage extension whose client can walk its entries")

func deadLetterSweepInterval(ttl time.Duration) time.Duration {
	return min(max(ttl/4, minDeadLetterSweepEvery), maxDeadLetterSweepEvery)
}

func deadLetterRecordedAt(value []byte) (time.Time, bool) {
	dec := json.NewDecoder(bytes.NewReader(value))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return time.Time{}, false
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return time.Time{}, false
		}
		field, _ := keyTok.(string)
		if field != deadLetterRecordedAtField {
			var skipped json.RawMessage
			if decodeErr := dec.Decode(&skipped); decodeErr != nil {
				return time.Time{}, false
			}
			continue
		}
		var raw string
		if decodeErr := dec.Decode(&raw); decodeErr != nil {
			return time.Time{}, false
		}
		recordedAt, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return time.Time{}, false
		}
		return recordedAt, true
	}
	return time.Time{}, false
}

func (p *verifyProcessor) sweepExpiredDeadLetters(ctx context.Context, walker storage.Walker, now time.Time) (int, error) {
	dl := p.config.DeadLetter
	cutoff := now.Add(-dl.TTL)
	removed := 0
	err := walker.Walk(ctx, func(key string, value []byte) ([]*storage.Operation, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(key, dl.KeyPrefix) {
			return nil, nil
		}
		recordedAt, ok := deadLetterRecordedAt(value)
		if !ok || recordedAt.After(cutoff) {
			return nil, nil
		}
		removed++
		return []*storage.Operation{storage.DeleteOperation(key)}, nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

func (p *verifyProcessor) startDeadLetterSweeper(ctx context.Context, walker storage.Walker) {
	sweepCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	p.sweepCancel = cancel
	p.sweepDone = done
	interval := deadLetterSweepInterval(p.config.DeadLetter.TTL)
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			p.sweepOnce(sweepCtx, walker)
			select {
			case <-sweepCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (p *verifyProcessor) sweepOnce(ctx context.Context, walker storage.Walker) {
	removed, err := p.sweepExpiredDeadLetters(ctx, walker, time.Now().UTC())
	if err != nil {
		if ctx.Err() == nil {
			p.settings.Logger.Warn("failed to remove expired dead letter entries", zap.Error(err))
		}
		return
	}
	if removed > 0 {
		p.settings.Logger.Debug("removed expired dead letter entries", zap.Int("count", removed))
	}
}

func (p *verifyProcessor) stopDeadLetterSweeper() {
	if p.sweepCancel == nil {
		return
	}
	p.sweepCancel()
	<-p.sweepDone
	p.sweepCancel = nil
	p.sweepDone = nil
}
