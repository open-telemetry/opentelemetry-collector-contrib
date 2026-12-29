// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oracledbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/oracledbreceiver"

import (
	"regexp"
	"slices"
	"strings"
)

// pdbFilterPlaceholder marks where an event query template filters rows by
// their container name, in C.NAME.
const pdbFilterPlaceholder = "{pdb_filter}"

// pdbBlockersPlaceholder ends the query sample subquery that selects blocking
// sessions. With a filter it limits the subquery to the chains of blockers of
// sessions in allowed containers, so blockers are reported whatever their own
// container. Without a filter it is removed and every blocker is selected.
const pdbBlockersPlaceholder = "{pdb_filter_blockers}"

// pdbBlockersClause follows the chain of blockers from each blocked session in
// an allowed container, up to 10 blockers deep.
const pdbBlockersClause = `
                    START WITH SID IN (SELECT W.SID
                                       FROM V$SESSION W
                                         LEFT JOIN V$CONTAINERS C
                                           ON C.CON_ID = W.CON_ID
                                       WHERE W.BLOCKING_SESSION IS NOT NULL` + pdbFilterPlaceholder + `)
                    CONNECT BY NOCYCLE SID = PRIOR BLOCKING_SESSION AND LEVEL <= 10`

// maxInListSize is the most expressions Oracle accepts in one IN list; a longer
// list fails with ORA-01795, so longer lists are split.
const maxInListSize = 1000

// pdbFilter decides which containers are reported on, from the pdbs and
// exclude_pdbs settings. Names match case-insensitively; Oracle stores the
// names of containers created without quotes in upper case.
type pdbFilter struct {
	include pdbNames
	exclude pdbNames
}

func newPDBFilter(cfg *Config) pdbFilter {
	return pdbFilter{
		include: splitPDBNames(cfg.PDBs),
		exclude: splitPDBNames(cfg.ExcludePDBs),
	}
}

// pdbNames holds the names of one setting, split into the names without
// wildcards, which the queries compare with IN, and the patterns, which they
// compare with LIKE.
type pdbNames struct {
	// literals are the upper-case names without wildcards, in configured order.
	literals   []string
	literalSet map[string]struct{}
	patterns   []pdbPattern
}

// pdbPattern is a container name in which * matches any run of characters
// and ? matches exactly one character. Every other character is literal.
type pdbPattern struct {
	// like is the upper-case pattern for a LIKE condition with ESCAPE '\'.
	like string
	// re matches the upper-case names the pattern matches.
	re *regexp.Regexp
}

func splitPDBNames(names []string) pdbNames {
	var split pdbNames
	for _, name := range names {
		if !strings.ContainsAny(name, "*?") {
			name = strings.ToUpper(name)
			if split.literalSet == nil {
				split.literalSet = make(map[string]struct{})
			}
			split.literals = append(split.literals, name)
			split.literalSet[name] = struct{}{}
			continue
		}
		split.patterns = append(split.patterns, newPDBPattern(name))
	}
	return split
}

func newPDBPattern(name string) pdbPattern {
	var like, re strings.Builder
	re.WriteString(`(?s)^`)
	for _, r := range strings.ToUpper(name) {
		switch r {
		case '*':
			like.WriteRune('%')
			re.WriteString(".*")
		case '?':
			like.WriteRune('_')
			re.WriteRune('.')
		case '\\', '%', '_':
			like.WriteRune('\\')
			like.WriteRune(r)
			re.WriteString(regexp.QuoteMeta(string(r)))
		default:
			like.WriteRune(r)
			re.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	re.WriteRune('$')
	return pdbPattern{like: like.String(), re: regexp.MustCompile(re.String())}
}

func (n pdbNames) empty() bool {
	return len(n.literals) == 0 && len(n.patterns) == 0
}

// matches reports whether the upper-case container name is one of the literals
// or matches one of the patterns. Oracle compares VARCHAR2 names with = exactly,
// trailing spaces included, so the literals are looked up as they are.
func (n pdbNames) matches(container string) bool {
	if _, ok := n.literalSet[container]; ok {
		return true
	}
	for _, p := range n.patterns {
		if p.re.MatchString(container) {
			return true
		}
	}
	return false
}

// allows reports whether rows of the named container are reported on.
func (f pdbFilter) allows(container string) bool {
	container = strings.ToUpper(container)
	if f.exclude.matches(container) {
		return false
	}
	return f.include.empty() || f.include.matches(container)
}

// apply resolves the placeholders of query into conditions that keep only the
// rows of allowed containers, so that the filter applies before FETCH FIRST
// limits the rows. When every container is allowed the placeholders are removed.
func (f pdbFilter) apply(query string) string {
	condition := f.condition()
	blockers := ""
	if condition != "" {
		blockers = pdbBlockersClause
	}
	query = strings.ReplaceAll(query, pdbBlockersPlaceholder, blockers)
	return strings.ReplaceAll(query, pdbFilterPlaceholder, condition)
}

// The names are Oracle string literals rather than bind parameters because
// go-ora binds by position and the event queries already use :1 and :2. Names
// without wildcards are listed with IN and only names with wildcards use LIKE.
func (f pdbFilter) condition() string {
	var condition string
	if !f.include.empty() {
		terms := inTerms("IN", f.include.literals)
		terms = append(terms, likeTerms(f.include.patterns)...)
		if len(terms) == 1 && len(f.include.patterns) == 0 {
			condition += " AND " + terms[0]
		} else {
			condition += " AND (" + strings.Join(terms, " OR ") + ")"
		}
	}
	// A session outside any container has a NULL name, which NOT IN and NOT LIKE
	// would drop as well. Oracle treats '' as NULL, so NVL cannot substitute an
	// empty name.
	if !f.exclude.empty() {
		terms := inTerms("NOT IN", f.exclude.literals)
		if len(f.exclude.patterns) > 0 {
			terms = append(terms, "NOT ("+strings.Join(likeTerms(f.exclude.patterns), " OR ")+")")
		}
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

// likeTerms renders a LIKE condition on C.NAME for each of patterns.
func likeTerms(patterns []pdbPattern) []string {
	likes := make([]string, len(patterns))
	for i, p := range patterns {
		likes[i] = "UPPER(C.NAME) LIKE '" + strings.ReplaceAll(p.like, "'", "''") + "' ESCAPE '\\'"
	}
	return likes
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
