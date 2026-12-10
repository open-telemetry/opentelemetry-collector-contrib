// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filter // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/matcher/internal/filter"

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"

	"go.uber.org/multierr"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/timeutils"
)

type parseFunc func(string) (any, error)

type compareFunc func(a, b any) bool

type regexSortOption struct {
	regexKey string
	parseFunc
	compareFunc
}

func newRegexSortOption(regexKey string, parseFunc parseFunc, compareFunc compareFunc) (Option, error) {
	if regexKey == "" {
		return nil, errors.New("regex key must be specified")
	}
	return regexSortOption{
		regexKey:    regexKey,
		parseFunc:   parseFunc,
		compareFunc: compareFunc,
	}, nil
}

func (o regexSortOption) apply(items []*item) ([]*item, error) {
	// Parse every item up front so unparsable items are always dropped, regardless of the order sort.Slice compares them in.
	type parsedItem struct {
		item  *item
		value any
	}
	parsed := make([]parsedItem, 0, len(items))
	var errs error
	for _, it := range items {
		val, err := o.parseFunc(it.captures[o.regexKey])
		if err != nil {
			errs = multierr.Append(errs, err)
			continue
		}
		parsed = append(parsed, parsedItem{item: it, value: val})
	}

	sort.Slice(parsed, func(i, j int) bool {
		return o.compareFunc(parsed[i].value, parsed[j].value)
	})

	result := make([]*item, 0, len(parsed))
	for _, p := range parsed {
		result = append(result, p.item)
	}
	return result, errs
}

func SortNumeric(regexKey string, ascending bool) (Option, error) {
	return newRegexSortOption(regexKey,
		func(s string) (any, error) {
			return strconv.Atoi(s)
		},
		func(a, b any) bool {
			if ascending {
				return a.(int) < b.(int)
			}
			return a.(int) > b.(int)
		},
	)
}

func SortAlphabetical(regexKey string, ascending bool) (Option, error) {
	return newRegexSortOption(regexKey,
		func(s string) (any, error) {
			return s, nil
		},
		func(a, b any) bool {
			if ascending {
				return a.(string) < b.(string)
			}
			return a.(string) > b.(string)
		},
	)
}

func SortTemporal(regexKey string, ascending bool, layout, location string) (Option, error) {
	if layout == "" {
		return nil, errors.New("layout must be specified")
	}
	if location == "" {
		location = "UTC"
	}
	parser, err := timeutils.NewStrptimeParser(layout)
	if err != nil {
		return nil, err
	}
	loc, err := timeutils.GetLocation(&location, &layout)
	if err != nil {
		return nil, fmt.Errorf("load location %s: %w", loc, err)
	}
	return newRegexSortOption(regexKey,
		func(s string) (any, error) {
			return parser.Parse(s, loc)
		},
		func(a, b any) bool {
			if ascending {
				return a.(time.Time).Before(b.(time.Time))
			}
			return a.(time.Time).After(b.(time.Time))
		},
	)
}

type TopNOption int

//nolint:unparam
func (t TopNOption) apply(items []*item) ([]*item, error) {
	if len(items) <= int(t) {
		return items, nil
	}
	return items[:t], nil
}

type mtimeSortOption struct {
	ascending bool
}

type mtimeItem struct {
	mtime time.Time
	path  string
	item  *item
}

func (m mtimeSortOption) apply(items []*item) ([]*item, error) {
	mtimeItems := make([]mtimeItem, 0, len(items))
	var errs error
	for _, item := range items {
		path := item.value
		fi, err := os.Stat(path)
		if err != nil {
			errs = multierr.Append(errs, err)
			continue
		}

		mtimeItems = append(mtimeItems, mtimeItem{
			mtime: fi.ModTime(),
			path:  path,
			item:  item,
		})
	}

	var lessFunc func(i, j int) bool
	if m.ascending {
		lessFunc = func(i, j int) bool {
			// This checks if item i < j
			return mtimeItems[i].mtime.Before(mtimeItems[j].mtime)
		}
	} else {
		lessFunc = func(i, j int) bool {
			// This checks if item i > j, in order to reverse the sort (most recently modified file is first in the list)
			return mtimeItems[i].mtime.After(mtimeItems[j].mtime)
		}
	}

	sort.SliceStable(mtimeItems, lessFunc)

	filteredValues := make([]*item, 0, len(items))
	for _, mtimeItem := range mtimeItems {
		filteredValues = append(filteredValues, mtimeItem.item)
	}

	return filteredValues, errs
}

func SortMtime(ascending bool) Option {
	return mtimeSortOption{
		ascending: ascending,
	}
}
