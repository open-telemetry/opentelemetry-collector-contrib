// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package journald // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/input/journald"

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	gojson "github.com/goccy/go-json"
	conventions "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
)

// Input is an operator that process logs using journald
type Input struct {
	helper.InputOperator

	newCmd func(ctx context.Context, cursor []byte) cmd

	persister                    operator.Persister
	convertMessageBytes          bool
	convertToSemanticConventions bool
	cancel                       context.CancelFunc
	wg                           sync.WaitGroup
	errChan                      chan error
	includeLogRecordOriginal     bool
}

type cmd interface {
	StdoutPipe() (io.ReadCloser, error)
	StderrPipe() (io.ReadCloser, error)
	Start() error
	Wait() error
}

type journalctl struct {
	cmd    cmd
	stdout io.ReadCloser
	stderr io.ReadCloser
}

var lastReadCursorKey = "lastReadCursor"

// Start will start generating log entries.
func (operator *Input) Start(persister operator.Persister) error {
	ctx, cancel := context.WithCancel(context.Background())
	operator.cancel = cancel

	operator.persister = persister
	operator.errChan = make(chan error)

	operator.wg.Go(func() {
		operator.run(ctx)
	})

	select {
	case err := <-operator.errChan:
		return fmt.Errorf("journalctl command failed: %w", err)
	case <-time.After(waitDuration):
		return nil
	}
}

// run starts the journalctl process and monitor it.
// If there is an error in operator.newJournalctl, the error will be sent to operator.errChan.
// If the journalctl process started successfully, but there is an error in operator.runJournalctl,
// The error will be logged and the journalctl process will be restarted.
func (operator *Input) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
			jctl, err := operator.newJournalctl(ctx)
			// If we can't start journalctl, there is nothing we can do but logging the error and return.
			if err != nil {
				select {
				case operator.errChan <- err:
				case <-time.After(waitDuration):
					operator.Logger().Error("Failed to init and start journalctl", zap.Error(err))
				}
				return
			}

			operator.Logger().Debug("Starting the journalctl command")
			if err := operator.runJournalctl(ctx, jctl); err != nil {
				ee := &exec.ExitError{}
				if errors.Is(ctx.Err(), context.Canceled) {
					// exec.CommandContext kills journalctl when the context is canceled
					operator.Logger().Info("journalctl command stopped")
				} else if ok := errors.As(err, &ee); ok && ee.ExitCode() != 0 {
					operator.Logger().Error("journalctl command exited", zap.Error(ee))
				} else {
					operator.Logger().Info("journalctl command exited")
				}
			}
			// Backoff before restart.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

// newJournalctl creates a new journalctl command.
func (operator *Input) newJournalctl(ctx context.Context) (*journalctl, error) {
	// Start from a cursor if there is a saved offset
	cursor, err := operator.persister.Get(ctx, lastReadCursorKey)
	if err != nil {
		return nil, fmt.Errorf("failed to get journalctl state: %w", err)
	}

	journal := operator.newCmd(ctx, cursor)
	jctl := &journalctl{
		cmd: journal,
	}

	jctl.stdout, err = journal.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("failed to get journalctl stdout: %w", err)
	}
	jctl.stderr, err = journal.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("failed to get journalctl stderr: %w", err)
	}

	if err = journal.Start(); err != nil {
		return nil, fmt.Errorf("start journalctl: %w", err)
	}

	return jctl, nil
}

// runJournalctl runs the journalctl command. This is a blocking call that returns
// when the command exits.
func (operator *Input) runJournalctl(ctx context.Context, jctl *journalctl) error {
	// The reader goroutines get their own WaitGroup: operator.wg also
	// tracks the goroutine running this function, so waiting on it here
	// would never return.
	var readers sync.WaitGroup

	// Start the stderr reader goroutine.
	// This goroutine reads the stderr from the journalctl process. If the
	// process exits for any reason, then the stderr will be closed, this
	// goroutine will get an EOF error and exit.
	readers.Go(func() {
		stderrBuf := bufio.NewReader(jctl.stderr)

		for {
			line, err := stderrBuf.ReadBytes('\n')
			if err != nil {
				if !errors.Is(err, io.EOF) {
					operator.Logger().Error("Received error reading from journalctl stderr", zap.Error(err))
				}
				return
			}
			operator.Logger().Error("Received from journalctl stderr", zap.ByteString("stderr", line))
		}
	})

	// Start the reader goroutine.
	// This goroutine reads the stdout from the journalctl process, parses
	// the data, and writes to output. If the journalctl process exits for
	// any reason, then the stdout will be closed, this goroutine will get
	// an EOF error and exits.
	readers.Go(func() {
		stdoutBuf := bufio.NewReader(jctl.stdout)

		for {
			line, err := stdoutBuf.ReadBytes('\n')
			if err != nil {
				if !errors.Is(err, io.EOF) {
					operator.Logger().Error("Received error reading from journalctl stdout", zap.Error(err))
				}
				return
			}

			entry, cursor, err := operator.parseJournalEntry(line)
			if err != nil {
				operator.Logger().Warn("Failed to parse journal entry", zap.Error(err))
				continue
			}
			if err = operator.Write(ctx, entry); err != nil {
				operator.Logger().Error("failed to write entry", zap.Error(err))
			}
			// Write does not report a failed export, so a canceled context is
			// the only sign that the entry may not have been delivered. Do not
			// move the cursor past it, so it is read again after a restart.
			if ctx.Err() != nil {
				return
			}
			if err = operator.persister.Set(ctx, lastReadCursorKey, []byte(cursor)); err != nil {
				operator.Logger().Warn("Failed to set offset", zap.Error(err))
			}
		}
	})

	// we wait for the reader goroutines to exit before calling Cmd.Wait().
	// As per documentation states, "It is thus incorrect to call Wait before all reads from the pipe have completed".
	readers.Wait()

	return jctl.cmd.Wait()
}

func (operator *Input) parseJournalEntry(line []byte) (*entry.Entry, string, error) {
	var body map[string]any
	err := gojson.Unmarshal(line, &body)
	if err != nil {
		return nil, "", err
	}

	timestamp, ok := body["__REALTIME_TIMESTAMP"]
	if !ok {
		return nil, "", errors.New("journald body missing __REALTIME_TIMESTAMP field")
	}

	timestampString, ok := timestamp.(string)
	if !ok {
		return nil, "", errors.New("journald field for timestamp is not a string")
	}

	timestampInt, err := strconv.ParseInt(timestampString, 10, 64)
	if err != nil {
		return nil, "", fmt.Errorf("parse timestamp: %w", err)
	}

	if operator.convertMessageBytes {
		// Convert the message bytes to a valid UTF-8 string if given as a byte array
		if msgArr, msgArrOk := body["MESSAGE"].([]any); msgArrOk {
			if decoded, decodedOk := decodeByteArray(msgArr); decodedOk {
				body["MESSAGE"] = decoded
			}
		}
	}

	delete(body, "__REALTIME_TIMESTAMP")

	cursor, ok := body["__CURSOR"]
	if !ok {
		return nil, "", errors.New("journald body missing __CURSOR field")
	}

	cursorString, ok := cursor.(string)
	if !ok {
		return nil, "", errors.New("journald field for cursor is not a string")
	}

	e, err := operator.NewEntry(body)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create entry: %w", err)
	}

	if operator.convertToSemanticConventions {
		mapJournalEntryAttributes(e, body)
	}

	e.Timestamp = time.Unix(0, timestampInt*1000) // in microseconds

	if operator.includeLogRecordOriginal {
		e.AddAttribute(string(conventions.LogRecordOriginalKey), strings.TrimSpace(string(line)))
	}

	return e, cursorString, nil
}

// Stop will stop generating logs. It waits for the reader to exit so the
// persister is not used after Stop returns.
func (operator *Input) Stop() error {
	if operator.cancel != nil {
		operator.cancel()
	}
	operator.wg.Wait()
	return nil
}

// decodeByteArray converts a non-empty slice of integer float64 values in [0, 255]
// into a valid UTF-8 string, replacing invalid UTF-8 sequences with U+FFFD while
// preserving valid ASCII/UTF-8 control characters. If the slice is empty or contains
// any non-byte element, it returns ("", false).
func decodeByteArray(arr []any) (string, bool) {
	if len(arr) == 0 {
		return "", false
	}
	b := make([]byte, len(arr))
	for i, val := range arr {
		f, ok := val.(float64)
		if !ok || f < 0 || f > 255 || math.Trunc(f) != f {
			return "", false
		}
		b[i] = byte(f)
	}
	return strings.ToValidUTF8(string(b), "\ufffd"), true
}
