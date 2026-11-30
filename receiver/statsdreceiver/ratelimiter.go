// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package statsdreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver"

import (
	"cmp"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

const (
	defaultMaxClients      = 4096
	defaultClientTTL       = 5 * time.Minute
	topOffendingClientsMax = 10
	inlineSweepInterval    = time.Second
	maxTagKeyLength        = 256
)

type clientBucket struct {
	limiter  *rate.Limiter
	lastSeen time.Time
	exceeded int64
}

type clientOffender struct {
	key   string
	count int64
}

type rateLimitSummary struct {
	totalExceeded    int64
	overflowExceeded int64
	offendingClients int
	topClients       []clientOffender
}

type clientLimiter struct {
	rateLimit  rate.Limit
	burst      int
	keyTag     string
	enforce    bool
	maxClients int
	clientTTL  time.Duration
	now        func() time.Time

	ipClients  map[netip.Addr]*clientBucket
	tagClients map[string]*clientBucket
	overflow   *clientBucket
	lastSweep  time.Time
}

func newClientLimiter(cfg RateLimitConfig) *clientLimiter {
	if cfg.MaxLinesPerSecond <= 0 {
		return nil
	}
	burst := cfg.Burst
	if burst <= 0 {
		burst = cfg.MaxLinesPerSecond
	}
	maxClients := cfg.MaxClients
	if maxClients <= 0 {
		maxClients = defaultMaxClients
	}
	clientTTL := cfg.ClientTTL
	if clientTTL <= 0 {
		clientTTL = defaultClientTTL
	}
	lim := rate.Limit(cfg.MaxLinesPerSecond)
	return &clientLimiter{
		rateLimit:  lim,
		burst:      burst,
		keyTag:     cfg.KeyTag,
		enforce:    cfg.Enforce,
		maxClients: maxClients,
		clientTTL:  clientTTL,
		now:        time.Now,
		ipClients:  make(map[netip.Addr]*clientBucket),
		tagClients: make(map[string]*clientBucket),
		overflow:   &clientBucket{limiter: rate.NewLimiter(lim, burst)},
	}
}

func (l *clientLimiter) allow(now time.Time, raw string, addr net.Addr) bool {
	bucket := l.bucketFor(now, raw, addr)
	if bucket.limiter.AllowN(now, 1) {
		return true
	}
	bucket.exceeded++
	return !l.enforce
}

func (l *clientLimiter) bucketFor(now time.Time, raw string, addr net.Addr) *clientBucket {
	if l.keyTag != "" {
		if tagVal := extractTagValue(raw, l.keyTag); tagVal != "" {
			if len(tagVal) > maxTagKeyLength {
				return l.overflow
			}
			return l.bucketForTag(now, tagVal)
		}
	}
	if ip, ok := addrNetIP(addr); ok {
		return l.bucketForIP(now, ip)
	}
	if addr != nil {
		if key := addr.String(); key != "" && len(key) <= maxTagKeyLength {
			return l.bucketForTag(now, key)
		}
	}
	return l.overflow
}

func (l *clientLimiter) bucketForIP(now time.Time, ip netip.Addr) *clientBucket {
	if b, ok := l.ipClients[ip]; ok {
		b.lastSeen = now
		return b
	}
	if !l.ensureCapacity(now) {
		return l.overflow
	}
	b := &clientBucket{
		limiter:  rate.NewLimiter(l.rateLimit, l.burst),
		lastSeen: now,
	}
	l.ipClients[ip] = b
	return b
}

func (l *clientLimiter) bucketForTag(now time.Time, key string) *clientBucket {
	if b, ok := l.tagClients[key]; ok {
		b.lastSeen = now
		return b
	}
	if !l.ensureCapacity(now) {
		return l.overflow
	}
	b := &clientBucket{
		limiter:  rate.NewLimiter(l.rateLimit, l.burst),
		lastSeen: now,
	}
	l.tagClients[strings.Clone(key)] = b
	return b
}

func (l *clientLimiter) trackedCount() int {
	return len(l.ipClients) + len(l.tagClients)
}

func (l *clientLimiter) ensureCapacity(now time.Time) bool {
	if l.trackedCount() < l.maxClients {
		return true
	}
	if l.lastSweep.IsZero() || now.Sub(l.lastSweep) >= inlineSweepInterval {
		l.sweep(now)
	}
	return l.trackedCount() < l.maxClients
}

func (l *clientLimiter) flush(now time.Time) rateLimitSummary {
	var summary rateLimitSummary
	var offenders []clientOffender

	for ip, b := range l.ipClients {
		if b.exceeded > 0 {
			summary.totalExceeded += b.exceeded
			offenders = append(offenders, clientOffender{key: ip.String(), count: b.exceeded})
			b.exceeded = 0
		}
		if now.Sub(b.lastSeen) > l.clientTTL {
			delete(l.ipClients, ip)
		}
	}
	for key, b := range l.tagClients {
		if b.exceeded > 0 {
			summary.totalExceeded += b.exceeded
			offenders = append(offenders, clientOffender{key: key, count: b.exceeded})
			b.exceeded = 0
		}
		if now.Sub(b.lastSeen) > l.clientTTL {
			delete(l.tagClients, key)
		}
	}
	l.lastSweep = now

	if l.overflow.exceeded > 0 {
		summary.overflowExceeded = l.overflow.exceeded
		summary.totalExceeded += l.overflow.exceeded
		l.overflow.exceeded = 0
	}

	summary.offendingClients = len(offenders)
	if len(offenders) > 0 {
		slices.SortFunc(offenders, func(a, b clientOffender) int {
			if c := cmp.Compare(b.count, a.count); c != 0 {
				return c
			}
			return cmp.Compare(a.key, b.key)
		})
		if len(offenders) > topOffendingClientsMax {
			offenders = offenders[:topOffendingClientsMax]
		}
		summary.topClients = offenders
	}
	return summary
}

func (l *clientLimiter) sweep(now time.Time) {
	for ip, b := range l.ipClients {
		if now.Sub(b.lastSeen) > l.clientTTL {
			l.overflow.exceeded += b.exceeded
			delete(l.ipClients, ip)
		}
	}
	for key, b := range l.tagClients {
		if now.Sub(b.lastSeen) > l.clientTTL {
			l.overflow.exceeded += b.exceeded
			delete(l.tagClients, key)
		}
	}
	l.lastSweep = now
}

func extractTagValue(raw, key string) string {
	search := raw
	for {
		idx := strings.Index(search, "|#")
		if idx < 0 {
			return ""
		}
		tags := search[idx+2:]
		if nextSection := strings.IndexByte(tags, '|'); nextSection >= 0 {
			search = tags[nextSection:]
			tags = tags[:nextSection]
		} else {
			search = ""
		}
		for {
			comma := strings.IndexByte(tags, ',')
			var tag string
			if comma >= 0 {
				tag = tags[:comma]
				tags = tags[comma+1:]
			} else {
				tag = tags
			}
			if len(tag) > len(key)+1 && tag[len(key)] == ':' && strings.HasPrefix(tag, key) {
				return tag[len(key)+1:]
			}
			if comma < 0 {
				break
			}
		}
	}
}

func addrNetIP(addr net.Addr) (netip.Addr, bool) {
	switch a := addr.(type) {
	case *net.UDPAddr:
		ip := a.AddrPort().Addr().Unmap()
		return ip, ip.IsValid()
	case *net.TCPAddr:
		ip := a.AddrPort().Addr().Unmap()
		return ip, ip.IsValid()
	default:
		return netip.Addr{}, false
	}
}

func formatClientOffenders(offenders []clientOffender) []string {
	out := make([]string, len(offenders))
	for i, o := range offenders {
		out[i] = o.key + "=" + strconv.FormatInt(o.count, 10)
	}
	return out
}
