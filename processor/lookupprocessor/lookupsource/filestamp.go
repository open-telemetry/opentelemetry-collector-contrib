// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupsource // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"

import "time"

// stampSettleWindow is how long a file's last change must already be in the
// past before an equal stamp is trusted to mean the content is unchanged.
// Filesystems take timestamps from a coarse clock, so two writes landing in the
// same tick with the same size share a stamp; re-reading while the stamp is this
// fresh closes that gap at the cost of one extra read per write.
const stampSettleWindow = 2 * time.Second

// fileStamp identifies a file version without reading it: the file's identity,
// size, and modification and change times. The change time moves on every write
// and cannot be set back by tools that restore the modification time, such as
// cp -p, and the identity catches a file replaced by rename.
type fileStamp struct {
	id         fileID
	size       int64
	modTime    time.Time
	changeTime time.Time
	// complete is false when the platform or filesystem gave no change time.
	// Such a stamp never proves a file unchanged.
	complete bool
}

// matches reports whether two stamps describe the same file version. It uses
// time.Equal, since == on time.Time also compares the monotonic reading and
// location and would report a difference for the same instant.
func (s fileStamp) matches(o fileStamp) bool {
	return s.complete == o.complete &&
		s.size == o.size &&
		s.modTime.Equal(o.modTime) &&
		s.changeTime.Equal(o.changeTime) &&
		s.id.same(o.id)
}

// settledAt reports whether the file's last change was far enough before now
// for the stamp to identify its content.
func (s fileStamp) settledAt(now time.Time) bool {
	if !s.complete {
		return false
	}
	last := s.changeTime
	if s.modTime.After(last) {
		last = s.modTime
	}
	return now.Sub(last) >= stampSettleWindow
}
