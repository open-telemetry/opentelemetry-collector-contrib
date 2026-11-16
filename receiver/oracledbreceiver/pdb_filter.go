// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oracledbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/oracledbreceiver"

import (
	"slices"
	"strings"
)

// pdbFilterPlaceholder marks the end of the WHERE clause of an event query
// template, whose rows carry their container name in C.NAME.
const pdbFilterPlaceholder = "{pdb_filter}"

// maxInListSize is the most expressions Oracle accepts in one IN list; a longer
// list fails with ORA-01795, so longer lists are split.
const maxInListSize = 1000

// pdbFilter decides which containers are reported on, from the pdbs and
// exclude_pdbs settings. Names match case-insensitively; Oracle stores the
// names of containers created without quotes in upper case.
type pdbFilter struct {
	include []string
	exclude []string
}

func newPDBFilter(cfg *Config) pdbFilter {
	return pdbFilter{
		include: upperAll(cfg.PDBs),
		exclude: upperAll(cfg.ExcludePDBs),
	}
}

func upperAll(names []string) []string {
	uppered := make([]string, len(names))
	for i, name := range names {
		uppered[i] = strings.ToUpper(name)
	}
	return uppered
}

// allows reports whether rows of the named container are reported on.
func (f pdbFilter) allows(container string) bool {
	container = strings.ToUpper(container)
	if slices.Contains(f.exclude, container) {
		return false
	}
	return len(f.include) == 0 || slices.Contains(f.include, container)
}

// apply resolves the placeholder of query into a condition that keeps only the
// rows of allowed containers, so that the filter applies before FETCH FIRST
// limits the rows. When every container is allowed the placeholder is removed.
func (f pdbFilter) apply(query string) string {
	return strings.ReplaceAll(query, pdbFilterPlaceholder, f.condition())
}

func (f pdbFilter) condition() string {
	var condition string
	if len(f.include) > 0 {
		terms := inTerms("IN", f.include)
		if len(terms) == 1 {
			condition += " AND " + terms[0]
		} else {
			condition += " AND (" + strings.Join(terms, " OR ") + ")"
		}
	}
	// A session outside any container has a NULL name, which NOT IN would drop
	// as well. Oracle treats '' as NULL, so NVL cannot substitute an empty name.
	if len(f.exclude) > 0 {
		terms := inTerms("NOT IN", f.exclude)
		excluded := strings.Join(terms, " AND ")
		if len(terms) > 1 {
			excluded = "(" + excluded + ")"
		}
		condition += " AND (C.NAME IS NULL OR " + excluded + ")"
	}
	return condition
}

// inTerms renders an op (IN or NOT IN) condition on C.NAME for each run of at
// most maxInListSize of names.
func inTerms(op string, names []string) []string {
	var terms []string
	for chunk := range slices.Chunk(names, maxInListSize) {
		terms = append(terms, "UPPER(C.NAME) "+op+" ("+quoteLiterals(chunk)+")")
	}
	return terms
}

// quoteLiterals renders names as Oracle string literals for an IN list.
func quoteLiterals(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = "'" + strings.ReplaceAll(name, "'", "''") + "'"
	}
	return strings.Join(quoted, ", ")
}

// excludesPDBRow reports whether a row of a per-PDB query of a CDB-root
// connection belongs to a container the filter leaves out. A row without
// PDB_NAME describes the whole CDB and is kept. Rows of any other connection
// describe the database the receiver is connected to, even when they carry the
// container name, and are kept too.
func (s *oracleScraper) excludesPDBRow(row metricRow) bool {
	name := row["PDB_NAME"]
	return s.isCDBRoot && name != "" && !s.pdbFilter.allows(name)
}
