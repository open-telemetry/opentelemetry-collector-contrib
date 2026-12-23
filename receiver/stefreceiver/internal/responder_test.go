// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/splunk/stef/go/grpc/stef_proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type idRange struct {
	from, to uint64
}

type sentResponse struct {
	ackRecordID uint64
	badRanges   []idRange
}

// fakeStream records a copy of every response sent by the Responder.
type fakeStream struct {
	responses chan sentResponse
}

func (s *fakeStream) SendDataResponse(response *stef_proto.STEFDataResponse) error {
	sent := sentResponse{ackRecordID: response.AckRecordId}
	for _, r := range response.BadDataRecordIdRanges {
		sent.badRanges = append(sent.badRanges, idRange{from: r.FromId, to: r.ToId})
	}
	s.responses <- sent
	return nil
}

func TestResponderBadData(t *testing.T) {
	stream := &fakeStream{responses: make(chan sentResponse, 10)}
	// Use a long ack interval so that only bad data responses are sent.
	resp := NewResponder(zap.NewNop(), stream, time.Hour)

	done := make(chan struct{})
	go func() {
		defer close(done)
		resp.Run()
	}()
	defer func() {
		resp.Stop()
		<-done
	}()

	receive := func() sentResponse {
		select {
		case sent := <-stream.responses:
			return sent
		case <-time.After(5 * time.Second):
			require.FailNow(t, "timed out waiting for bad data response")
			return sentResponse{}
		}
	}

	resp.ScheduleBadDataResponse(BadData{FromID: 1, ToID: 5})
	assert.Equal(t, sentResponse{ackRecordID: 5, badRanges: []idRange{{from: 1, to: 5}}}, receive())

	// The response is reused by the Responder. The ranges that were already reported
	// must not be reported again.
	resp.ScheduleBadDataResponse(BadData{FromID: 7, ToID: 9})
	assert.Equal(t, sentResponse{ackRecordID: 9, badRanges: []idRange{{from: 7, to: 9}}}, receive())

	require.NoError(t, resp.LastError())
}

func TestResponderComposeBadDataResponseBatch(t *testing.T) {
	resp := NewResponder(zap.NewNop(), &fakeStream{}, time.Hour)
	resp.ScheduleBadDataResponse(BadData{FromID: 12, ToID: 20})

	response := &stef_proto.STEFDataResponse{}
	resp.composeBadDataResponse(response, BadData{FromID: 3, ToID: 8})

	assert.Equal(t, uint64(20), response.AckRecordId)
	require.Len(t, response.BadDataRecordIdRanges, 2)
	assert.Equal(t, uint64(3), response.BadDataRecordIdRanges[0].FromId)
	assert.Equal(t, uint64(8), response.BadDataRecordIdRanges[0].ToId)
	assert.Equal(t, uint64(12), response.BadDataRecordIdRanges[1].FromId)
	assert.Equal(t, uint64(20), response.BadDataRecordIdRanges[1].ToId)
}

// errorStream fails each send with the next error from errs.
type errorStream struct {
	errs []error
	next int
}

func (s *errorStream) SendDataResponse(*stef_proto.STEFDataResponse) error {
	err := s.errs[s.next]
	s.next++
	return err
}

func TestResponderLastErrorOfDifferentTypes(t *testing.T) {
	first := errors.New("first")
	second := fmt.Errorf("second: %w", io.EOF)
	resp := NewResponder(zap.NewNop(), &errorStream{errs: []error{first, second}}, time.Hour)
	require.NoError(t, resp.LastError())

	done := make(chan struct{})
	go func() {
		defer close(done)
		resp.Run()
	}()
	defer func() {
		resp.Stop()
		<-done
	}()

	resp.ScheduleBadDataResponse(BadData{FromID: 1, ToID: 1})
	require.Eventually(t, func() bool { return errors.Is(resp.LastError(), first) }, 5*time.Second, time.Millisecond)
	resp.ScheduleBadDataResponse(BadData{FromID: 2, ToID: 2})
	require.Eventually(t, func() bool { return errors.Is(resp.LastError(), second) }, 5*time.Second, time.Millisecond)
}
