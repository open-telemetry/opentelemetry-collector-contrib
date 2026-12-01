// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/lokireceiver/internal"

import (
	"compress/flate"
	"compress/gzip"
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/grafana/loki/pkg/push"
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

func ParseRequest(req *http.Request, maxSize int64) (*push.PushRequest, error) {
	if maxSize <= 0 {
		maxSize = DefaultMaxRequestBodySize
	}
	if req.ContentLength > maxSize {
		return nil, fmt.Errorf(messageSizeLargerErrFmt, req.ContentLength, maxSize)
	}

	var body io.Reader
	contentEncoding := req.Header.Get(contentEnc)

	switch contentEncoding {
	case "", "snappy":
		body = req.Body
	case "gzip":
		gzipReader, err := gzip.NewReader(req.Body)
		if err != nil {
			return nil, err
		}
		defer gzipReader.Close()
		body = gzipReader
	case "deflate":
		flateReader := flate.NewReader(req.Body)
		defer flateReader.Close()
		body = flateReader
	default:
		return nil, fmt.Errorf("Content-Encoding %q not supported", contentEncoding)
	}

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
