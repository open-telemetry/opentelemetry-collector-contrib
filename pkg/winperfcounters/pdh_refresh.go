// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package winperfcounters // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/winperfcounters"

import (
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/winperfcounters/internal/third_party/telegraf/win_perf_counters"
)

// pdhRefreshCooldown bounds how often the OS-wide PDH object cache may be
// refreshed. Receivers create watchers for many counters and continue on
// error, so without a cooldown a genuinely missing object would trigger one
// expensive rescan per counter.
const pdhRefreshCooldown = time.Second

// pdhRefresher serializes and rate-limits refreshes of PDH's per-process
// cache of registered counter objects. The mutex guarantees that a burst of
// concurrent callers performs at most one refresh, and the cooldown check is
// repeated while holding the mutex so callers that were waiting still see the
// refresh that just completed.
type pdhRefresher struct {
	mu          sync.Mutex
	lastRefresh time.Time
	now         func() time.Time
	enumObjects func() uint32
}

func newPdhRefresher(now func() time.Time, enumObjects func() uint32) *pdhRefresher {
	return &pdhRefresher{now: now, enumObjects: enumObjects}
}

// refresh requests an OS-wide refresh of the PDH object cache. It returns
// without performing a refresh when another caller refreshed within the
// cooldown; callers should still retry their failed operation because that
// recent refresh may have resolved the missing object. Refresh attempts are
// recorded before enumerating so persistent failures cannot trigger a rescan
// on every call.
func (r *pdhRefresher) refresh() {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	if !r.lastRefresh.IsZero() && now.Sub(r.lastRefresh) < pdhRefreshCooldown {
		return
	}
	r.lastRefresh = now

	// PDH_MORE_DATA is expected: the nil buffer only probes the required
	// size while refreshing the cache. Any other unexpected status is logged;
	// the retried counter operation remains authoritative either way.
	if ret := r.enumObjects(); ret != win_perf_counters.PDH_MORE_DATA && ret != win_perf_counters.ERROR_SUCCESS {
		zap.L().Warn("PDH object cache refresh returned unexpected status",
			zap.Uint32("status", ret),
			zap.String("status_text", win_perf_counters.PdhFormatError(ret)))
	}
}

// sharedPdhRefresher coordinates PDH object cache refreshes across all
// watchers and wildcard expansions in the process.
var sharedPdhRefresher = newPdhRefresher(time.Now, func() uint32 {
	return win_perf_counters.PdhEnumObjects(win_perf_counters.PERF_DETAIL_WIZARD)
})
