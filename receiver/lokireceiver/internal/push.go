// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/lokireceiver/internal"

import (
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/grafana/loki/pkg/push"
	"go.opentelemetry.io/collector/config/configcompression"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression"
)

var (
	contentType = http.CanonicalHeaderKey("Content-Type")
	contentEnc  = http.CanonicalHeaderKey("Content-Encoding")
)

const (
	applicationJSON = "application/json"

	// DefaultMaxRequestBodySize matches confighttp's default 20 MiB request body limit.
	DefaultMaxRequestBodySize int64 = 20 * 1024 * 1024
)

// RequestParser decodes Loki push requests using receiver-scoped leasers.
type RequestParser struct {
	gzipLeaser    xcompression.ReadLeaser
	deflateLeaser xcompression.ReadLeaser
}

func NewRequestParser() (*RequestParser, error) {
	factory := xcompression.NewReaderFactory()
	gzipLeaser, err := factory.NewReadLeaser(configcompression.TypeGzip, configcompression.CompressionParams{})
	if err != nil {
		return nil, err
	}
	deflateLeaser, err := factory.NewReadLeaser(configcompression.TypeDeflate, configcompression.CompressionParams{})
	if err != nil {
		return nil, err
	}
	return &RequestParser{gzipLeaser: gzipLeaser, deflateLeaser: deflateLeaser}, nil
}

func (p *RequestParser) ParseRequest(req *http.Request, maxSize int64) (*push.PushRequest, error) {
	if maxSize <= 0 {
		maxSize = DefaultMaxRequestBodySize
	}
	if req.ContentLength > maxSize {
		return nil, fmt.Errorf(messageSizeLargerErrFmt, req.ContentLength, maxSize)
	}

	var leaser xcompression.ReadLeaser
	switch contentEncoding := req.Header.Get(contentEnc); contentEncoding {
	case "", "snappy":
		return parseRequestBody(req, req.Body, maxSize)
	case "gzip":
		leaser = p.gzipLeaser
	case "deflate":
		leaser = p.deflateLeaser
	default:
		return nil, fmt.Errorf("Content-Encoding %q not supported", contentEncoding)
	}

	var result *push.PushRequest
	err := leaser.LeaseReader(func(reader xcompression.ResettableReader) error {
		if err := reader.Reset(req.Body); err != nil {
			return err
		}
		defer func() { _ = reader.Close() }()
		var parseErr error
		result, parseErr = parseRequestBody(req, reader, maxSize)
		return parseErr
	})
	return result, err
}

func parseRequestBody(req *http.Request, body io.Reader, maxSize int64) (*push.PushRequest, error) {
	var pushRequest push.PushRequest
	reqContentType := req.Header.Get(contentType)
	reqContentType, _ /* params */, err := mime.ParseMediaType(reqContentType)
	if err != nil {
		return nil, err
	}

	switch reqContentType {
	case applicationJSON:
		err = decodePushRequest(newMaxSizeReader(body, maxSize), &pushRequest)
		if err != nil {
			return nil, err
		}

	default:
		// When no content-type header is set or when it is set to
		// `application/x-protobuf`: expect snappy compression.
		if err := parseProtoReader(body, req.ContentLength, maxSize, &pushRequest); err != nil {
			return nil, err
		}
		return &pushRequest, nil
	}

	return &pushRequest, nil
}
