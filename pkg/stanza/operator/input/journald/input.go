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
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	gojson "github.com/goccy/go-json"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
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
	exportParser                 bool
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
	// stop kills the journalctl process, it is safe to call more than once.
	stop context.CancelFunc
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

	// The command gets its own context so the process can be killed when its
	// output can no longer be parsed, without stopping the whole operator.
	cmdCtx, stop := context.WithCancel(ctx)
	journal := operator.newCmd(cmdCtx, cursor)
	jctl := &journalctl{
		cmd:  journal,
		stop: stop,
	}

	jctl.stdout, err = journal.StdoutPipe()
	if err != nil {
		stop()
		return nil, fmt.Errorf("failed to get journalctl stdout: %w", err)
	}
	jctl.stderr, err = journal.StderrPipe()
	if err != nil {
		stop()
		return nil, fmt.Errorf("failed to get journalctl stderr: %w", err)
	}

	if err = journal.Start(); err != nil {
		stop()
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
			entry, cursor, err := operator.readEntry(stdoutBuf)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					operator.Logger().Error("Received error reading from journalctl stdout", zap.Error(err))
				}
				// An unreadable export stream cannot be resynchronized. Stop
				// journalctl so it is restarted from the last saved cursor.
				if errors.Is(err, errUnreadableStream) {
					jctl.stop()
				}
				return
			}
			if entry == nil {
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

	err := jctl.cmd.Wait()
	jctl.stop()
	return err
}

// errUnreadableStream marks an error after which no more entries can be read
// from journalctl's output.
var errUnreadableStream = errors.New("unreadable journalctl output")

// readEntry reads the next entry from journalctl's output. It returns a nil
// entry and a nil error when the data read cannot be parsed and the entry has
// been skipped.
func (operator *Input) readEntry(r *bufio.Reader) (*entry.Entry, string, error) {
	if operator.exportParser {
		fields, err := readExportEntry(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, "", err
			}
			return nil, "", fmt.Errorf("%w: %w", errUnreadableStream, err)
		}
		e, cursor, err := operator.parseExportEntry(fields)
		if err != nil {
			operator.Logger().Warn("Failed to parse journal entry", zap.Error(err))
			return nil, "", nil
		}
		return e, cursor, nil
	}

	line, err := r.ReadBytes('\n')
	if err != nil {
		return nil, "", err
	}
	e, cursor, err := operator.parseJournalEntry(line)
	if err != nil {
		operator.Logger().Warn("Failed to parse journal entry", zap.Error(err))
		return nil, "", nil
	}
	return e, cursor, nil
}

// parseJournalEntry parses one line of `journalctl --output=json`.
func (operator *Input) parseJournalEntry(line []byte) (*entry.Entry, string, error) {
	var body map[string]any
	err := gojson.Unmarshal(line, &body)
	if err != nil {
		return nil, "", err
	}

	return operator.newEntry(body, strings.TrimSpace(string(line)))
}

// parseExportEntry builds an entry from the fields read from
// `journalctl --output=export`. The export format is not usable as the original
// record: it can contain binary data. So the original record is the entry as JSON,
// which is what `journalctl --output=json` would have written.
func (operator *Input) parseExportEntry(fields map[string]any) (*entry.Entry, string, error) {
	original := ""
	if operator.includeLogRecordOriginal {
		// This has to be done first, newEntry changes the fields.
		raw, err := gojson.Marshal(fields)
		if err != nil {
			return nil, "", fmt.Errorf("convert entry to JSON: %w", err)
		}
		original = string(raw)
	}

	return operator.newEntry(fields, original)
}

// newEntry creates an entry from the fields of a journal entry, no matter which
// output format they were read from. original is added as
// log.record.original if the operator is configured to do so.
func (operator *Input) newEntry(body map[string]any, original string) (*entry.Entry, string, error) {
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
		// Convert the message bytes to string if given as a byte array
		msgArr, msgArrayOk := body["MESSAGE"].([]any)
		if msgArrayOk {
			var bytes []byte
			for _, val := range msgArr {
				floatVal, floatCheckOk := val.(float64)
				if floatCheckOk {
					bytes = append(bytes, byte(int(floatVal)))
				}
			}
			body["MESSAGE"] = string(bytes)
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
		e.AddAttribute(string(conventions.LogRecordOriginalKey), original)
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
