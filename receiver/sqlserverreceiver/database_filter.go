// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver"

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
)

const (
	includeDatabaseParam = "includeDatabase"
	excludeDatabaseParam = "excludeDatabase"
	includePatternParam  = "includePattern"
	excludePatternParam  = "excludePattern"
)

// databaseFilterPlaceholder matches the placeholder a query template puts where
// the database filter belongs: {database_filter <keyword> <expression>}, where
// expression gives the database name of a row, or {database_id_filter <keyword>
// <expression>}, where expression gives the database ID of a row. Keyword joins
// the filter condition to the query.
var databaseFilterPlaceholder = regexp.MustCompile(`\{database_(id_)?filter (WHERE|AND) ([^}]+)\}`)

// databaseFilter decides which databases are reported on, from the databases and
// exclude_databases settings. Each setting lists names, in which `*` matches any
// run of characters and `?` exactly one character. Names match case-insensitively,
// as they do under the default SQL Server collation.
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
	// literalSet holds the literals without trailing spaces, because SQL Server
	// ignores them when it compares names with = or IN.
	literalSet map[string]struct{}
	patterns   []databasePattern
}

// databasePattern is a lowercased name pattern, translated to a LIKE pattern for
// the queries and to a regular expression for the rows filtered as they are
// recorded, so both agree on which databases match.
type databasePattern struct {
	like   string
	regexp *regexp.Regexp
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
		name = strings.ToLower(name)
		if !strings.ContainsAny(name, "*?") {
			if split.literalSet == nil {
				split.literalSet = make(map[string]struct{})
			}
			split.literals = append(split.literals, name)
			split.literalSet[strings.TrimRight(name, " ")] = struct{}{}
			continue
		}
		split.patterns = append(split.patterns, databasePattern{
			like:   likePattern(name),
			regexp: regexp.MustCompile(namePattern(name)),
		})
	}
	return split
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

// likeEscaper escapes the characters LIKE treats as wildcards, and the escape
// character itself, with the escape character the conditions declare.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`, `[`, `\[`)

var likeWildcards = strings.NewReplacer("*", "%", "?", "_")

func likePattern(pattern string) string {
	return likeWildcards.Replace(likeEscaper.Replace(pattern))
}

func namePattern(pattern string) string {
	var b strings.Builder
	b.WriteString("(?s)^")
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	return b.String()
}

// allows reports whether rows of the named database are reported on.
func (f databaseFilter) allows(database string) bool {
	database = strings.ToLower(database)
	if f.exclude.matches(database) {
		return false
	}
	return f.include.empty() || f.include.matches(database)
}

// apply resolves the database filter placeholders of query into conditions that
// keep only the rows of allowed databases, so that the filter applies before
// TOP limits the rows. The names are bound to the parameters args returns. When
// every database is allowed the placeholders are removed.
func (f databaseFilter) apply(query string) string {
	return databaseFilterPlaceholder.ReplaceAllStringFunc(query, func(placeholder string) string {
		match := databaseFilterPlaceholder.FindStringSubmatch(placeholder)
		condition := f.nameCondition(match[3])
		if match[1] != "" {
			condition = f.idCondition(match[3])
		}
		if condition == "" {
			return ""
		}
		return " " + match[2] + " " + condition
	})
}

func (f databaseFilter) nameCondition(expression string) string {
	// A row whose database cannot be resolved has a NULL name, which NOT IN and
	// NOT LIKE would drop as well, so it is compared as an empty name: kept by
	// exclude_databases, dropped by databases.
	name := "LOWER(ISNULL(" + expression + ", N''))"
	var conditions []string
	if !f.include.empty() {
		conditions = append(conditions, f.include.match(name, includeDatabaseParam, includePatternParam))
	}
	if len(f.exclude.literals) > 0 {
		conditions = append(conditions, name+" NOT IN ("+parameterList(excludeDatabaseParam, len(f.exclude.literals))+")")
	}
	if len(f.exclude.patterns) > 0 {
		conditions = append(conditions, "NOT "+likeAny(name, excludePatternParam, len(f.exclude.patterns)))
	}
	return strings.Join(conditions, " AND ")
}

// idCondition resolves the names to database IDs once, from sys.databases, so a
// query over many rows compares IDs instead of resolving the database name of
// every row and comparing it with each name. A row whose database ID is NULL or
// names no database has an empty name, which only a pattern such as `*` matches.
func (f databaseFilter) idCondition(expression string) string {
	const name = "LOWER(DB_NAME(database_id))"
	var conditions []string
	if !f.include.empty() {
		match := f.include.match(name, includeDatabaseParam, includePatternParam)
		if f.include.matchesEmpty() {
			conditions = append(conditions, "("+expression+" IS NULL OR "+expression+" NOT IN ("+databaseIDs("NOT "+match)+"))")
		} else {
			conditions = append(conditions, expression+" IN ("+databaseIDs(match)+")")
		}
	}
	if !f.exclude.empty() {
		match := f.exclude.match(name, excludeDatabaseParam, excludePatternParam)
		if f.exclude.matchesEmpty() {
			conditions = append(conditions, expression+" IN ("+databaseIDs("NOT "+match)+")")
		} else {
			conditions = append(conditions, "("+expression+" IS NULL OR "+expression+" NOT IN ("+databaseIDs(match)+"))")
		}
	}
	return strings.Join(conditions, " AND ")
}

// match returns the condition that name, a lowercased database name, is one of
// the literals or matches one of the patterns, bound to the parameters named
// after literalParam and patternParam.
func (n databaseNames) match(name, literalParam, patternParam string) string {
	var terms []string
	if len(n.literals) > 0 {
		terms = append(terms, name+" IN ("+parameterList(literalParam, len(n.literals))+")")
	}
	if len(n.patterns) > 0 {
		terms = append(terms, likeAny(name, patternParam, len(n.patterns)))
	}
	if len(terms) == 2 {
		return "(" + strings.Join(terms, " OR ") + ")"
	}
	return terms[0]
}

// matchesEmpty reports whether a pattern matches the empty name.
func (n databaseNames) matchesEmpty() bool {
	for _, pattern := range n.patterns {
		if pattern.regexp.MatchString("") {
			return true
		}
	}
	return false
}

// databaseIDs selects the IDs of the databases whose name meets condition.
func databaseIDs(condition string) string {
	return "SELECT database_id FROM sys.databases WHERE " + condition
}

func parameterList(prefix string, count int) string {
	params := make([]string, count)
	for i := range params {
		params[i] = fmt.Sprintf("@%s%d", prefix, i)
	}
	return strings.Join(params, ", ")
}

func likeAny(name, prefix string, count int) string {
	likes := make([]string, count)
	for i := range likes {
		likes[i] = fmt.Sprintf(`%s LIKE @%s%d ESCAPE '\'`, name, prefix, i)
	}
	return "(" + strings.Join(likes, " OR ") + ")"
}

// args binds the names and LIKE patterns to the parameters of the conditions
// apply writes. It is empty when every database is allowed.
func (f databaseFilter) args() []any {
	var args []any
	for i, name := range f.include.literals {
		args = append(args, sql.Named(fmt.Sprintf("%s%d", includeDatabaseParam, i), name))
	}
	for i, pattern := range f.include.patterns {
		args = append(args, sql.Named(fmt.Sprintf("%s%d", includePatternParam, i), pattern.like))
	}
	for i, name := range f.exclude.literals {
		args = append(args, sql.Named(fmt.Sprintf("%s%d", excludeDatabaseParam, i), name))
	}
	for i, pattern := range f.exclude.patterns {
		args = append(args, sql.Named(fmt.Sprintf("%s%d", excludePatternParam, i), pattern.like))
	}
	return args
}
