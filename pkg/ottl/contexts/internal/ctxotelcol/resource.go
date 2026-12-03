// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ctxotelcol // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/ctxotelcol"

import (
	"context"
	"fmt"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/ctxerror"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/ctxutil"
)

// resourceSnapshot is a private deep copy of the collector's telemetry resource.
// It is taken once when the path parser is created so that OTTL never holds a
// reference to the resource shared by all components.
type resourceSnapshot struct {
	resource  pcommon.Resource
	schemaURL string
}

func newResourceSnapshot(set component.TelemetrySettings) resourceSnapshot {
	res := pcommon.NewResource()
	set.Resource.CopyTo(res)
	return resourceSnapshot{resource: res, schemaURL: set.ResourceSchemaURL}
}

func accessResource[K any](path ottl.Path[K], res resourceSnapshot) (ottl.GetSetter[K], error) {
	nextPath := path.Next()
	if nextPath == nil {
		return nil, ctxerror.New(path.Name(), path.String(), Name, DocRef)
	}
	switch nextPath.Name() {
	case "attributes":
		if nextPath.Keys() == nil {
			return accessResourceAttributes[K](res), nil
		}
		return accessResourceAttributesKey(res, nextPath.Keys()), nil
	case "schema_url":
		return ottl.StandardGetSetter[K]{
			Getter: func(context.Context, K) (any, error) {
				return res.schemaURL, nil
			},
			Setter: func(context.Context, K, any) error {
				return fmt.Errorf(readOnlyPathErrMsg, "otelcol.resource.schema_url")
			},
		}, nil
	default:
		return nil, ctxerror.New(nextPath.Name(), nextPath.String(), Name, DocRef)
	}
}

func accessResourceAttributes[K any](res resourceSnapshot) ottl.StandardGetSetter[K] {
	return ottl.StandardGetSetter[K]{
		Getter: func(context.Context, K) (any, error) {
			m := pcommon.NewMap()
			res.resource.Attributes().CopyTo(m)
			return m, nil
		},
		Setter: func(context.Context, K, any) error {
			return fmt.Errorf(readOnlyPathErrMsg, "otelcol.resource.attributes")
		},
	}
}

func accessResourceAttributesKey[K any](res resourceSnapshot, keys []ottl.Key[K]) ottl.StandardGetSetter[K] {
	return ottl.StandardGetSetter[K]{
		Getter: func(ctx context.Context, tCtx K) (any, error) {
			val, err := ctxutil.GetMapValue(ctx, tCtx, res.resource.Attributes(), keys)
			if err != nil {
				return nil, err
			}
			// Copy non-scalar values so callers can never mutate the snapshot.
			switch v := val.(type) {
			case pcommon.Map:
				m := pcommon.NewMap()
				v.CopyTo(m)
				return m, nil
			case pcommon.Slice:
				s := pcommon.NewSlice()
				v.CopyTo(s)
				return s, nil
			}
			return val, nil
		},
		Setter: func(context.Context, K, any) error {
			return fmt.Errorf(readOnlyPathErrMsg, "otelcol.resource.attributes")
		},
	}
}
