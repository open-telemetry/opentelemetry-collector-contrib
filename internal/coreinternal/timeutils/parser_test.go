// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package timeutils

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseGoTimeBadLocation(t *testing.T) {
	_, err := ParseGotime(time.RFC822, "02 Jan 06 15:04 BST", time.UTC)
	require.ErrorContains(t, err, "failed to load location BST")
}

// TestParseGotimeLocalPreserved verifies that when no timezone abbreviation is
// present in the layout, the returned time.Time keeps time.Local as its location
// regardless of what the system timezone name happens to be (e.g. "WET", "CET").
func TestParseGotimeLocalPreserved(t *testing.T) {
	result, err := ParseGotime("2006-01-02", "2023-02-15", time.Local)
	require.NoError(t, err)
	require.Equal(t, time.Local, result.Location(),
		"location should be time.Local, not the system zone name")
}

// TestParseGotimeExplicitUTCAbbreviationPreserved verifies that when a timezone
// abbreviation is present in the layout and the input contains "UTC", the
// returned time.Time keeps time.UTC as its location, not time.Local.
func TestParseGotimeExplicitUTCAbbreviationPreserved(t *testing.T) {
	result, err := ParseGotime("Mon Jan 2 15:04:05 MST 2006", "Mon Jan 2 15:04:05 UTC 2006", time.Local)
	require.NoError(t, err)
	require.Equal(t, time.UTC, result.Location(),
		"location should be time.UTC when input contains an explicit UTC abbreviation")
}

func TestGetLocation(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)

	testCases := []struct {
		name      string
		location  string
		layout    string
		expected  *time.Location
		expectErr string
	}{
		{
			name:     "explicit-location",
			location: "America/New_York",
			layout:   "%Y-%m-%d %H:%M:%S %Z",
			expected: ny,
		},
		{
			name:     "strptime-percent-Z-suffix",
			layout:   "%Y-%m-%d %H:%M:%S %Z",
			expected: time.Local,
		},
		{
			name:     "strptime-literal-Z-suffix",
			layout:   "%Y-%m-%dT%H:%M:%SZ",
			expected: time.UTC,
		},
		{
			name:     "gotime-Z-suffix",
			layout:   "2006-01-02T15:04:05Z",
			expected: time.UTC,
		},
		{
			name:     "no-Z-suffix",
			layout:   "%Y-%m-%d %H:%M:%S",
			expected: time.Local,
		},
		{
			name:      "invalid-location",
			location:  "not_a_location",
			layout:    "%Y-%m-%d %H:%M:%S",
			expectErr: "failed to load location not_a_location",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := GetLocation(&tc.location, &tc.layout)
			if tc.expectErr != "" {
				require.ErrorContains(t, err, tc.expectErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expected, loc)
		})
	}
}

func Test_setTimestampYear(t *testing.T) {
	t.Run("Normal", func(t *testing.T) {
		Now = func() time.Time {
			return time.Date(2020, 0o6, 16, 3, 31, 34, 525, time.UTC)
		}

		noYear := time.Date(0, 0o6, 16, 3, 31, 34, 525, time.UTC)
		yearAdded := SetTimestampYear(noYear)
		expected := time.Date(2020, 0o6, 16, 3, 31, 34, 525, time.UTC)
		require.Equal(t, expected, yearAdded)
	})

	t.Run("FutureOneDay", func(t *testing.T) {
		Now = func() time.Time {
			return time.Date(2020, 0o1, 16, 3, 31, 34, 525, time.UTC)
		}

		noYear := time.Date(0, 0o1, 17, 3, 31, 34, 525, time.UTC)
		yearAdded := SetTimestampYear(noYear)
		expected := time.Date(2020, 0o1, 17, 3, 31, 34, 525, time.UTC)
		require.Equal(t, expected, yearAdded)
	})

	t.Run("FutureEightDays", func(t *testing.T) {
		Now = func() time.Time {
			return time.Date(2020, 0o1, 16, 3, 31, 34, 525, time.UTC)
		}

		noYear := time.Date(0, 0o1, 24, 3, 31, 34, 525, time.UTC)
		yearAdded := SetTimestampYear(noYear)
		expected := time.Date(2019, 0o1, 24, 3, 31, 34, 525, time.UTC)
		require.Equal(t, expected, yearAdded)
	})

	t.Run("RolloverYear", func(t *testing.T) {
		Now = func() time.Time {
			return time.Date(2020, 0o1, 0o1, 3, 31, 34, 525, time.UTC)
		}

		noYear := time.Date(0, 12, 31, 3, 31, 34, 525, time.UTC)
		yearAdded := SetTimestampYear(noYear)
		expected := time.Date(2019, 12, 31, 3, 31, 34, 525, time.UTC)
		require.Equal(t, expected, yearAdded)
	})
}

func TestValidateGotime(t *testing.T) {
	type args struct {
		layout string
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{
			name: "valid format",
			args: args{
				layout: "2006-01-02 15:04:05.999999",
			},
			wantErr: "",
		},
		{
			name: "valid format 2",
			args: args{
				layout: "2006-01-02 15:04:05,999999",
			},
			wantErr: "",
		},
		{
			name: "invalid fractional second",
			args: args{
				layout: "2006-01-02 15:04:05:999999",
			},
			wantErr: "invalid fractional seconds directive: ':999999'. must be preceded with '.' or ','",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateGotime(tt.args.layout)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestParseLocalizedStrptime(t *testing.T) {
	tests := []struct {
		name     string
		format   string
		value    any
		language string
		expected time.Time
		location *time.Location
	}{
		{
			name:     "Foreign language",
			format:   "%B %d %A, %Y, %r",
			value:    "Febrero 25 jueves, 1993, 02:03:04 p.m.",
			expected: time.Date(1993, 2, 25, 14, 3, 4, 0, time.Local),
			location: time.Local,
			language: "es-ES",
		},
		{
			name:     "Foreign language with location",
			format:   "%A %h %e %Y",
			value:    "mercoledì set 4 2024",
			expected: time.Date(2024, 9, 4, 0, 0, 0, 0, time.UTC),
			location: time.UTC,
			language: "it-IT",
		},
		{
			name:     "String value",
			format:   "%B %d %A, %Y, %I:%M:%S %p",
			value:    "March 12 Friday, 2004, 02:03:04 AM",
			expected: time.Date(2004, 3, 12, 2, 3, 4, 0, time.Local),
			location: time.Local,
			language: "en",
		},
		{
			name:     "Bytes value",
			format:   "%h %d %a, %y, %I:%M:%S %p",
			value:    []byte("Jun 10 Fri, 04, 02:03:04 AM"),
			expected: time.Date(2004, 6, 10, 2, 3, 4, 0, time.Local),
			location: time.Local,
			language: "en-US",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parser, err := NewStrptimeParser(tt.format)
			require.NoError(t, err)
			result, err := parser.ParseLocalized(tt.value, tt.location, tt.language)
			require.NoError(t, err)
			assert.Equal(t, tt.expected.UnixNano(), result.UnixNano())
		})
	}
}

func TestParseLocalizedStrptimeInvalidType(t *testing.T) {
	value := time.Now().UnixNano()
	parser, err := NewStrptimeParser("%c")
	require.NoError(t, err)
	_, err = parser.ParseLocalized(value, time.Local, "en")
	require.Error(t, err)
	require.ErrorContains(t, err, "cannot be parsed as a time")
}

func TestParseLocalizedGotime(t *testing.T) {
	tests := []struct {
		name     string
		format   string
		value    any
		language string
		expected time.Time
		location *time.Location
	}{
		{
			name:     "Foreign language",
			format:   "January 02 Monday, 2006, 03:04:05 pm",
			value:    "Febrero 25 jueves, 1993, 02:03:04 p.m.",
			expected: time.Date(1993, 2, 25, 14, 3, 4, 0, time.Local),
			location: time.Local,
			language: "es-ES",
		},
		{
			name:     "Foreign language with location",
			format:   "Monday Jan _2 2006",
			value:    "mercoledì set 4 2024",
			expected: time.Date(2024, 9, 4, 0, 0, 0, 0, time.UTC),
			location: time.UTC,
			language: "it-IT",
		},
		{
			name:     "String value",
			format:   "January 02 Monday, 2006, 03:04:05 PM",
			value:    "March 12 Friday, 2004, 02:03:04 AM",
			expected: time.Date(2004, 3, 12, 2, 3, 4, 0, time.Local),
			location: time.Local,
			language: "en",
		},
		{
			name:     "Bytes value",
			format:   "Jan 02 Mon, 06, 03:04:05 PM",
			value:    []byte("Jun 10 Fri, 04, 02:03:04 AM"),
			expected: time.Date(2004, 6, 10, 2, 3, 4, 0, time.Local),
			location: time.Local,
			language: "en-US",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ParseLocalizedGotime(tt.format, tt.value, tt.location, tt.language)
			require.NoError(t, err)
			assert.Equal(t, tt.expected.UnixNano(), result.UnixNano())
		})
	}
}

func TestParseLocalizedGotimeInvalidType(t *testing.T) {
	value := time.Now().UnixNano()
	_, err := ParseLocalizedGotime("Mon", value, time.Local, "en")
	require.Error(t, err)
	require.ErrorContains(t, err, "cannot be parsed as a time")
}

func TestValidateLocale(t *testing.T) {
	require.NoError(t, ValidateLocale("es"))
	require.NoError(t, ValidateLocale("en-US"))
	require.NoError(t, ValidateLocale("ca-ES-valencia"))
}

func TestValidateLocaleUnsupported(t *testing.T) {
	err := ValidateLocale("foo-bar")
	require.ErrorContains(t, err, "unsupported locale 'foo-bar'")
}

func TestLoadLocationCache(t *testing.T) {
	loc1, err := loadLocation("America/New_York")
	require.NoError(t, err)
	loc2, err := loadLocation("America/New_York")
	require.NoError(t, err)
	assert.Same(t, loc1, loc2)

	// Built-in names bypass the cache so time.Local is never pinned.
	for _, builtin := range []string{"", "UTC", "Local"} {
		_, err = loadLocation(builtin)
		require.NoError(t, err)
		_, cached := locationCache.Load(builtin)
		assert.False(t, cached, "built-in location %q should not be cached", builtin)
	}

	// Invalid names must never be cached to prevent unbounded memory growth.
	invalidName := "Invalid/Does_Not_Exist"
	_, err = loadLocation(invalidName)
	require.Error(t, err)
	_, cached := locationCache.Load(invalidName)
	assert.False(t, cached)
}

func TestParseGotimeConcurrentZoneLookup(t *testing.T) {
	const goroutines = 16
	const iterations = 100

	var wg sync.WaitGroup
	for range goroutines {
		wg.Go(func() {
			for range iterations {
				got, err := ParseGotime("2006-01-02T15:04:05 MST", "1986-10-01T00:17:33 MST", time.UTC)
				assert.NoError(t, err)
				zone, offset := got.Zone()
				assert.Equal(t, "MST", zone)
				assert.Equal(t, -7*60*60, offset)

				_, err = ParseGotime(time.RFC822, "02 Jan 06 15:04 BST", time.UTC)
				assert.Error(t, err)
			}
		})
	}
	wg.Wait()
}

func BenchmarkParseGotimeZoneAbbreviation(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_, err := ParseGotime("2006-01-02T15:04:05 MST", "1986-10-01T00:17:33 MST", time.UTC)
		if err != nil {
			b.Fatal(err)
		}
	}
}
