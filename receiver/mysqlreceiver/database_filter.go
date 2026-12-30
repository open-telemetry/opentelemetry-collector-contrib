// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mysqlreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver"

import (
	"regexp"
	"strings"
)

// likeEscape is the escape character of the LIKE patterns the filter writes. It
// is bound as a parameter rather than written as the literal '\\', which the
// server rejects when the NO_BACKSLASH_ESCAPES SQL mode is enabled.
const likeEscape = `\`

// likePatternReplacer turns a database pattern into a LIKE pattern in a single
// pass, so the % and _ that * and ? map to are not escaped again.
var likePatternReplacer = strings.NewReplacer(
	`\`, `\\`,
	`%`, `\%`,
	`_`, `\_`,
	`*`, `%`,
	`?`, `_`,
)

// databaseFilter decides which databases (schemas) are reported on, from the
// databases and exclude_databases settings. Names match case-insensitively, *
// matches any run of characters and ? matches a single character.
type databaseFilter struct {
	include databaseNames
	exclude databaseNames
}

// databaseNames holds the names of one setting, split into the names without
// wildcards, which the queries compare with IN, and the patterns, which they
// compare with LIKE.
type databaseNames struct {
	// literals are the lowercased names without wildcards, in configured order.
	literals []string
	// literalSet holds the literals without trailing spaces, because the binary
	// collation the queries compare names under ignores them when comparing with
	// = or IN, as every PAD SPACE collation does.
	literalSet map[string]struct{}
	patterns   []databasePattern
}

// databasePattern is a pattern of the databases or exclude_databases settings,
// compiled to the regexp metric rows are matched with and the LIKE pattern
// query rows are matched with.
type databasePattern struct {
	regexp *regexp.Regexp
	like   string
}

func newDatabaseFilter(cfg *Config) databaseFilter {
	return databaseFilter{
		include: splitDatabaseNames(cfg.Databases),
		exclude: splitDatabaseNames(cfg.ExcludeDatabases),
	}
}

func splitDatabaseNames(names []string) databaseNames {
	var split databaseNames
	for _, name := range names {
		if !strings.ContainsAny(name, "*?") {
			// Lowercased like the patterns, and matched against lowercased names,
			// because the SQL compares LOWER(name): case folding would match some
			// letters, such as ſ and s, that lowercasing keeps apart.
			name = strings.ToLower(name)
			if split.literalSet == nil {
				split.literalSet = make(map[string]struct{})
			}
			split.literals = append(split.literals, name)
			split.literalSet[strings.TrimRight(name, " ")] = struct{}{}
			continue
		}
		split.patterns = append(split.patterns, newDatabasePattern(name))
	}
	return split
}

func newDatabasePattern(pattern string) databasePattern {
	// Lowercased like the LIKE pattern, see splitDatabaseNames.
	expr := regexp.QuoteMeta(strings.ToLower(pattern))
	expr = strings.ReplaceAll(expr, `\*`, ".*")
	expr = strings.ReplaceAll(expr, `\?`, ".")
	return databasePattern{
		regexp: regexp.MustCompile("(?s)^" + expr + "$"),
		like:   likePattern(pattern),
	}
}

// likePattern converts a database pattern to the LIKE pattern, declared with
// ESCAPE '\', that matches the same lowercased names.
func likePattern(pattern string) string {
	return strings.ToLower(likePatternReplacer.Replace(pattern))
}

func (n databaseNames) empty() bool {
	return len(n.literals) == 0 && len(n.patterns) == 0
}

// matches reports whether the lowercased database name is one of the literals or
// matches one of the patterns.
func (n databaseNames) matches(database string) bool {
	if _, ok := n.literalSet[strings.TrimRight(database, " ")]; ok {
		return true
	}
	for _, pattern := range n.patterns {
		if pattern.regexp.MatchString(database) {
			return true
		}
	}
	return false
}

// allows reports whether rows of the named database are reported on. A row
// without a database is matched as an empty name.
func (f databaseFilter) allows(database string) bool {
	if f.include.empty() && f.exclude.empty() {
		return true
	}
	database = strings.ToLower(database)
	if f.exclude.matches(database) {
		return false
	}
	return f.include.empty() || f.include.matches(database)
}

// condition returns a condition that keeps only the rows whose database,
// given by expression, is allowed, so that a query can filter before its LIMIT.
// The names and patterns are bound to the parameters args returns, in the order
// they appear in the condition. It is empty when every database is allowed.
func (f databaseFilter) condition(expression string) string {
	// A NULL database is compared as an empty name, as allows does. The name is
	// compared under a binary collation so that, as in allows, only case is
	// ignored: the default collations would also ignore accents.
	name := "LOWER(CONVERT(COALESCE(" + expression + ", '') USING utf8mb4)) COLLATE utf8mb4_bin"
	var conditions []string
	if !f.include.empty() {
		terms := f.include.terms(name)
		if len(terms) == 1 && len(f.include.literals) > 0 {
			conditions = append(conditions, terms[0])
		} else {
			conditions = append(conditions, "("+strings.Join(terms, " OR ")+")")
		}
	}
	if len(f.exclude.literals) > 0 {
		conditions = append(conditions, name+" NOT IN ("+placeholders(len(f.exclude.literals))+")")
	}
	if len(f.exclude.patterns) > 0 {
		conditions = append(conditions, "NOT ("+strings.Join(likeTerms(name, len(f.exclude.patterns)), " OR ")+")")
	}
	return strings.Join(conditions, " AND ")
}

// terms lists the IN condition of the literals, if any, and the LIKE condition
// of each pattern.
func (n databaseNames) terms(name string) []string {
	var terms []string
	if len(n.literals) > 0 {
		terms = append(terms, name+" IN ("+placeholders(len(n.literals))+")")
	}
	return append(terms, likeTerms(name, len(n.patterns))...)
}

func placeholders(count int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", count), ", ")
}

func likeTerms(name string, count int) []string {
	likes := make([]string, count)
	for i := range likes {
		likes[i] = name + " LIKE ? ESCAPE ?"
	}
	return likes
}

// args binds the names and patterns to the parameters of a condition, so a query
// can hold only one. The order is that of the condition: the names of databases,
// then the pattern and escape pairs of databases, then the same for
// exclude_databases. It is empty when every database is allowed.
func (f databaseFilter) args() []any {
	var args []any
	for _, names := range []databaseNames{f.include, f.exclude} {
		for _, literal := range names.literals {
			args = append(args, literal)
		}
		for _, pattern := range names.patterns {
			args = append(args, pattern.like, likeEscape)
		}
	}
	return args
}
