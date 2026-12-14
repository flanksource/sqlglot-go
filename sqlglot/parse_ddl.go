package sqlglot

import (
	"slices"
	"strings"
	"unicode"
)

// The statement grammar for things that are not queries.
//
// These were refused wholesale as "not a query" -- 829 of the corpus, and the
// largest single gap left in it. They matter to the guard above this port for
// the same reason a SELECT does: it can only refuse what it can SEE, and a
// CREATE that reads a local file or a TABLE FUNCTION is exactly what it exists
// to notice.

// parseCreate reads `CREATE [OR REPLACE] [TEMPORARY] <kind> [IF NOT EXISTS]
// <name> ...`, in the two shapes the corpus is mostly made of: a column list,
// and a query.
//
// The reference records the kind as a WORD and wraps the name in a Schema when
// there are columns, so `CREATE TABLE t (a INT)` and `CREATE TABLE t AS
// SELECT` differ in what `this` holds, not just in what follows it.
func (p *parser) parseCreate() (*Expression, error) {
	if p.atTSQLTrigger() {
		return p.parseTSQLTrigger()
	}
	start := *p.curr()
	p.advance() // CREATE, or T-SQL ALTER of a routine

	// `OR <word>` turns on a flag of the reference's own: REPLACE and
	// T-SQL's ALTER both mean `replace`, Databricks' REFRESH means
	// `refresh`. Which words a dialect takes, and what each means, is the
	// dialect's business and is read from its table.
	replace, refresh := false, false
	if p.atWords("OR") && p.next() != nil {
		if flag, ok := p.tables.CreateOrFlags[strings.ToUpper(p.next().Text)]; ok {
			p.advance()
			p.advance()
			switch flag {
			case "replace":
				replace = true
			case "refresh":
				refresh = true
			default:
				return nil, p.unsupported("CREATE OR " + flag)
			}
		}
	}
	// TEMPORARY is not a flag on the node: the reference keeps it as a
	// PROPERTY, in a list of them, which is why it needs a node of its own
	// rather than a boolean.
	temporary := false
	if p.atWords("TEMPORARY") || p.atWords("TEMP") {
		p.advance()
		temporary = true
	}
	// UNIQUE is a flag on the node rather than a property, and only an INDEX
	// takes it.
	unique := false
	if p.atWords("UNIQUE") && p.next() != nil && p.next().Type == TokINDEX {
		p.advance()
		unique = true
	}
	// A COLUMNSTORE index is CLUSTERED unless told otherwise -- bare
	// COLUMNSTORE and NONCLUSTERED COLUMNSTORE both mean the same thing, and
	// only the CLUSTERED spelling means the other. The words are consumed
	// here and never kept: the reference records only which one it ended up
	// being, as a flag on the CREATE, not the words that said so. T-SQL's
	// OWN "CLUSTERED INDEX" and "NONCLUSTERED INDEX" are a different
	// spelling entirely -- the tokenizer reads each as one INDEX keyword,
	// and this flag stays unset for them.
	var clustered any
	switch {
	case p.atWords("CLUSTERED", "COLUMNSTORE"):
		p.advance()
		p.advance()
		clustered = true
	case p.atWords("NONCLUSTERED", "COLUMNSTORE"), p.atWords("COLUMNSTORE"):
		if p.atWords("NONCLUSTERED", "COLUMNSTORE") {
			p.advance()
		}
		p.advance()
		clustered = false
	}
	// The other modifiers are properties too -- MATERIALIZED, UNLOGGED,
	// TRANSIENT, Databricks' STREAMING -- each carrying a bare node of its
	// own. Which words those are, and what each builds, is read from the
	// dialect's table rather than listed here.
	var modifiers []*Expression
	sqlSecurity := false
	for {
		word := p.curr()
		if word == nil {
			break
		}
		if class, ok := p.tables.CreateProperties[strings.ToUpper(word.Text)]; ok {
			p.advance()
			modifiers = append(modifiers, New(class))
			continue
		}
		// MySQL's own CREATE VIEW preamble: `ALGORITHM=...` and
		// `DEFINER=user@host`, each a property of its own rather than a
		// bare word.
		if p.atWords("ALGORITHM") {
			if spec, ok := p.tables.PropertySpecs["ALGORITHM"]; ok {
				p.advance()
				prop, err := p.parseProperty(spec)
				if err != nil {
					return nil, err
				}
				modifiers = append(modifiers, prop)
				continue
			}
		}
		// `SQL SECURITY INVOKER` may open the statement, before the kind.
		if p.atWords("SQL SECURITY") {
			prop, _, err := p.parseBespokeProperty(false)
			if err != nil {
				return nil, err
			}
			modifiers = append(modifiers, prop)
			sqlSecurity = true
			continue
		}
		if p.atWords("DEFINER") {
			prop, err := p.parseDefinerProperty()
			if err != nil {
				return nil, err
			}
			modifiers = append(modifiers, prop)
			continue
		}
		break
	}

	// A CONSTRAINT TRIGGER checks its condition at the end of the
	// transaction rather than immediately; the word is a flag on the
	// TRIGGER it names, not a kind of its own, so it is stepped over here
	// and the token that decides the kind is the one after it.
	constraintTrigger := false
	if p.at(TokCONSTRAINT) && p.nextWords("TRIGGER") {
		p.advance()
		constraintTrigger = true
	}
	kindToken := p.curr()
	if kindToken == nil {
		return nil, p.unsupported("CREATE without a kind")
	}
	// Ahead of the kind, SQL SECURITY belongs to a VIEW; the reference moves
	// it to other places for a routine, which this does not.
	if sqlSecurity && !strings.EqualFold(kindToken.Text, "VIEW") {
		return nil, p.unsupported("CREATE with SQL SECURITY before something other than a VIEW")
	}
	kind := strings.ToUpper(kindToken.Text)
	// The kinds this dialect creates are its own -- T-SQL alone spells a
	// procedure PROC -- but only some of them have a body this port knows how
	// to read, and the rest are refused by name below. An INDEX may be TWO
	// words on the token itself -- T-SQL's "CLUSTERED INDEX" and
	// "NONCLUSTERED INDEX" tokenize as one INDEX keyword whose text is the
	// pair -- so the type decides, not the exact text.
	if _, ok := p.tables.CreateKinds[kind]; !ok &&
		kindToken.Type != TokINDEX && kind != "TYPE" && kind != "MACRO" && kind != "TRIGGER" {
		return nil, p.unsupported("CREATE " + kind)
	}
	p.advance()

	// Words in front of the kind (DEFINER=, ALGORITHM=, ...) are read as
	// properties of the thing made, which only a table or a view carries in
	// this port: the routes below build their own trees and would drop them.
	if len(modifiers) > 0 {
		switch kind {
		case "FUNCTION", "MACRO", "PROCEDURE", "PROC", "SEQUENCE", "TYPE",
			"DATABASE", "NAMESPACE", "TRIGGER":
			return nil, p.unsupported("CREATE " + kind + " with words in front of it")
		}
		if kindToken.Type == TokINDEX {
			return nil, p.unsupported("CREATE INDEX with words in front of it")
		}
	}

	if kindToken.Type == TokINDEX {
		return p.parseIndexRest(replace, unique, temporary, kind, clustered)
	}

	// A TRIGGER names itself and then says everything about itself in
	// properties: when it fires, on what, over which rows, and what it runs.
	// The name is a bare Identifier rather than a Table -- a trigger lives on
	// a table rather than being one.
	if kind == "TRIGGER" {
		if p.migration && p.dialect == "sqlite" {
			return p.parseSQLiteMigrationTrigger()
		}
		return p.parseTriggerRest(replace, start, constraintTrigger)
	}

	exists := false
	if p.atWords("IF", "NOT", "EXISTS") {
		p.advance()
		p.advance()
		p.advance()
		exists = true
	}

	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	// A SCHEMA is a DATABASE reference rather than a table in one, so its
	// name lands on `db` and leaves `this` empty.
	if kind == "SCHEMA" {
		table, err = asDatabaseReference(table)
		if err != nil {
			return nil, err
		}
	}

	// A DATABASE has no columns and no query: the statement is the name and
	// nothing else. Unlike a SCHEMA, whose name lands on `db`, this one is
	// an ordinary table reference.
	if kind == "DATABASE" || kind == "NAMESPACE" {
		return p.parseCreateDatabase(table, kind, replace, refresh, exists)
	}

	// DuckDB's MACRO is a function under another word: the tokenizer gives
	// it the same token, and only the text it was written with tells them
	// apart. It carries one thing a FUNCTION does not -- several bodies, one
	// per parameter list -- which parseFunctionRest reads where the word
	// allows it.
	if kind == "FUNCTION" || kind == "MACRO" {
		return p.parseFunctionRest(table, kind, replace, exists, temporary)
	}
	if kind == "PROCEDURE" || kind == "PROC" {
		if p.migration && p.dialect == "postgres" {
			return p.parseFunctionRest(table, kind, replace, exists, temporary)
		}
		return p.parseProcedureRest(table, kind, replace, exists)
	}

	// A SEQUENCE has no columns and no query -- what follows its name says
	// which numbers it hands out.
	if kind == "SEQUENCE" {
		return p.parseSequenceRest(table, replace, exists)
	}

	// A TYPE names a shape rather than a place to put rows: either a list of
	// the values it may take, or the fields it is made of.
	if kind == "TYPE" {
		return p.parseTypeRest(start, table, replace)
	}

	var this, expression *Expression
	var afterColumns, locking []*Expression
	// Some of what a statement says about its table stands between the name
	// and the columns -- `CREATE TABLE z WITH (FORMAT='parquet') AS SELECT 1`
	// -- and some after them. Both are read, in the order they were written,
	// because the reference keeps them in one list in that order.
	afterName, err := p.parseTableProperties()
	if err != nil {
		return nil, err
	}
	switch {
	// `CREATE TABLE x (SELECT 1)` names no columns at all: the parentheses
	// are the QUERY's, read as though AS had been written, the same
	// ambiguity INSERT's own column list resolves the same way.
	case p.at(TokL_PAREN) && p.opensAParenthesisedQuery():
		this = table
		body, err := p.parseCreateBody()
		if err != nil {
			return nil, err
		}
		expression = body
	case p.at(TokL_PAREN):
		// A TABLE's columns each carry a type; a VIEW's are names the query's
		// results are given, and carry only what is said ABOUT them.
		var columns []*Expression
		var err error
		if kind == "VIEW" {
			columns, err = p.parseViewColumns()
		} else {
			columns, err = p.parseColumnDefs()
		}
		if err != nil {
			return nil, err
		}
		this = New("Schema", Arg{"this", table}, Arg{"expressions", columns})
		// What the statement says ABOUT the table may stand between the
		// columns and the query: `CREATE TABLE z (z INT) WITH (...) AS
		// SELECT 1`. Read here so the AS below still finds itself.
		afterColumns, err = p.parseTableProperties()
		if err != nil {
			return nil, err
		}
		// A view may name its columns AND supply the query -- and the AS
		// between them is optional wherever a query follows directly: the
		// reference matches it if there, but reads the query either way.
		// In a T-SQL routine body a SELECT there is the next statement.
		bareQuery := !p.inRoutineBody && (p.at(TokSELECT) || p.at(TokWITH) || p.at(TokL_PAREN))
		if p.match(TokALIAS) || bareQuery {
			// Teradata's own LOCKING stands where the query does, before it
			// rather than after: it says how the QUERY behind the view
			// takes its lock, not anything about the view itself.
			if p.atWords("LOCKING") || p.atWords("LOCK") {
				locking = append(locking, p.parseLockingProperty())
			}
			query, err := p.parseCreateBody()
			if err != nil {
				return nil, err
			}
			expression = query
		}
	case p.match(TokALIAS):
		this = table
		if p.atWords("LOCKING") || p.atWords("LOCK") {
			locking = append(locking, p.parseLockingProperty())
		}
		query, err := p.parseCreateBody()
		if err != nil {
			return nil, err
		}
		expression = query
	case p.curr() == nil, p.atWords("SHALLOW", "CLONE"), p.atWords("CLONE"):
		// A table with no columns and no query: the statement makes the name
		// and nothing else. `CREATE TABLE a` is a whole statement, and so is
		// one whose shape comes from the table it CLONES.
		this = table
	default:
		return nil, p.unsupported("CREATE " + kind + " without columns or a query")
	}
	// Redshift's own `WITH NO SCHEMA BINDING` says the view is not checked
	// against the tables it queries -- a VIEW-only trailer, tried right
	// where the reference tries it: after the query, before anything a
	// TABLE might still have.
	var noSchemaBinding any
	if kind == "VIEW" && p.atWords("WITH", "NO", "SCHEMA", "BINDING") {
		p.advance()
		p.advance()
		p.advance()
		p.advance()
		noSchemaBinding = true
	}
	// Teradata's own trailing indexes -- `PRIMARY AMP INDEX i (a) UNIQUE
	// INDEX j (b)` -- name themselves after the table's own body, one after
	// another until a word standing there is not one.
	var indexes []*Expression
	if kind == "TABLE" {
		for {
			index, err := p.parseTrailingIndex()
			if err != nil {
				return nil, err
			}
			if index == nil {
				break
			}
			indexes = append(indexes, index)
			p.match(TokCOMMA)
		}
	}
	// `WITH NO DATA` says the table is SHAPED by the query rather than filled
	// from it, which is the difference between a copy and an empty table.
	var withData *Expression
	if p.atWords("WITH", "DATA") || p.atWords("WITH", "NO", "DATA") {
		p.advance()
		no := false
		if p.atWords("NO") {
			p.advance()
			no = true
		}
		p.advance() // DATA
		withData = New("WithDataProperty", Arg{"no", no})
		if p.atWords("AND") {
			p.advance()
			statistics := true
			if p.atWords("NO") {
				p.advance()
				statistics = false
			}
			if !p.atWords("STATISTICS") {
				return nil, p.unsupported("WITH DATA AND something else")
			}
			p.advance()
			withData.Set("statistics", statistics)
		}
	}
	// What the statement says ABOUT the table: `USING PARQUET`, `CLUSTER BY
	// (c)`, `PARTITIONED BY (a INT)`. They stand after the columns, and the
	// ones this port cannot name leave the statement refused below.
	afterSchema, err := p.parseTableProperties()
	if err != nil {
		return nil, err
	}
	// Whatever stood between the columns and the query comes first, in the
	// order it was written.
	afterSchema = append(afterColumns, afterSchema...)
	// `CLONE other` makes the new table from an existing one rather than from
	// columns or a query. SHALLOW says the rows are shared until one side
	// writes to them.
	var clone *Expression
	shallow := false
	if p.atWords("SHALLOW", "CLONE") {
		p.advance()
		shallow = true
	}
	if p.atWords("CLONE") {
		p.advance()
		source, err := p.parseTableName()
		if err != nil {
			return nil, err
		}
		clone = New("Clone",
			Arg{"this", source}, Arg{"shallow", shallow}, Arg{"copy", false})
	}
	if !p.atStatementEnd() {
		// A VIEW has no properties of its own left to try after this point --
		// the reference's own give-up, `CREATE VIEW v AS SELECT ... WITH
		// CHECK OPTION`, which this port has no node for. A TABLE still has
		// properties `parseTableProperties` may simply not know yet -- the
		// reference reads DISTRIBUTED BY HASH into a real property here,
		// which parseAsCommand would misreport as an unreadable statement
		// rather than the gap it actually is -- so only VIEW takes the
		// give-up.
		if kind == "VIEW" {
			return p.parseAsCommand(start), nil
		}
		return nil, p.unsupported("CREATE " + kind + " with more than this port reads")
	}

	// Fabric's own reading of T-SQL's rule for a missing length: a bare
	// VARCHAR/CHAR column is really VARCHAR(1)/CHAR(1).
	if kind == "TABLE" && p.tables.DefaultsUnsizedCharTypes {
		applyDefaultCharLength(this)
	}

	var items []*Expression
	// T-SQL says a table is temporary by writing a # in front of its name
	// rather than the word TEMPORARY, and the reference records BOTH: the
	// mark stays on the name and a TemporaryProperty is added beside it.
	if temporary || namesATemporaryTable(createdTable(this)) {
		items = append(items, New("TemporaryProperty"))
	}
	// The words in front of the kind, in the order they were written.
	items = append(items, modifiers...)
	items = append(items, afterName...)
	items = append(items, afterSchema...)
	if withData != nil {
		items = append(items, withData)
	}
	items = append(items, locking...)
	var properties *Expression
	if len(items) > 0 {
		properties = New("Properties", Arg{"expressions", items})
	}

	// Every one of these is ON the node, in this order, whether or not the
	// statement said anything about it: an argument present-and-false is a
	// different tree from one absent, and the reference sets them all.
	return New("Create",
		Arg{"this", this},
		Arg{"kind", kind},
		Arg{"replace", replace},
		Arg{"refresh", refresh},
		Arg{"unique", false},
		Arg{"expression", expression},
		Arg{"exists", exists},
		Arg{"properties", properties},
		Arg{"indexes", indexes},
		Arg{"no_schema_binding", noSchemaBinding},
		Arg{"begin", nil},
		Arg{"clone", clone},
		Arg{"concurrently", false},
		Arg{"clustered", nil},
	), nil
}

// parseTrailingIndex reads one of a Teradata TABLE's own trailing indexes:
// `[UNIQUE] [PRIMARY] [AMP] INDEX name (columns)`. Returning (nil, nil)
// leaves whatever stands there for something else to read -- the same as the
// generic Index reader does when what follows is not INDEX after all.
func (p *parser) parseTrailingIndex() (*Expression, error) {
	mark := p.index
	unique := p.match(TokUNIQUE)
	primary := p.atWords("PRIMARY")
	if primary {
		p.advance()
	}
	amp := p.atWords("AMP")
	if amp {
		p.advance()
	}
	if !p.at(TokINDEX) {
		p.index = mark
		return nil, nil
	}
	p.advance()
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	params, err := p.parseIndexParameters()
	if err != nil {
		return nil, err
	}
	return New("Index",
		Arg{"this", name}, Arg{"table", nil}, Arg{"unique", unique},
		Arg{"primary", primary}, Arg{"amp", amp}, Arg{"params", params}), nil
}

// parseColumnDefs reads the parenthesised `(a INT, b TEXT)`. Only NAME TYPE is
// read: a constraint, a default, a generated column -- anything that is not
// simply a name and a type -- is refused rather than dropped, because dropping
// one changes what the table IS.
func (p *parser) parseColumnDefs() ([]*Expression, error) {
	p.advance() // the opening parenthesis
	var out []*Expression
	for {
		// `LIKE other` copies another table's shape into this one. It stands
		// where a column definition would and is a property rather than a
		// column, so it goes into the same list under a class of its own.
		if p.at(TokLIKE) {
			like, err := p.parseCreateLike()
			if err != nil {
				return nil, err
			}
			out = append(out, like)
			if !p.match(TokCOMMA) {
				break
			}
			continue
		}
		// A constraint on the TABLE stands where a column definition would,
		// and is told from one by the word it starts with.
		if p.atTableConstraint() {
			constraint, err := p.parseTableConstraint()
			if err != nil {
				return nil, err
			}
			out = append(out, constraint)
			if !p.match(TokCOMMA) {
				break
			}
			continue
		}
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		// A column may be COMPUTED from the others rather than stored:
		// `b AS (a * 2) PERSISTED NOT NULL`. It names no type -- the type is
		// whatever the expression yields -- so this is read before the type
		// is looked for.
		if p.at(TokALIAS) {
			computed, err := p.parseComputedColumn()
			if err != nil {
				return nil, err
			}
			rest, err := p.parseColumnConstraints()
			if err != nil {
				return nil, err
			}
			def := New("ColumnDef", Arg{"this", name},
				Arg{"constraints", append([]*Expression{computed}, rest...)})
			out = append(out, def)
			if !p.match(TokCOMMA) && !p.atTSQLTableKey() {
				break
			}
			continue
		}
		// A column need not name a TYPE: `(a DEFAULT 0)` is a name and a
		// constraint, which is how a partition overrides one of its parent's
		// definitions without restating what it holds. What follows the name
		// is a type if it reads as one, and a constraint otherwise -- there
		// is no word that tells the two apart, so it is tried and undone.
		mark := p.index
		kind, err := p.parseColumnType()
		if err != nil {
			p.index = mark
			kind = nil
		}
		constraints, err := p.parseColumnConstraints()
		if err != nil {
			return nil, err
		}
		// A bare name, with neither a type nor a constraint, is the name
		// itself in the reference -- `CREATE TABLE t (x, y)` -- not a
		// definition of nothing.
		if kind == nil && len(constraints) == 0 {
			out = append(out, name)
			if !p.match(TokCOMMA) {
				break
			}
			continue
		}
		def := New("ColumnDef", Arg{"this", name}, Arg{"kind", kind})
		if len(constraints) > 0 {
			def.Set("constraints", constraints)
		}
		out = append(out, def)
		if !p.match(TokCOMMA) && !p.atTSQLTableKey() {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed column list")
	}
	return out, nil
}

// parseTableName reads just the NAME of a table -- `t`, `db.t`, `cat.db.t` --
// and nothing that may follow one. The table parser cannot serve here: it
// reads `t (a INT)` as a call to a table function and `t AS SELECT` as a table
// with an alias, both of which are what a CREATE puts after the name.
func (p *parser) parseTableName() (*Expression, error) {
	// A table variable stands where a name would: `INSERT INTO @TestTable
	// VALUES (1)` writes to the parameter itself. Every spelling of one, for
	// the reason parseTable gives.
	if param := p.parseParameter(); param != nil {
		return New("Table", Arg{"this", param}), nil
	}
	var parts []*Expression
	for {
		id, err := p.parseTablePart()
		if err != nil {
			return nil, err
		}
		parts = append(parts, id)
		if !p.match(TokDOT) {
			break
		}
	}
	if len(parts) > 3 {
		return nil, p.unsupported("an over-qualified table name")
	}
	// Nearest first, as the reference fills them.
	names := []string{"this", "db", "catalog"}
	table := New("Table")
	for i := range parts {
		table.Set(names[i], parts[len(parts)-1-i])
	}
	markTemporaryTable(table, p.dialect)
	return table, nil
}

// markTemporaryTable takes T-SQL's # off a table name that was WRITTEN with
// the mark inside its quotes.
//
// `#foo` arrives as a HASH token and parseIdentifier reads it. `[#foo]` is one
// token whose text carries the mark, and the reference strips it HERE, where
// it knows the name belongs to a table: a column called `[#x]` keeps its mark
// in the name, because a column is never temporary.
func markTemporaryTable(table *Expression, dialect string) {
	if dialect != "tsql" {
		return
	}
	name, _ := table.Args["this"].(*Expression)
	if name == nil || name.Class != "Identifier" {
		return
	}
	text, _ := name.Args["this"].(string)
	switch {
	case strings.HasPrefix(text, "##"):
		name.Set("this", strings.TrimPrefix(text, "##"))
		name.Set("global_", true)
	case strings.HasPrefix(text, "#"):
		name.Set("this", strings.TrimPrefix(text, "#"))
		name.Set("temporary", true)
	}
}

// writeClasses are the statements that CHANGE something. A guard deciding
// whether a statement is read-only asks this rather than asking whether the
// statement parsed: until DDL came into scope the two were the same question,
// because a write could not be read at all.
var writeClasses = map[string]bool{
	"Create":        true,
	"Drop":          true,
	"Insert":        true,
	"Update":        true,
	"Delete":        true,
	"Merge":         true,
	"Alter":         true,
	"AlterTable":    true,
	"TruncateTable": true,
	"Grant":         true,
	"Revoke":        true,
	"Comment":       true,
	"Copy":          true,
	"Analyze":       true,
	"Cache":         true,
	"Uncache":       true,
	"Set":           true,
	"Use":           true,
	"Pragma":        true,
	// ATTACH opens a database the session can then read and write, DETACH
	// closes one, and INSTALL loads code into the engine. None of the three
	// changes a row, and all three change what the next statement can reach.
	"Attach":  true,
	"Detach":  true,
	"Install": true,
	// LOAD DATA puts a file's rows into a table without reading one here.
	"LoadData": true,
	// A Command is a statement nothing here understood -- the tokenizer took
	// the payload verbatim and no grammar was applied to it. It is a write
	// because it cannot be shown to be anything else.
	"Command":          true,
	"Print":            true,
	"While":            true,
	"TryCatch":         true,
	"DeclareCursor":    true,
	"OpenCursor":       true,
	"FetchCursor":      true,
	"CloseCursor":      true,
	"DeallocateCursor": true,
	// A transaction verb changes no rows by itself, but it is not read-only
	// either: what follows it is held open, committed or thrown away. A guard
	// that let one past would be letting the session be steered.
	"Transaction": true,
	"Commit":      true,
	"Rollback":    true,
	// Running a stored procedure runs whatever is in it, and sp_executesql
	// runs a string handed to it: neither can be shown to change nothing,
	// which is what a guard has to decide.
	"Execute":    true,
	"ExecuteSql": true,
	// A DECLARE makes a variable the statements after it can read, and KILL
	// stops something the server is doing. Neither is a query.
	"Declare": true,
	"Kill":    true,
	// REFRESH rebuilds a table or a materialized view.
	"Refresh": true,
	// An Extended Events session is a server object, and starting one
	// changes what the server records.
	"CreateEventSession": true,
	"AlterEventSession":  true,
	"DropEventSession":   true,
}

// IsWrite reports whether a parsed statement changes anything.
//
// The guard above this port used to learn that from ErrNotAQuery, which said
// "this is a write" only because a write could not be READ. Now that they can
// be read, the fact has to be asked for, and a caller that keeps using the
// error will see a CREATE go past as though it were a query.
//
// The class of the root is not enough. SELECT … INTO is still a Select, and
// a write can sit under a UNION, a CTE or a DESCRIBE. Walking is the same
// answer the first consumer already has to give; asking only the root lets
// those through. INTO on a Pivot or Unpivot names a column, not a table, so
// only a Select's into -- and a Show's into_outfile -- count as a write slot.
func IsWrite(e *Expression) bool {
	if e == nil {
		return false
	}
	found := false
	e.Walk(func(n *Expression) bool {
		if writeClasses[n.Class] || queryWriteSlot(n) {
			found = true
			return false
		}
		return true
	})
	return found
}

// queryWriteSlot reports a write that lives on a query-class node rather than
// as a statement class of its own.
func queryWriteSlot(n *Expression) bool {
	switch n.Class {
	case "Select":
		return n.Args["into"] != nil
	case "Show":
		return n.Args["into_outfile"] != nil
	default:
		return false
	}
}

// parseInsert reads `INSERT [OVERWRITE] INTO <table> [(cols)] <values-or-query>`.
//
// Eighteen arguments sit on the node whether the statement mentions them or
// not, the same way a Create carries fourteen.
func (p *parser) parseInsert() (*Expression, error) {
	p.advance() // INSERT

	ignore := false
	if p.dialect == "mysql" && p.atWords("IGNORE") {
		p.advance()
		ignore = true
	}
	overwrite := false
	if p.atWords("OVERWRITE") {
		p.advance()
		overwrite = true
	}
	// What is written need not be a TABLE at all: `INSERT OVERWRITE
	// DIRECTORY 'x'` writes files, and the target is a Directory naming the
	// path, whether it is on the local machine or not.
	local := false
	if p.atWords("LOCAL") && p.nextWords("DIRECTORY") {
		p.advance()
		local = true
	}
	if p.atWords("DIRECTORY") {
		p.advance()
		path := p.curr()
		if path == nil || path.Type != TokSTRING {
			return nil, p.unsupported("DIRECTORY without a path")
		}
		p.advance()
		directory := New("Directory",
			Arg{"this", New("Literal",
				Arg{"this", path.Text}, Arg{"is_string", true})},
			Arg{"local", local})
		// How the rows are laid out in those files.
		if p.atWords("ROW", "FORMAT", "DELIMITED") {
			format, err := p.parseRowFormatDelimited()
			if err != nil {
				return nil, err
			}
			directory.Set("row_format", format)
		}
		query, err := p.parseQuery()
		if err != nil {
			return nil, err
		}
		return New("Insert",
			Arg{"this", directory},
			Arg{"stored", false}, Arg{"by_name", false}, Arg{"exists", false},
			Arg{"partition", false}, Arg{"settings", false},
			Arg{"default", false},
			Arg{"expression", query},
			Arg{"overwrite", overwrite},
			Arg{"ignore", false}, Arg{"source", false},
		), nil
	}

	// INTO is optional, as T-SQL and the reference have it -- after
	// OVERWRITE, TABLE takes its place -- and always written.
	p.match(TokINTO)
	if p.atWords("TABLE") {
		p.advance()
	}

	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	// The partition hangs off the TABLE, not off the INSERT -- the Insert's
	// own `partition` stays false. It says which partition is written, which
	// is part of naming the target rather than part of the statement.
	if p.atWords("PARTITION") && p.next() != nil && p.next().Type == TokL_PAREN {
		p.advance()
		members, err := p.parseParenthesisedList()
		if err != nil {
			return nil, err
		}
		table.Set("partition", New("Partition",
			Arg{"subpartition", false}, Arg{"expressions", members}))
	}
	// Postgres names the target again so ON CONFLICT can refer to it:
	// `INSERT INTO newtable AS t(a, b, c) ... DO UPDATE SET a = t.a + 1`.
	// Only an explicit AS counts. A bare word here is the next clause --
	// REPLACE, DEFAULT, VALUES -- and reading it as an alias would swallow it.
	if p.at(TokALIAS) {
		alias, err := p.parseTableAlias()
		if err != nil {
			return nil, err
		}
		table.Set("alias", alias)
	}
	exists := false
	if p.atWords("IF", "EXISTS") {
		p.advance()
		p.advance()
		exists = true
	}
	this := table
	// `INSERT INTO x (SELECT 1)` names no columns: the parentheses are the
	// QUERY's, and the reference keeps them as a Subquery around it. What
	// follows a bare `(` decides which of the two this is.
	if p.at(TokL_PAREN) && !p.opensAParenthesisedQuery() {
		columns, err := p.parseInsertColumns()
		if err != nil {
			return nil, err
		}
		this = New("Schema", Arg{"this", table}, Arg{"expressions", columns})
	}

	// T-SQL writes its OUTPUT here, in front of the query; everyone else
	// writes RETURNING after it. The node carries it in one place either way,
	// so where it is READ makes no difference to the tree.
	returning, err := p.parseReturning()
	if err != nil {
		return nil, err
	}

	// DuckDB matches the query's columns to the target's by NAME rather than
	// by position.
	byName := false
	if p.atWords("BY", "NAME") {
		p.advance()
		p.advance()
		byName = true
	}

	// Databricks overwrites a slice of the table rather than appending to it,
	// naming the slice either by a condition or by the columns that identify
	// a row. The two spellings share the REPLACE and then diverge.
	var replaceWhere *Expression
	var replaceUsing []*Expression
	if p.at(TokREPLACE) {
		p.advance()
		switch {
		case p.match(TokWHERE):
			if replaceWhere, err = p.parseDisjunction(); err != nil {
				return nil, err
			}
		case p.match(TokUSING):
			if replaceUsing, err = p.parseInsertColumns(); err != nil {
				return nil, err
			}
		default:
			return nil, p.unsupported("REPLACE without WHERE or USING")
		}
	}

	// `DEFAULT VALUES` writes a row that names no values at all, so the
	// statement HAS no body: the flag stands in place of one.
	defaultValues := false
	if p.atWords("DEFAULT", "VALUES") {
		p.advance()
		p.advance()
		defaultValues = true
	}

	var expression *Expression
	switch {
	case p.dialect == "mysql" && p.at(TokSET):
		this, expression, err = p.parseMySQLInsertSet(this)
	// Redshift takes VALUES out of its keyword table, so the word arrives
	// as a name. The reference still matches the text, and a multi-row
	// insert is the same Values either way.
	case p.atWords("VALUES"):
		expression, err = p.parseValues()
	case p.at(TokSELECT), p.at(TokWITH):
		expression, err = p.parseQuery()
	case p.opensAParenthesisedQuery():
		// The parentheses are the QUERY's, and the reference keeps them as a
		// Subquery around it -- which may then be one side of a UNION.
		expression, err = p.parseQueryBody()
	case p.at(TokEXECUTE) && p.tables.ExecuteBuildsExecute:
		// T-SQL inserts the result set a procedure returns: `INSERT INTO t
		// EXEC proc args`. The body is the Execute statement itself.
		expression, err = p.parseExecute()
	case defaultValues:
		// Nothing to read: DEFAULT VALUES was the body.
	default:
		return nil, p.unsupported("INSERT without VALUES or a query")
	}
	if err != nil {
		return nil, err
	}
	// MySQL names the inserted row for the ON DUPLICATE KEY clause:
	// `VALUES (...) AS new`.
	if expression != nil && expression.Class == "Values" && p.at(TokALIAS) && p.dialect == "mysql" {
		p.advance()
		alias, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		expression.Set("alias", New("TableAlias", Arg{"this", alias}))
	}
	var conflict *Expression
	if p.atWords("ON", "CONFLICT") || p.atWords("ON", "DUPLICATE", "KEY") {
		conflict, err = p.parseOnConflict()
		if err != nil {
			return nil, err
		}
	}
	if returning == nil {
		if returning, err = p.parseReturning(); err != nil {
			return nil, err
		}
	}
	if !p.atStatementEnd() {
		return nil, p.unsupported("INSERT with more than this port reads")
	}

	return New("Insert",
		Arg{"hint", nil}, Arg{"is_function", false}, Arg{"this", this},
		Arg{"stored", false}, Arg{"by_name", byName}, Arg{"exists", exists},
		Arg{"where", replaceWhere}, Arg{"using", replaceUsing},
		Arg{"partition", false},
		Arg{"settings", false}, Arg{"default", defaultValues},
		Arg{"expression", expression},
		Arg{"conflict", conflict}, Arg{"returning", returning},
		Arg{"overwrite", overwrite}, Arg{"alternative", nil},
		Arg{"ignore", ignore}, Arg{"source", false},
	), nil
}

// parseKeyNames reads a key's members where the dialect does not order them:
// bare names, except for one that says it holds the TIME a row belongs to.
func (p *parser) parseKeyNames() ([]*Expression, error) {
	if !p.at(TokL_PAREN) {
		return nil, p.unsupported("a key without its columns")
	}
	p.advance()
	var out []*Expression
	for {
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		if id, err = p.withMySQLColumnPrefix(id); err != nil {
			return nil, err
		}
		if p.atWords("TIMESERIES") {
			p.advance()
			out = append(out, New("TimeseriesKey", Arg{"this", id}))
		} else {
			out = append(out, id)
		}
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed column list")
	}
	return out, nil
}

// parseInsertColumns reads the `(a, b)` naming which columns are written. They
// are bare identifiers, not the definitions a CREATE takes.
func (p *parser) parseInsertColumns() ([]*Expression, error) {
	p.advance() // the opening parenthesis
	var out []*Expression
	for {
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		// Bare IDENTIFIERS, not columns: nothing here refers to anything, it
		// only names which columns are being written.
		out = append(out, id)
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed column list")
	}
	return out, nil
}

// parseRowFormatDelimited reads how rows and the values in them are separated
// in the files a statement writes: `ROW FORMAT DELIMITED FIELDS TERMINATED BY
// ',' LINES TERMINATED BY '\n'`, and the three others like them.
func (p *parser) parseRowFormatDelimited() (*Expression, error) {
	p.advance()
	p.advance()
	p.advance()
	format := New("RowFormatDelimitedProperty")
	for _, clause := range []struct {
		words []string
		key   string
	}{
		{[]string{"FIELDS", "TERMINATED", "BY"}, "fields"},
		{[]string{"ESCAPED", "BY"}, "escaped"},
		{[]string{"COLLECTION", "ITEMS", "TERMINATED", "BY"}, "collection_items"},
		{[]string{"MAP", "KEYS", "TERMINATED", "BY"}, "map_keys"},
		{[]string{"LINES", "TERMINATED", "BY"}, "lines"},
		{[]string{"NULL", "DEFINED", "AS"}, "null"},
	} {
		if !p.atWords(clause.words...) {
			continue
		}
		for range clause.words {
			p.advance()
		}
		text := p.curr()
		if text == nil || text.Type != TokSTRING {
			return nil, p.unsupported(clause.words[0] + " without a separator")
		}
		p.advance()
		format.Set(clause.key, New("Literal",
			Arg{"this", text.Text}, Arg{"is_string", true}))
	}
	return format, nil
}

// parseValues reads `VALUES (1, 2), (3, 4)` -- a list of rows.
func (p *parser) parseValues() (*Expression, error) {
	p.advance() // VALUES
	var rows []*Expression
	for {
		row, err := p.valueRowMembers()
		if err != nil {
			return nil, err
		}
		// `VALUES (DEFAULT)` names the column's default rather than referring
		// to anything, and the reference keeps the WORD as a Var.
		for i, member := range row {
			if member.Class == "Column" && strings.EqualFold(member.Name(), "DEFAULT") {
				row[i] = New("Var", Arg{"this", strings.ToUpper(member.Name())})
			}
		}
		// ClickHouse reads `VALUES (1, 2, 3)` as ONE column of three rows,
		// each value its own one-member tuple, where the row is not already
		// a list of tuples.
		if p.dialect == "clickhouse" && len(row) > 0 && row[len(row)-1].Class != "Tuple" {
			for i, member := range row {
				row[i] = New("Tuple", Arg{"expressions", []*Expression{unnest(member)}})
			}
		}
		rows = append(rows, New("Tuple", Arg{"expressions", row}))
		if !p.match(TokCOMMA) {
			break
		}
	}
	return New("Values", Arg{"expressions", rows}), nil
}

// valueRowMembers reads the expressions of one VALUES row. A parenthesised
// row names several columns. A bare value is one column where the dialect
// allows the row to be written without parentheses.
func (p *parser) valueRowMembers() ([]*Expression, error) {
	if p.at(TokL_PAREN) {
		return p.parseParenthesisedList()
	}
	if p.tables.ValuesFollowedByParen {
		return nil, p.unsupported("a VALUES row that is not parenthesised")
	}
	value, err := p.parseExpression()
	if err != nil {
		return nil, err
	}
	return []*Expression{value}, nil
}

// parseDrop reads `DROP <kind> [IF EXISTS] <name>`. The names go in a LIST,
// because some dialects drop several at once.
func (p *parser) parseDrop() (*Expression, error) {
	p.advance() // DROP

	temporary := p.match(TokTEMPORARY)
	materialized := p.matchUnquotedWord("MATERIALIZED")

	kindToken := p.curr()
	if kindToken == nil {
		return nil, p.unsupported("DROP without a kind")
	}
	if _, creatable := p.tables.CreatableTokens[kindToken.Type]; !creatable {
		return nil, p.unsupported("DROP " + strings.ToUpper(kindToken.Text))
	}
	kind := strings.ToUpper(kindToken.Text)
	p.advance()
	// Whether the name is a DATABASE reference is read off the word as
	// written: ClickHouse's DATABASE is recorded as a SCHEMA, but its name is
	// still read as a table's.
	written := kind
	// A dialect may call the same thing another name; the reference records
	// the name it settles on rather than the word that was written.
	if renamed, ok := p.tables.CreatableKindNames[kind]; ok {
		kind = renamed
	}

	// PostgreSQL drops an index without locking the table, and says so BEFORE
	// the IF EXISTS.
	concurrently := p.matchUnquotedWord("CONCURRENTLY")

	exists := false
	if p.atWords("IF", "EXISTS") {
		p.advance()
		p.advance()
		exists = true
	}

	routine := kind == "FUNCTION" || kind == "PROCEDURE" || kind == "PROC"
	multipleNames := kind == "TABLE" || kind == "VIEW" || (p.dialect == "tsql" && p.nativeTSQLModules && routine)
	var tables []*Expression
	for {
		table, err := p.parseDroppedName(written)
		if err != nil {
			return nil, err
		}
		tables = append(tables, table)
		if !multipleNames || !p.match(TokCOMMA) {
			break
		}
	}

	// A FUNCTION or a PROCEDURE may be named with its SIGNATURE, because a
	// name alone need not say which of them is meant.
	var signature []*Expression
	if p.at(TokL_PAREN) && len(tables) == 1 && (kind == "FUNCTION" || kind == "PROCEDURE") {
		p.advance()
		for !p.at(TokR_PAREN) {
			dt, err := p.parseDataType()
			if err != nil {
				return nil, err
			}
			signature = append(signature, dt)
			if !p.match(TokCOMMA) {
				break
			}
		}
		if !p.match(TokR_PAREN) {
			return nil, p.unsupported("unclosed signature")
		}
	}

	// The words after the names, in the order the reference reads them.
	cascade := p.matchUnquotedWord("CASCADE")
	restrict := false
	if !cascade {
		restrict = p.matchUnquotedWord("RESTRICT")
	}
	constraints := p.matchUnquotedWord("CONSTRAINTS")
	purge := p.matchUnquotedWord("PURGE")
	sync := p.matchUnquotedWord("SYNC")
	force := p.matchUnquotedWord("FORCE")

	if !p.atStatementEnd() {
		return nil, p.unsupported("DROP with more than this port reads")
	}
	return New("Drop",
		Arg{"exists", exists},
		Arg{"tables", tables},
		Arg{"expressions", signature},
		Arg{"kind", kind},
		Arg{"temporary", temporary}, Arg{"materialized", materialized},
		Arg{"cascade", cascade}, Arg{"restrict", restrict},
		Arg{"constraints", constraints}, Arg{"purge", purge},
		Arg{"cluster", nil}, Arg{"concurrently", concurrently},
		Arg{"sync", sync}, Arg{"iceberg", false}, Arg{"force", force},
	), nil
}

// parseDroppedName reads what a DROP names. A SCHEMA is a DATABASE reference
// rather than a table in one, so its name lands on `db` and leaves `this`
// empty -- which is how the reference tells the two apart.
func (p *parser) parseDroppedName(kind string) (*Expression, error) {
	name, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	if kind == "SCHEMA" {
		return asDatabaseReference(name)
	}
	return name, nil
}

// asDatabaseReference moves a one-part table name onto the `db` slot.
func asDatabaseReference(table *Expression) (*Expression, error) {
	if table == nil || table.Class != "Table" {
		return table, nil
	}
	this, _ := table.Args["this"].(*Expression)
	if _, qualified := table.Args["db"]; qualified || this == nil {
		return table, nil
	}
	out := New("Table", Arg{"db", this})
	return out, nil
}

// parseVarOrString reads a value written either as a quoted string or as a
// bare word, which is what the reference's own reader takes in these slots.
func (p *parser) parseVarOrString() (*Expression, error) {
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("a constraint with no value")
	}
	p.advance()
	if c.Type == TokSTRING {
		return New("Literal", Arg{"this", c.Text}, Arg{"is_string", true}), nil
	}
	return New("Var", Arg{"this", c.Text}), nil
}

// startsAColumnConstraintValue reports whether what stands here is a value a
// constraint may carry rather than the next constraint or the end of the
// column. COMPRESS takes one or none, and nothing but the token says which.
func (p *parser) startsAColumnConstraintValue() bool {
	c := p.curr()
	if c == nil {
		return false
	}
	switch c.Type {
	case TokSTRING, TokNUMBER:
		return true
	}
	return false
}

// parseDefinerProperty reads MySQL's own `DEFINER=user@host`, naming who a
// VIEW or ROUTINE runs as. The reference keeps the whole thing as ONE
// string rather than a tree -- `this` is the plain text "user@host" -- and
// the host may be a bare word or the wildcard `%`, which the tokenizer
// reads as MOD rather than a name.
func (p *parser) parseDefinerProperty() (*Expression, error) {
	p.advance() // DEFINER
	if !p.match(TokEQ) {
		return nil, p.unsupported("DEFINER without a value")
	}
	user, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	if !p.match(TokPARAMETER) {
		return nil, p.unsupported("DEFINER without a host")
	}
	var host string
	if p.at(TokMOD) {
		host = p.curr().Text
		p.advance()
	} else {
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		host, _ = id.Args["this"].(string)
	}
	name, _ := user.Args["this"].(string)
	return New("DefinerProperty", Arg{"this", name + "@" + host}), nil
}

// parseIndexTypeConstraint reads T-SQL's CLUSTERED or NONCLUSTERED and the
// ordered columns that follow it, which say how the index behind a key is
// built rather than anything about the key itself.
func (p *parser) parseIndexTypeConstraint() (*Expression, error) {
	word := strings.ToUpper(p.curr().Text)
	p.advance()
	class := "NonClusteredColumnConstraint"
	if word == "CLUSTERED" {
		class = "ClusteredColumnConstraint"
	}
	if !p.at(TokL_PAREN) {
		return nil, p.unsupported(word + " without its columns")
	}
	members, err := p.parseIndexColumns()
	if err != nil {
		return nil, err
	}
	return New(class, Arg{"this", members}), nil
}

// parseIndexOptions reads what may follow the column list an index (CLUSTERED
// or NONCLUSTERED) behind a named key was built over: T-SQL's own WITH (...)
// storage options and an ON naming the filegroup it lives on. Both are
// generic constraint vocabulary in the reference, shared with a column's own
// constraint list, but built here directly and unwrapped -- a table
// constraint's own entries are not each wrapped in a ColumnConstraint the way
// a column's are.
func (p *parser) parseIndexOptions() ([]*Expression, error) {
	var out []*Expression
	for {
		switch {
		case p.atWords("WITH") && p.next() != nil && p.next().Type == TokL_PAREN:
			p.advance()
			props, err := p.parseWrappedProperties()
			if err != nil {
				return nil, err
			}
			out = append(out, New("Properties", Arg{"expressions", props}))
		// `ON UPDATE` and `ON DELETE` belong to a REFERENCES, read there and
		// never reaching here; a bare ON names the filegroup instead.
		case p.atWords("ON") && !p.nextWords("UPDATE") && !p.nextWords("DELETE"):
			p.advance()
			name, err := p.parseIdentifier()
			if err != nil {
				return nil, err
			}
			out = append(out, New("OnProperty", Arg{"this", name}))
		default:
			return out, nil
		}
	}
}

// parseColumnConstraints reads what may follow a column's type. Each is a
// ColumnConstraint wrapping a node of its own kind, which is how the reference
// keeps them: the wrapper is uniform and the kind carries the meaning.
//
// What is not here is refused rather than skipped. A GENERATED column, a
// REFERENCES, a named CONSTRAINT -- each says something about the table that
// dropping it would lose.
func (p *parser) parseColumnConstraints() ([]*Expression, error) {
	var out []*Expression
	// MySQL's `b INT AS (a + a) [STORED|VIRTUAL]` is a computed column,
	// ahead of any other constraint.
	if p.dialect == "mysql" && p.at(TokALIAS) && p.next() != nil && p.next().Type == TokL_PAREN {
		p.advance()
		expression, err := p.parseDisjunction()
		if err != nil {
			return nil, err
		}
		computed := New("ComputedColumnConstraint", Arg{"this", expression})
		if p.atWords("STORED") || p.atWords("VIRTUAL") {
			if strings.EqualFold(p.curr().Text, "STORED") {
				computed.Set("persisted", true)
			} else {
				computed.Set("persisted", false)
			}
			p.advance()
		}
		out = append(out, New("ColumnConstraint", Arg{"kind", computed}))
	}
	for {
		var kind *Expression
		if p.atTSQLTableKey() {
			return out, nil
		}
		switch {
		case p.atRisingWaveComputed():
			computed, compErr := p.parseRisingWaveComputed()
			if compErr != nil {
				return nil, compErr
			}
			kind = computed
		case p.atWords("NOT", "NULL"):
			p.advance()
			p.advance()
			kind = New("NotNullColumnConstraint")
		case p.at(TokNULL):
			p.advance()
			kind = New("NotNullColumnConstraint", Arg{"allow_null", true})
		case p.atWords("DEFAULT"):
			p.advance()
			value, err := p.parseUnary()
			if err != nil {
				return nil, err
			}
			kind = New("DefaultColumnConstraint", Arg{"this", value})
		case p.dialect == "mysql" && p.atWords("ON", "UPDATE"):
			var err error
			kind, err = p.parseOnUpdateConstraint()
			if err != nil {
				return nil, err
			}
		case p.dialect == "mysql" && p.atWords("KEY"):
			// MySQL's own override: a bare KEY in column-constraint
			// position is PRIMARY KEY shorthand -- `id INT KEY
			// AUTO_INCREMENT` -- never the inline INDEX definition the
			// same word names at schema level (`KEY idx (col)`).
			p.advance()
			kind = New("PrimaryKeyColumnConstraint")
		case p.dialect == "mysql" && p.atWords("ZEROFILL"):
			p.advance()
			kind = New("ZeroFillColumnConstraint")
		case p.dialect == "mysql" && p.atWords("INVISIBLE"):
			p.advance()
			kind = New("InvisibleColumnConstraint")
		case p.atWords("ENCODE") && p.next() != nil && p.next().Type == TokVAR:
			// Redshift's column compression: `ENCODE ZSTD`.
			p.advance()
			word := p.curr()
			p.advance()
			kind = New("EncodeColumnConstraint", Arg{"this", New("Var", Arg{"this", word.Text})})
		case p.atWords("PRIMARY KEY"):
			// One TOKEN, not two words: the tokenizer joins them.
			p.advance()
			kind = New("PrimaryKeyColumnConstraint")
			// `PRIMARY KEY ASC` records the direction; without a word the
			// argument is left off rather than set false.
			switch {
			case p.atWords("ASC"):
				p.advance()
				kind.Set("desc", false)
			case p.atWords("DESC"):
				p.advance()
				kind.Set("desc", true)
			}
			// T-SQL says HOW the index behind the key is built, and the
			// reference records that as a SECOND constraint beside this one
			// rather than as anything on it.
			if p.atWords("CLUSTERED") || p.atWords("NONCLUSTERED") {
				clustered, err := p.parseIndexTypeConstraint()
				if err != nil {
					return nil, err
				}
				out = append(out, New("ColumnConstraint", Arg{"kind", kind}))
				kind = clustered
			}
		case p.atWords("UNIQUE"):
			p.advance()
			if p.standaloneUnique() {
				kind = New("UniqueColumnConstraint")
				break
			}
			// `NULLS NOT DISTINCT` makes two NULLs equal for the purpose of
			// the constraint, so a second row holding one is rejected. The
			// reference keeps only whether the words were there.
			nulls := false
			if p.atWords("NULLS", "NOT", "DISTINCT") {
				p.advance()
				p.advance()
				p.advance()
				nulls = true
			}
			kind = New("UniqueColumnConstraint",
				Arg{"nulls", nulls}, Arg{"index_type", false})
		case p.atWords("IDENTITY") && p.next() != nil && p.next().Type == TokL_PAREN:
			// T-SQL's short spelling of an identity column. The reference
			// records the same node the long `GENERATED ... AS IDENTITY`
			// makes -- with its arguments in another order, because they are
			// read in another order.
			p.advance()
			values, err := p.parseParenthesisedList()
			if err != nil {
				return nil, err
			}
			if len(values) != 2 {
				return nil, p.unsupported("IDENTITY without a start and an increment")
			}
			kind = New("GeneratedAsIdentityColumnConstraint",
				Arg{"start", values[0]}, Arg{"increment", values[1]},
				Arg{"this", false})
		case p.atWords("FORMAT"):
			// How the column's values are written and read back -- a date
			// format rather than a storage format.
			p.advance()
			text, err := p.parseVarOrString()
			if err != nil {
				return nil, err
			}
			kind = New("DateFormatColumnConstraint", Arg{"this", text})
		case p.atWords("TITLE"):
			// What a report calls the column, which is not its name.
			p.advance()
			text, err := p.parseVarOrString()
			if err != nil {
				return nil, err
			}
			kind = New("TitleColumnConstraint", Arg{"this", text})
		case p.atWords("INLINE", "LENGTH"):
			p.advance()
			p.advance()
			n := p.curr()
			if n == nil || n.Type != TokNUMBER {
				return nil, p.unsupported("INLINE LENGTH without a length")
			}
			p.advance()
			kind = New("InlineLengthColumnConstraint", Arg{"this",
				New("Literal", Arg{"this", n.Text}, Arg{"is_string", false})})
		case p.atWords("COMPRESS"):
			// Which values are stored short. A list, one value, or nothing
			// at all -- and the reference keeps whichever was written.
			p.advance()
			kind = New("CompressColumnConstraint")
			switch {
			case p.at(TokL_PAREN):
				values, err := p.parseParenthesisedList()
				if err != nil {
					return nil, err
				}
				kind.Set("this", values)
			case p.startsAColumnConstraintValue():
				value, err := p.parsePrimary()
				if err != nil {
					return nil, err
				}
				kind.Set("this", value)
			}
		case p.atWords("CHARACTER", "SET"):
			p.advance()
			p.advance()
			set := p.curr()
			if set == nil {
				return nil, p.unsupported("CHARACTER SET without a set")
			}
			p.advance()
			kind = New("CharacterSetColumnConstraint",
				Arg{"this", New("Var", Arg{"this", set.Text})})
		case p.atWords("UPPERCASE"):
			p.advance()
			kind = New("UppercaseColumnConstraint")
		case p.atWords("NOT", "CASESPECIFIC"):
			p.advance()
			p.advance()
			kind = New("CaseSpecificColumnConstraint", Arg{"not_", true})
		case p.atWords("CASESPECIFIC"):
			p.advance()
			kind = New("CaseSpecificColumnConstraint", Arg{"not_", false})
		case p.atWords("NOT", "FOR", "REPLICATION"):
			// T-SQL: the column is left alone when rows arrive from
			// replication rather than from a statement.
			p.advance()
			p.advance()
			p.advance()
			kind = New("NotForReplicationColumnConstraint")
		case p.atWords("AUTO_INCREMENT"), p.atWords("AUTOINCREMENT"), p.atWords("IDENTITY"):
			p.advance()
			kind = New("AutoIncrementColumnConstraint")
		// XMLTABLE's own columns say where in the document each one comes
		// from.
		case p.atWords("PATH"):
			p.advance()
			path := p.curr()
			if path == nil || path.Type != TokSTRING {
				return nil, p.unsupported("PATH without a string")
			}
			p.advance()
			kind = New("PathColumnConstraint",
				Arg{"this", New("Literal", Arg{"this", path.Text}, Arg{"is_string", true})})
		case p.atWords("COMMENT"):
			p.advance()
			c := p.curr()
			if c == nil || c.Type != TokSTRING {
				return nil, p.unsupported("COMMENT without a string")
			}
			p.advance()
			kind = New("CommentColumnConstraint",
				Arg{"this", New("Literal", Arg{"this", c.Text}, Arg{"is_string", true})})
		case p.atWords("GENERATED"):
			p.advance()
			generated, err := p.parseGenerated()
			if err != nil {
				return nil, err
			}
			kind = generated
		case p.atWords("CHECK"):
			p.advance()
			if !p.match(TokL_PAREN) {
				return nil, p.unsupported("CHECK without a condition")
			}
			condition, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			if !p.match(TokR_PAREN) {
				return nil, p.unsupported("unclosed CHECK")
			}
			kind = New("CheckColumnConstraint",
				Arg{"this", condition}, Arg{"enforced", false})
		case p.at(TokREFERENCES):
			p.advance()
			target, err := p.parseTableName()
			if err != nil {
				return nil, err
			}
			this := target
			if p.at(TokL_PAREN) {
				columns, err := p.parseInsertColumns()
				if err != nil {
					return nil, err
				}
				// The referenced COLUMNS wrap the table in a Schema, the same
				// shape a CREATE gives a table with a column list. Reference's
				// own `expressions` stays empty; the reference fills the
				// Schema, not the constraint.
				this = New("Schema", Arg{"this", target}, Arg{"expressions", columns})
			}
			options, err := p.parseKeyConstraintOptions()
			if err != nil {
				return nil, err
			}
			kind = New("Reference", Arg{"this", this})
			if len(options) > 0 {
				kind.Set("options", options)
			}
		case p.at(TokCOLLATE):
			p.advance()
			// A QUOTED collation is an Identifier and a bare one a Column --
			// the same split COLLATE has as an operator, and the reason it
			// needed a reader of its own there too.
			c := p.curr()
			if c == nil {
				return nil, p.unsupported("COLLATE without a collation")
			}
			if c.Type == TokIDENTIFIER {
				p.advance()
				kind = New("CollateColumnConstraint",
					Arg{"this", New("Identifier", Arg{"this", c.Text}, Arg{"quoted", true})})
				break
			}
			name, err := p.parseColumn()
			if err != nil {
				return nil, err
			}
			kind = New("CollateColumnConstraint", Arg{"this", name})
		case p.at(TokCONSTRAINT):
			// A NAMED constraint: the name goes on the wrapper and the kind
			// that follows goes where an unnamed one's would. Read here rather
			// than in the loop below so the name is set BEFORE the kind, which
			// is the order the reference assigns them in.
			p.advance()
			name, err := p.parseIdentifier()
			if err != nil {
				return nil, err
			}
			inner, err := p.parseColumnConstraints()
			if err != nil {
				return nil, err
			}
			if len(inner) != 1 {
				return nil, p.unsupported("a named constraint that is not one thing")
			}
			named := New("ColumnConstraint", Arg{"this", name})
			named.Set("kind", inner[0].Args["kind"])
			return append(out, named), nil
		default:
			// The list ends at a comma, at the closing parenthesis, or at the
			// end of the statement -- an ALTER TABLE ADD COLUMN has neither of
			// the first two, and ends instead at the words that say WHERE the
			// column goes. Anything ELSE is a constraint this port cannot
			// read, and is refused rather than skipped.
			if p.atWords("FIRST") || p.atWords("AFTER") {
				return out, nil
			}
			// `= <value>` after a column definition is its DEFAULT where the
			// dialect reads one, and the reader of that is the caller's --
			// the reference sets it after the constraints, not among them.
			if p.tables.ColumnDefaultAfterEquals && p.at(TokEQ) {
				return out, nil
			}
			// A `>` ends the list too: the fields of a STRUCT are column
			// definitions, and what closes them is the angle bracket the
			// type was opened with rather than a parenthesis.
			if !p.atStatementEnd() && !p.at(TokCOMMA) && !p.at(TokR_PAREN) && !p.at(TokGT) {
				return nil, p.unsupported("a column constraint this port does not read")
			}
			return out, nil
		}
		out = append(out, New("ColumnConstraint", Arg{"kind", kind}))
	}
}

// parseAlter reads `ALTER TABLE [IF EXISTS] <name> <action>`, in the three
// shapes the corpus mostly holds: adding a column, dropping one, and renaming
// the table.
//
// The actions are a LIST, because some dialects take several at once, and each
// is a node of its own -- an ADD is the very ColumnDef a CREATE builds.
// parseAddPartition reads `PARTITION(...) [LOCATION '...']`, the shape an
// ALTER TABLE ADD takes to name a slice of the table rather than a column.
// The reference reads the PARTITION(...) part as an ordinary function call
// rather than through its own dedicated grammar -- an Anonymous named
// PARTITION, over whatever stands inside the parentheses -- which is why it
// is built here directly rather than through a call reader that does not
// expect PARTITION as a name.
func (p *parser) parseAddPartition(exists bool) (*Expression, error) {
	p.advance() // PARTITION
	args, err := p.parseParenthesisedList()
	if err != nil {
		return nil, err
	}
	this := New("Anonymous", Arg{"this", "PARTITION"}, Arg{"expressions", args})
	var location any
	if p.atWords("LOCATION") {
		p.advance()
		loc, err := p.parseProperty(p.tables.PropertySpecs["LOCATION"])
		if err != nil {
			return nil, err
		}
		location = loc
	}
	// The reference assigns exists, then this, then location -- the order the
	// dump compares, not the class's own field order.
	return New("AddPartition",
		Arg{"exists", exists}, Arg{"this", this}, Arg{"location", location}), nil
}

// parseDroppedPartitions reads the `PARTITION (...)` list an ALTER drops.
// Several may be named at once, each its own Partition.
func (p *parser) parseDroppedPartitions() ([]*Expression, error) {
	var out []*Expression
	for {
		if !p.atWords("PARTITION") {
			return nil, p.unsupported("a dropped partition without PARTITION")
		}
		p.advance()
		if !p.at(TokL_PAREN) {
			return nil, p.unsupported("PARTITION without the values it names")
		}
		members, err := p.parseParenthesisedList()
		if err != nil {
			return nil, err
		}
		out = append(out, New("Partition",
			Arg{"subpartition", false}, Arg{"expressions", members}))
		if !p.match(TokCOMMA) {
			return out, nil
		}
	}
}

func (p *parser) parseAlter() (*Expression, error) {
	if p.atTSQLTrigger() {
		return p.parseTSQLTrigger()
	}
	start := *p.curr()
	p.advance() // ALTER

	kindToken := p.curr()
	if kindToken == nil {
		return nil, p.unsupported("ALTER without a kind")
	}
	kind := strings.ToUpper(kindToken.Text)
	if kind != "TABLE" && kind != "VIEW" && kind != "INDEX" {
		return p.parseUnrecognizedAlter(start, kind)
	}
	p.advance()

	exists := false
	if p.atWords("IF", "EXISTS") {
		p.advance()
		p.advance()
		exists = true
	}
	// ONLY says this table and not the ones that inherit from it. On an ALTER
	// the flag is on the STATEMENT rather than on the table, which is the
	// other way round from a FROM.
	only := p.match(TokONLY)
	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}

	// `WITH CHECK` says the rows already there are to be tested against what
	// is being added. NOCHECK says they are not, and the reference records
	// NEITHER word as absent rather than as false -- three states, not two.
	check := any(false)
	switch {
	case p.atWords("WITH", "CHECK"):
		p.advance()
		p.advance()
		check = true
	case p.atWords("WITH", "NOCHECK"):
		p.advance()
		p.advance()
		check = nil
	}

	// SET AUTHORIZATION and SET PROPERTIES are settings the reference has no
	// grammar for in any dialect that reads the statement at all: it leaves
	// tokens over and falls back to a Command of the whole statement.
	if kind == "TABLE" && p.at(TokSET) && p.dialect != "tsql" && p.dialect != "fabric" {
		if n := p.next(); n != nil &&
			(strings.EqualFold(n.Text, "AUTHORIZATION") || strings.EqualFold(n.Text, "PROPERTIES")) {
			return p.parseAsCommand(start), nil
		}
	}

	var actions []*Expression
	if kind == "VIEW" {
		var command *Expression
		actions, command, err = p.parseAlterView(start)
		if err != nil {
			return nil, err
		}
		if command != nil {
			return command, nil
		}
	} else {
		actions, err = p.parseAlterActions()
		if err != nil {
			return nil, err
		}
	}
	options, err := p.alterOptions(kind)
	if err != nil {
		return nil, err
	}
	// A constraint added NOT VALID is not checked against the rows already
	// there. It is recorded on the statement rather than on the constraint.
	notValid := p.atWords("NOT", "VALID")
	if notValid {
		p.advance()
		p.advance()
	}
	if !p.atStatementEnd() {
		return nil, p.unsupported("ALTER with more than this port reads")
	}
	return New("Alter",
		Arg{"this", table},
		Arg{"kind", kind},
		Arg{"exists", exists},
		Arg{"actions", actions},
		Arg{"only", only},
		Arg{"options", options},
		Arg{"cluster", nil},
		Arg{"not_valid", notValid},
		Arg{"check", check},
		Arg{"cascade", false},
		Arg{"iceberg", false},
	), nil
}

// viewSetAuthorization reports ALTER VIEW … SET AUTHORIZATION, which the
// reference does not parse in dialects that otherwise read the statement.
func (p *parser) viewSetAuthorization() bool {
	if p.dialect == "tsql" || p.dialect == "fabric" || !p.at(TokSET) {
		return false
	}
	n := p.next()
	return n != nil && strings.EqualFold(n.Text, "AUTHORIZATION")
}

// parseAlterView reads what an ALTER VIEW does. A rename is the same action
// a table takes. Anything else is a new query. T-SQL's WITH SCHEMABINDING /
// ENCRYPTION / VIEW_METADATA is a property the reference does not finish
// reading, so that form is a Command of the whole statement.
func (p *parser) parseAlterView(start Token) ([]*Expression, *Expression, error) {
	if p.at(TokWITH) && !p.atWords("WITH", "CHECK") && !p.atWords("WITH", "NOCHECK") {
		return nil, p.parseAsCommand(start), nil
	}
	// SET AUTHORIZATION is a setting the reference has no grammar for. It
	// leaves the words unread and falls back to a Command, as ALTER TABLE does.
	if p.viewSetAuthorization() {
		return nil, p.parseAsCommand(start), nil
	}
	if p.atWords("RENAME") {
		action, err := p.parseAlterAction()
		if err != nil {
			return nil, nil, err
		}
		return []*Expression{action}, nil, nil
	}
	if !p.match(TokALIAS) {
		return nil, nil, p.unsupported("ALTER VIEW without a query")
	}
	query, err := p.parseQuery()
	if err != nil {
		return nil, nil, err
	}
	return []*Expression{query}, nil, nil
}

// parseAlterActions reads everything this ALTER does, comma-separated.
//
// The commas are not always between whole actions: T-SQL writes `ADD a INT,
// b INT`, where only the first says ADD and the rest continue it. So an item
// that does not begin with an action word carries on the one before it.
func (p *parser) parseAlterActions() ([]*Expression, error) {
	var actions []*Expression
	for {
		var action *Expression
		var err error
		if len(actions) > 0 && !p.atAlterActionWord() {
			if actions[len(actions)-1].Class != "ColumnDef" {
				return nil, p.unsupported("an ALTER TABLE action with no verb")
			}
			action, err = p.parseAddedColumn(false)
		} else {
			action, err = p.parseAlterAction()
		}
		if err != nil {
			return nil, err
		}
		actions = append(actions, action)
		if !p.at(TokCOMMA) || p.atMySQLAlterOption() {
			return actions, nil
		}
		p.advance()
	}
}

// atAlterActionWord reports whether a word that begins an action is current.
func (p *parser) atAlterActionWord() bool {
	return p.at(TokDROP) || p.at(TokALTER) ||
		p.atWords("ADD") || p.atWords("RENAME")
}

// parseAlterAction reads one thing this ALTER does.
func (p *parser) parseAlterAction() (*Expression, error) {
	switch {
	case p.dialect == "mysql" && p.atWords("AUTO_INCREMENT"):
		return p.parseMySQLAutoIncrementAction()
	case p.atWords("DELETE"):
		// Rows go rather than anything about the table's shape, which is
		// still an ALTER as far as the reference is concerned.
		p.advance()
		if !p.at(TokWHERE) {
			return nil, p.unsupported("ALTER DELETE without a condition")
		}
		p.advance()
		condition, err := p.parseDisjunction()
		if err != nil {
			return nil, err
		}
		return New("Delete", Arg{"where", New("Where", Arg{"this", condition})}), nil
	case p.atWords("CLUSTER BY"):
		// One TOKEN, not two words: the tokenizer joins them. How the rows
		// are laid out on disk; NONE takes the clustering off.
		p.advance()
		word := p.curr()
		if word == nil {
			return nil, p.unsupported("CLUSTER BY without columns")
		}
		if strings.EqualFold(word.Text, "NONE") {
			p.advance()
			return New("ClusterProperty", Arg{"this", "NONE"}), nil
		}
		return nil, p.unsupported("CLUSTER BY " + strings.ToUpper(word.Text))
	case p.atWords("ADD"):
		p.advance()
		// A constraint added to the table is wrapped in an AddConstraint,
		// which holds a LIST of them; a column is not wrapped at all.
		if p.atTableConstraint() {
			// One ADD may name SEVERAL, and they go in the one wrapper: the
			// comma between them is part of the ADD rather than a second
			// action.
			var constraints []*Expression
			for {
				constraint, err := p.parseTableConstraint()
				if err != nil {
					return nil, err
				}
				constraints = append(constraints, constraint)
				if !p.at(TokCOMMA) || p.next() == nil ||
					p.next().Type != TokCONSTRAINT {
					break
				}
				p.advance()
			}
			return New("AddConstraint", Arg{"expressions", constraints}), nil
		}
		// The word COLUMN is optional: T-SQL writes it nowhere and reads it
		// anywhere.
		if p.atWords("COLUMN") {
			p.advance()
		}
		exists := false
		if p.atWords("IF", "NOT", "EXISTS") {
			p.advance()
			p.advance()
			p.advance()
			exists = true
		}
		// `ADD PARTITION(...)` names a slice of the table to add rather than
		// a column, and takes an optional LOCATION after it.
		if p.atWords("PARTITION") && p.next() != nil && p.next().Type == TokL_PAREN {
			return p.parseAddPartition(exists)
		}
		return p.parseAddedColumn(exists)
	case p.at(TokDROP) && p.dialect == "mysql" && p.next() != nil && p.next().Type == TokPRIMARY_KEY:
		p.advance()
		p.advance()
		return New("DropPrimaryKey"), nil
	case p.at(TokDROP) && p.dialect == "mysql" && p.next() != nil &&
		(strings.EqualFold(p.next().Text, "INDEX") || strings.EqualFold(p.next().Text, "FOREIGN KEY")):
		p.advance()
		kind := strings.ToUpper(p.curr().Text)
		p.advance()
		name, err := p.parseTableName()
		if err != nil {
			return nil, err
		}
		return New("Drop",
			Arg{"exists", false},
			Arg{"tables", []*Expression{name}},
			Arg{"kind", kind},
			Arg{"temporary", false}, Arg{"materialized", false},
			Arg{"cascade", false}, Arg{"restrict", false},
			Arg{"constraints", false}, Arg{"purge", false},
			Arg{"concurrently", false},
			Arg{"sync", false}, Arg{"iceberg", false}, Arg{"force", false},
		), nil
	case p.at(TokDROP):
		p.advance()
		constraint := false
		if p.atWords("COLUMN") {
			p.advance()
		} else if p.at(TokCONSTRAINT) {
			// A CONSTRAINT is dropped by NAME, and the reference records the
			// name as a table reference rather than a column: what is being
			// named is a thing on the table, not a value in it.
			p.advance()
			constraint = true
		}
		exists := false
		if p.atWords("IF", "EXISTS") {
			p.advance()
			p.advance()
			exists = true
		}
		// `DROP PARTITION (...)`, one or more, is a node of its own rather
		// than a Drop: what goes is a slice of the table's rows, not part of
		// its shape.
		if p.atWords("PARTITION") {
			partitions, err := p.parseDroppedPartitions()
			if err != nil {
				return nil, err
			}
			return New("DropPartition",
				Arg{"expressions", partitions},
				Arg{"exists", exists},
			), nil
		}
		if constraint {
			name, err := p.parseTableName()
			if err != nil {
				return nil, err
			}
			return New("Drop",
				Arg{"exists", exists},
				Arg{"tables", []*Expression{name}},
				Arg{"kind", "CONSTRAINT"},
				Arg{"temporary", false}, Arg{"materialized", false},
				Arg{"cascade", false}, Arg{"restrict", false},
				Arg{"constraints", false}, Arg{"purge", false},
				Arg{"concurrently", false},
				Arg{"sync", false}, Arg{"iceberg", false}, Arg{"force", false},
			), nil
		}
		name, err := p.parseColumn()
		if err != nil {
			return nil, err
		}
		cascade, restrict := false, false
		switch {
		case p.atWords("CASCADE"):
			p.advance()
			cascade = true
		case p.atWords("RESTRICT"):
			p.advance()
			restrict = true
		}
		return New("Drop",
			Arg{"exists", exists},
			Arg{"tables", []*Expression{name}},
			Arg{"expressions", nil},
			Arg{"kind", "COLUMN"},
			Arg{"temporary", false}, Arg{"materialized", false},
			Arg{"cascade", cascade}, Arg{"restrict", restrict},
			Arg{"constraints", false}, Arg{"purge", false},
			Arg{"cluster", nil}, Arg{"concurrently", false},
			Arg{"sync", false}, Arg{"iceberg", false}, Arg{"force", false},
		), nil
	case p.dialect == "mysql" && p.atWords("RENAME") && p.next() != nil &&
		(strings.EqualFold(p.next().Text, "INDEX") || strings.EqualFold(p.next().Text, "KEY")):
		p.advance()
		p.advance()
		from, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		p.matchUnquotedWord("TO")
		to, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		return New("RenameIndex", Arg{"this", from}, Arg{"to", to}), nil
	case p.atWords("RENAME", "TO"):
		p.advance()
		p.advance()
		target, err := p.parseTableName()
		if err != nil {
			return nil, err
		}
		return New("AlterRename", Arg{"this", target}), nil
	case p.atWords("RENAME", "COLUMN"):
		p.advance()
		p.advance()
		exists := false
		if p.atWords("IF", "EXISTS") {
			p.advance()
			p.advance()
			exists = true
		}
		from, err := p.parseColumn()
		if err != nil {
			return nil, err
		}
		if !p.atWords("TO") {
			return nil, p.unsupported("RENAME COLUMN without TO")
		}
		p.advance()
		to, err := p.parseColumn()
		if err != nil {
			return nil, err
		}
		return New("RenameColumn",
			Arg{"this", from}, Arg{"to", to}, Arg{"exists", exists}), nil
	case p.at(TokALTER) && p.dialect == "mysql" && p.next() != nil && strings.EqualFold(p.next().Text, "INDEX"):
		p.advance()
		p.advance()
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		node := New("AlterIndex", Arg{"this", name})
		switch {
		case p.matchUnquotedWord("VISIBLE"):
			node.Set("visible", true)
		case p.matchUnquotedWord("INVISIBLE"):
			node.Set("visible", false)
		default:
			return nil, p.unsupported("ALTER INDEX without VISIBLE or INVISIBLE")
		}
		return node, nil
	case p.at(TokALTER):
		p.advance()
		// A handful of words name Redshift's own shape rather than a
		// column: DISTKEY/DISTSTYLE pick how rows are distributed across
		// nodes, SORTKEY/COMPOUND how they are ordered within one. Tried
		// before the ALTER [COLUMN] default, matching the reference's own
		// dispatch table.
		switch {
		case p.atWords("DISTKEY"), p.atWords("DISTSTYLE"):
			p.advance()
			return p.parseAlterDistStyle()
		case p.atWords("SORTKEY"):
			p.advance()
			return p.parseAlterSortKey(nil)
		case p.atWords("COMPOUND"):
			p.advance()
			return p.parseAlterSortKey(true)
		}
		if p.atWords("COLUMN") {
			p.advance()
		}
		return p.parseAlteredColumn()
	case p.at(TokSET):
		p.advance()
		return p.parseAlterSet()
	// ClickHouse's MODIFY COLUMN is the generic ALTER COLUMN; a MODIFY of
	// anything else sets properties, which is not read here.
	case p.dialect == "clickhouse" && p.atWords("MODIFY"):
		p.advance()
		if !p.match(TokCOLUMN) {
			return nil, p.unsupported("MODIFY of anything but a COLUMN")
		}
		return p.parseAlteredColumn()
	case p.atWords("MODIFY"), p.atWords("CHANGE"):
		rename := p.atWords("CHANGE")
		p.advance()
		return p.parseMySQLModifyColumn(rename)
	}
	return nil, p.unsupported("an ALTER TABLE action this port does not read")
}

// parseMySQLModifyColumn is the reference's own `_parse_alter_table_modify`:
// `MODIFY [COLUMN] name coldef` renames nothing; `CHANGE [COLUMN] old new
// coldef` reads a SECOND name and carries the first as `rename_from`. Both
// then read the rest of a column definition the same way ADD COLUMN does.
func (p *parser) parseMySQLModifyColumn(rename bool) (*Expression, error) {
	p.match(TokCOLUMN)
	column, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	var renameFrom *Expression
	if rename {
		renameFrom = column
		column, err = p.parseIdentifier()
		if err != nil {
			return nil, err
		}
	}
	kind, err := p.parseColumnType()
	if err != nil {
		return nil, err
	}
	constraints, err := p.parseColumnConstraints()
	if err != nil {
		return nil, err
	}
	var position *Expression
	switch {
	case p.atWords("FIRST"):
		p.advance()
		position = New("ColumnPosition", Arg{"position", "FIRST"})
	case p.atWords("AFTER"):
		p.advance()
		after, err := p.parseColumn()
		if err != nil {
			return nil, err
		}
		position = New("ColumnPosition",
			Arg{"this", after}, Arg{"position", "AFTER"})
	}
	columnDef := New("ColumnDef",
		Arg{"this", column}, Arg{"kind", kind},
		Arg{"constraints", constraints},
		Arg{"position", position})
	return New("ModifyColumn", Arg{"this", columnDef}, Arg{"rename_from", renameFrom}), nil
}

// parseAddedColumn reads one column definition an ALTER adds.
//
// The definition carries one argument the same definition inside a CREATE
// does not: whether the column had to be absent.
func (p *parser) parseAddedColumn(exists bool) (*Expression, error) {
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	kind, err := p.parseColumnType()
	if err != nil {
		return nil, err
	}
	constraints, err := p.parseColumnConstraints()
	if err != nil {
		return nil, err
	}
	if constraints == nil {
		constraints = []*Expression{}
	}
	// Where the new column goes among the ones already there.
	var position *Expression
	switch {
	case p.atWords("FIRST"):
		p.advance()
		position = New("ColumnPosition", Arg{"position", "FIRST"})
	case p.atWords("AFTER"):
		p.advance()
		after, err := p.parseColumn()
		if err != nil {
			return nil, err
		}
		position = New("ColumnPosition",
			Arg{"this", after}, Arg{"position", "AFTER"})
	}
	return New("ColumnDef",
		Arg{"this", name}, Arg{"kind", kind},
		Arg{"constraints", constraints},
		Arg{"position", position},
		Arg{"exists", exists}), nil
}

// parseAlterDistStyle reads Redshift's `ALTER TABLE t ALTER DISTKEY|DISTSTYLE
// ...`, entered with the dispatch word already consumed. ALL/EVEN/AUTO name
// the style directly; anything else is the column an explicit KEY DISTKEY
// names -- the optional phrase only appears after the DISTSTYLE spelling,
// since a bare DISTKEY dispatch has already consumed that word itself.
func (p *parser) parseAlterDistStyle() (*Expression, error) {
	if p.atWords("ALL") || p.atWords("EVEN") || p.atWords("AUTO") {
		word := strings.ToUpper(p.curr().Text)
		p.advance()
		return New("AlterDistStyle", Arg{"this", New("Var", Arg{"this", word})}), nil
	}
	if p.atWords("KEY") && p.next() != nil && strings.EqualFold(p.next().Text, "DISTKEY") {
		p.advance()
		p.advance()
	}
	// _parse_column() in the reference, not the narrower column-only rule:
	// this is the general postfix path, and Redshift's `(+)` join_mark
	// applies to whatever it returns.
	col, err := p.parsePostfix()
	if err != nil {
		return nil, err
	}
	return New("AlterDistStyle", Arg{"this", col}), nil
}

// parseAlterSortKey reads Redshift's `ALTER TABLE t ALTER SORTKEY|COMPOUND
// ...`, entered with the dispatch word already consumed -- except the
// COMPOUND spelling, which still has its own SORTKEY word ahead of it.
// `compound` is nil for the plain SORTKEY form (the reference's node then
// carries no `compound` key at all, not a false one) and true for COMPOUND.
func (p *parser) parseAlterSortKey(compound any) (*Expression, error) {
	if compound != nil {
		if p.atWords("SORTKEY") {
			p.advance()
		}
	}
	if p.at(TokL_PAREN) {
		cols, err := p.parseParenthesisedIdentifiers()
		if err != nil {
			return nil, err
		}
		return New("AlterSortKey", Arg{"expressions", cols}, Arg{"compound", compound}), nil
	}
	if !p.atWords("AUTO") && !p.atWords("NONE") {
		return nil, p.unsupported("ALTER SORTKEY without AUTO, NONE, or a column list")
	}
	word := strings.ToUpper(p.curr().Text)
	p.advance()
	return New("AlterSortKey", Arg{"this", New("Var", Arg{"this", word})}, Arg{"compound", compound}), nil
}

// parseAlteredColumn reads what an `ALTER COLUMN` says about one column: a new
// type, a new default, the removal of one, or a comment. Each lands in a slot
// of its own on the node rather than in a shared one.
// parseAlterCollation reads the name a COLLATE gives. The reference wraps it
// in a Column either way and one dialect keeps the name inside as a Var rather
// than as an Identifier, which is probed rather than named.
func (p *parser) parseAlterCollation() (*Expression, error) {
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	if p.tables.AlterCollateIsVar {
		text, _ := name.Args["this"].(string)
		return New("Column", Arg{"this", New("Var", Arg{"this", text})}), nil
	}
	return New("Column", Arg{"this", name}), nil
}

func (p *parser) parseAlteredColumn() (*Expression, error) {
	// `ALTER INDEX i` is an index action in the dialects that read it, and a
	// column called INDEX nowhere the reference agrees with -- so the bare
	// word is not taken for a column name here.
	if p.dialect != "mysql" && p.atWords("INDEX") && p.next() != nil && p.next().Type != TokDROP {
		return nil, p.unsupported("ALTER INDEX in this dialect")
	}
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	action := New("AlterColumn", Arg{"this", name})
	switch {
	case p.atWords("SET", "DEFAULT"):
		p.advance()
		p.advance()
		value, err := p.parseExpression()
		if err != nil {
			return nil, err
		}
		action.Set("default", value)
	case p.at(TokDROP) && p.next() != nil && strings.EqualFold(p.next().Text, "DEFAULT"):
		p.advance()
		p.advance()
		action.Set("drop", true)
	case p.atWords("DROP", "NOT", "NULL"):
		p.advance()
		p.advance()
		p.advance()
		action.Set("drop", true)
		action.Set("allow_null", true)
	case p.atWords("SET", "VISIBLE"), p.atWords("SET", "INVISIBLE"):
		word := strings.ToUpper(p.next().Text)
		p.advance()
		p.advance()
		action.Set("visible", word)
	case p.atWords("COMMENT"):
		p.advance()
		c := p.curr()
		if c == nil || c.Type != TokSTRING {
			return nil, p.unsupported("COMMENT without a string")
		}
		p.advance()
		action.Set("comment",
			New("Literal", Arg{"this", c.Text}, Arg{"is_string", true}))
	default:
		// Everything else is a RETYPE, and both words that introduce the type
		// are optional: `ALTER COLUMN b INTEGER` says what `ALTER COLUMN b
		// SET DATA TYPE INTEGER` says. The reference falls through to this
		// after every action it knows, so this port does too.
		if p.atWords("SET", "DATA") {
			p.advance()
			p.advance()
		}
		if p.atWords("TYPE") {
			p.advance()
		}
		kind, err := p.parseDataType()
		if err != nil {
			return nil, err
		}
		action.Set("dtype", kind)
		// Both are on the node whenever a type is, whether or not the
		// statement said anything about them.
		if p.at(TokCOLLATE) {
			p.advance()
			collation, err := p.parseAlterCollation()
			if err != nil {
				return nil, err
			}
			action.Set("collate", collation)
		} else {
			action.Set("collate", false)
		}
		if p.at(TokUSING) {
			p.advance()
			using, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			action.Set("using", using)
		} else {
			action.Set("using", false)
		}
		// A retyped column may say whether it now takes nulls, where the
		// dialect reads it there.
		if p.tables.AlterColumnTypeTakesNull {
			switch {
			case p.atWords("NOT", "NULL"):
				p.advance()
				p.advance()
				action.Set("allow_null", false)
			case p.at(TokNULL):
				p.advance()
				action.Set("allow_null", true)
			}
		}
	}
	return action, nil
}

// parseKeyConstraintOptions reads what may follow a REFERENCES: `ON DELETE
// CASCADE`, `ON UPDATE SET NULL`, and the rest of that small vocabulary.
//
// The reference keeps each as a STRING rather than as a node, so the phrase is
// rebuilt here in the spelling it keeps -- upper-cased, one option per entry.
// Anything outside the vocabulary is refused rather than guessed at: an
// unrecognised word after ON is the difference between deleting the children
// and refusing to.
func (p *parser) parseKeyConstraintOptions() ([]string, error) {
	var options []string
	for {
		if p.at(TokON) {
			p.advance()
			event := p.curr()
			if event == nil {
				return nil, p.unsupported("ON without an event")
			}
			p.advance()
			var action string
			switch {
			case p.atWords("NO", "ACTION"):
				p.advance()
				p.advance()
				action = "NO ACTION"
			case p.atWords("CASCADE"):
				p.advance()
				action = "CASCADE"
			case p.atWords("RESTRICT"):
				p.advance()
				action = "RESTRICT"
			case p.at(TokSET) && p.next() != nil && p.next().Type == TokNULL:
				p.advance()
				p.advance()
				action = "SET NULL"
			case p.at(TokSET) && p.next() != nil && strings.EqualFold(p.next().Text, "DEFAULT"):
				p.advance()
				p.advance()
				action = "SET DEFAULT"
			default:
				return nil, p.unsupported("a key constraint action this port does not read")
			}
			// The EVENT keeps the case it was written in; only the action is
			// spelled by the table above.
			options = append(options, "ON "+event.Text+" "+action)
			continue
		}
		// The rest of the vocabulary -- MATCH FULL, DEFERRABLE, INITIALLY
		// DEFERRED, NOT ENFORCED -- is a table of words and the words that
		// may follow each, interleaved with ON in whatever order the
		// statement wrote them: `MATCH FULL ON UPDATE CASCADE` reads MATCH
		// here and returns to the ON case above for what follows it.
		c := p.curr()
		if c == nil {
			break
		}
		follows, known := p.tables.KeyConstraintOptions[strings.ToUpper(c.Text)]
		if !known {
			break
		}
		word := strings.ToUpper(c.Text)
		p.advance()
		if len(follows) > 0 {
			next := p.curr()
			if next == nil {
				return nil, p.unsupported(word + " with nothing after it")
			}
			second := strings.ToUpper(next.Text)
			if !slices.Contains(follows, second) {
				return nil, p.unsupported(word + " " + second)
			}
			p.advance()
			word += " " + second
		}
		options = append(options, word)
	}
	return options, nil
}

// parseViewColumns reads the `(a, b COMMENT 'b')` a view may name its results
// with.
//
// Unlike a table's, these have no types, and the two spellings build different
// nodes: a bare name is an Identifier and a name with something said about it
// is a ColumnDef with no kind at all.
func (p *parser) parseViewColumns() ([]*Expression, error) {
	p.advance() // the opening parenthesis
	var out []*Expression
	for {
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		constraints, err := p.parseColumnConstraints()
		if err != nil {
			return nil, err
		}
		if len(constraints) > 0 {
			out = append(out, New("ColumnDef",
				Arg{"this", name}, Arg{"constraints", constraints}))
		} else {
			out = append(out, name)
		}
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed column list")
	}
	return out, nil
}

// atTableConstraint reports whether a constraint on the TABLE starts here
// rather than a column definition. A column is a name followed by a type; each
// of these is a keyword the reference reserves in this position.
//
// CHECK is the one exception: `CHECK (a > 0)` is the constraint, but a bare
// `check INT` names a COLUMN called check. Only a `(` right after it opens
// the constraint; anything else, including a type, leaves the word to name
// itself.
func (p *parser) atTableConstraint() bool {
	if p.atWords("CHECK") {
		return p.next() != nil && p.next().Type == TokL_PAREN
	}
	if p.dialect == "mysql" && (p.atWords("INDEX") || p.atWords("KEY") ||
		p.atWords("FULLTEXT") || p.atWords("SPATIAL")) {
		return true
	}
	return p.at(TokCONSTRAINT) || p.at(TokPRIMARY_KEY) ||
		p.at(TokFOREIGN_KEY) || p.atWords("UNIQUE") ||
		p.atWords("EXCLUDE") || p.atWords("PERIOD", "FOR", "SYSTEM_TIME") ||
		p.atRisingWaveSchemaItem()
}

// parseTableConstraint reads one constraint on the table as a whole.
//
// A NAMED one is a Constraint holding a LIST of the kinds it names, which is
// a shape of its own rather than the wrapper a named COLUMN constraint uses --
// the two look alike in the text and are different nodes.
func (p *parser) parseTableConstraint() (*Expression, error) {
	if p.at(TokCONSTRAINT) {
		p.advance()
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		// The key may be followed by HOW the index behind it is built, which
		// the reference records as a SECOND kind beside the first rather
		// than as anything on it -- so a named constraint may hold two.
		if p.at(TokPRIMARY_KEY) && p.nextWords("CLUSTERED") ||
			p.at(TokPRIMARY_KEY) && p.nextWords("NONCLUSTERED") {
			p.advance()
			held, err := p.parseIndexTypeConstraint()
			if err != nil {
				return nil, err
			}
			expressions := []*Expression{New("PrimaryKeyColumnConstraint"), held}
			// The index behind the key may go on to say WHERE it is built and
			// HOW it is stored -- T-SQL's own WITH (...) options and an ON
			// naming the filegroup -- each its own entry beside the first
			// two rather than anything held on them.
			options, err := p.parseIndexOptions()
			if err != nil {
				return nil, err
			}
			expressions = append(expressions, options...)
			return New("Constraint",
				Arg{"this", name},
				Arg{"expressions", expressions}), nil
		}
		kind, err := p.parseTableConstraintKind()
		if err != nil {
			return nil, err
		}
		return New("Constraint",
			Arg{"this", name},
			Arg{"expressions", []*Expression{kind}}), nil
	}
	return p.parseTableConstraintKind()
}

// parseTableConstraintKind reads the constraint itself, named or not.
func (p *parser) parseTableConstraintKind() (*Expression, error) {
	switch {
	case p.atRisingWaveSchemaItem():
		item, _, err := p.parseRisingWaveSchemaItem()
		return item, err
	case p.dialect == "mysql" && p.atWords("FULLTEXT"):
		p.advance()
		if p.atWords("INDEX") || p.atWords("KEY") {
			p.advance()
		}
		return p.parseMySQLIndexConstraint("FULLTEXT")
	case p.dialect == "mysql" && p.atWords("SPATIAL"):
		p.advance()
		if p.atWords("INDEX") || p.atWords("KEY") {
			p.advance()
		}
		return p.parseMySQLIndexConstraint("SPATIAL")
	case p.dialect == "mysql" && (p.atWords("INDEX") || p.atWords("KEY")):
		p.advance()
		return p.parseMySQLIndexConstraint("")
	case p.atWords("EXCLUDE"):
		// A rule that no two rows may BOTH satisfy: each member names the
		// operator it is compared with, which makes this an index by another
		// name -- and it reads the same parts one does.
		p.advance()
		params, err := p.parseIndexParameters()
		if err != nil {
			return nil, err
		}
		return New("ExcludeColumnConstraint", Arg{"this", params}), nil
	case p.at(TokPRIMARY_KEY):
		p.advance()
		// MySQL's own PRIMARY KEY carries a NAME of its own, with none of
		// the CONSTRAINT keyword that introduces one everywhere else --
		// `PRIMARY KEY pk_name (id)`, told from the unnamed form by nothing
		// but a bare word standing where the column list's own opening
		// parenthesis would otherwise be.
		name, err := p.parseMySQLPrimaryKeyName()
		if err != nil {
			return nil, err
		}
		members, err := p.parseKeyColumns()
		if err != nil {
			return nil, err
		}
		key := New("PrimaryKey", Arg{"this", name}, Arg{"expressions", members})
		// The parameters are on the node whether or not anything was said
		// about them, holding only the flag that says so -- and where
		// something WAS said, it is an index's own vocabulary: `PRIMARY KEY
		// (i) INCLUDE (a)` carries a column alongside the key.
		params, err := p.parseIndexParameters()
		if err != nil {
			return nil, err
		}
		key.Set("include", params)
		// `PRIMARY KEY (x, y) NOT ENFORCED DEFERRABLE` -- the same vocabulary
		// a reference takes, read by the same reader.
		options, err := p.parseKeyConstraintOptions()
		if err != nil {
			return nil, err
		}
		if len(options) > 0 {
			key.Set("options", options)
		}
		return key, nil
	case p.at(TokFOREIGN_KEY):
		p.advance()
		columns, err := p.parseInsertColumns()
		if err != nil {
			return nil, err
		}
		if !p.at(TokREFERENCES) {
			return nil, p.unsupported("FOREIGN KEY without REFERENCES")
		}
		reference, err := p.parseColumnConstraints()
		if err != nil {
			return nil, err
		}
		if len(reference) != 1 {
			return nil, p.unsupported("FOREIGN KEY with more than a reference")
		}
		return New("ForeignKey",
			Arg{"expressions", columns},
			Arg{"reference", reference[0].Args["kind"]}), nil
	case p.atWords("UNIQUE"):
		p.advance()
		// MySQL (and the reference's own base rule, universally) allows
		// KEY or INDEX right after UNIQUE, said or not -- `UNIQUE KEY`
		// names the same constraint `UNIQUE` alone does.
		if p.atWords("KEY") || p.atWords("INDEX") {
			p.advance()
		}
		// Two NULLs count as equal, so a second row holding one breaks the
		// rule.
		nulls := false
		if p.atWords("NULLS", "NOT", "DISTINCT") {
			p.advance()
			p.advance()
			p.advance()
			nulls = true
		}
		// T-SQL says HOW the index behind the rule is built, and what
		// follows is an ordered column list rather than a plain one.
		if p.atWords("NONCLUSTERED") || p.atWords("CLUSTERED") {
			held, err := p.parseIndexTypeConstraint()
			if err != nil {
				return nil, err
			}
			return New("UniqueColumnConstraint", Arg{"this", held}), nil
		}
		// A rule may be NAMED, and the name stands before the columns. It may
		// also name nothing but an index that already exists, in which case
		// there are no columns at all.
		var name *Expression
		if !p.at(TokL_PAREN) {
			read, err := p.parseIdentifier()
			if err != nil {
				return nil, err
			}
			name = read
		}
		if !p.at(TokL_PAREN) {
			return New("UniqueColumnConstraint",
				Arg{"nulls", nulls},
				Arg{"this", name},
				Arg{"index_type", false}), nil
		}
		columns, err := p.parseInsertColumns()
		if err != nil {
			return nil, err
		}
		schema := New("Schema", Arg{"expressions", columns})
		if name != nil {
			schema = New("Schema", Arg{"this", name}, Arg{"expressions", columns})
		}
		indexType, err := p.parseMySQLUsingIndexType()
		if err != nil {
			return nil, err
		}
		// The arguments are in the order the reference assigns them, which is
		// not the order they are written in.
		return New("UniqueColumnConstraint",
			Arg{"nulls", nulls},
			Arg{"this", schema},
			Arg{"index_type", indexType}), nil
	case p.atWords("PERIOD", "FOR", "SYSTEM_TIME"):
		// The two columns that say when a row was current. They are named
		// once for the table rather than on either column.
		p.advance()
		p.advance()
		p.advance()
		columns, err := p.parseParenthesisedIdentifiers()
		if err != nil {
			return nil, err
		}
		if len(columns) != 2 {
			return nil, p.unsupported("PERIOD FOR SYSTEM_TIME over other than two columns")
		}
		return New("PeriodForSystemTimeConstraint",
			Arg{"this", columns[0]}, Arg{"expression", columns[1]}), nil
	case p.atWords("CHECK"):
		p.advance()
		if !p.match(TokL_PAREN) {
			return nil, p.unsupported("CHECK without a condition")
		}
		condition, err := p.parseExpression()
		if err != nil {
			return nil, err
		}
		if !p.match(TokR_PAREN) {
			return nil, p.unsupported("unclosed CHECK")
		}
		return New("CheckColumnConstraint",
			Arg{"this", condition}, Arg{"enforced", p.atWords("ENFORCED") && p.advanced()}), nil
	}
	return nil, p.unsupported("a table constraint this port does not read")
}

// advanced consumes the current token and reports true, so a match and a
// consume can stand in one condition.
func (p *parser) advanced() bool {
	p.advance()
	return true
}

// parseKeyColumns reads the `(a, b)` a key is over.
//
// T-SQL reads them the way it reads an index -- each may carry a direction --
// so a member is an Ordered over a Column there and a bare Identifier
// everywhere else. Same statement, two shapes, and the dialect decides.
// parseMySQLIndexConstraint is the reference's own `_parse_index_constraint`:
// a schema-level (or ALTER TABLE ADD) index definition, `FULLTEXT`/`SPATIAL`
// carried in as kind by the caller (having already read the word and its
// optional trailing INDEX/KEY of its own), and bare INDEX/KEY passing "".
// The options loop (KEY_BLOCK_SIZE, WITH PARSER, ENGINE_ATTRIBUTE, ...) is
// declined rather than guessed: nothing in the pinned corpus exercises it.
func (p *parser) parseMySQLIndexConstraint(kind string) (*Expression, error) {
	var this *Expression
	if c := p.curr(); c != nil && (c.Type == TokVAR || c.Type == TokIDENTIFIER) {
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		this = id
	}
	var indexType string
	if p.match(TokUSING) {
		c := p.curr()
		if c == nil {
			return nil, p.unsupported("USING without an index type")
		}
		p.advance()
		indexType = c.Text
	}
	members, err := p.parseWrappedOrderedColumns()
	if err != nil {
		return nil, err
	}
	var kindArg any
	if kind != "" {
		kindArg = kind
	}
	// index_type is a Python `and`-chain (`self._match(USING) and ... and
	// self._prev.text`): the LAST falsy operand when USING never matched is
	// the boolean False itself, not an absent field -- recorded that way
	// here too, not simply omitted.
	var indexTypeArg any = false
	if indexType != "" {
		indexTypeArg = indexType
	}
	node := New("IndexColumnConstraint",
		Arg{"this", this}, Arg{"expressions", members}, Arg{"kind", kindArg},
		Arg{"index_type", indexTypeArg})
	options, err := p.parseMySQLIndexOptions()
	if err != nil {
		return nil, err
	}
	if len(options) > 0 {
		node.Set("options", options)
	}
	if p.curr() != nil && !p.at(TokCOMMA) && !p.at(TokR_PAREN) {
		return nil, p.unsupported("an index constraint with options this port does not read")
	}
	return node, nil
}

// parseWrappedOrderedColumns is the reference's own `_parse_wrapped_csv(self
// ._parse_ordered)`: a parenthesised CSV of columns, each always wrapped in
// Ordered whatever the dialect -- unlike PRIMARY KEY's own column list
// (parseKeyColumns), which some dialects keep bare instead.
func (p *parser) parseWrappedOrderedColumns() ([]*Expression, error) {
	if !p.match(TokL_PAREN) {
		return nil, p.unsupported("an index constraint without its columns")
	}
	out, err := p.parseOrderedList()
	if err != nil {
		return nil, err
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed index column list")
	}
	return out, nil
}

func (p *parser) parseKeyColumns() ([]*Expression, error) {
	if !p.tables.PrimaryKeyMembersOrdered {
		return p.parseKeyNames()
	}
	if !p.match(TokL_PAREN) {
		return nil, p.unsupported("a key without its columns")
	}
	var out []*Expression
	for {
		column, err := p.parseColumn()
		if err != nil {
			return nil, err
		}
		// A member may say it holds the TIME the row belongs to rather than
		// anything to sort by, and the reference wraps it rather than
		// ordering it.
		if p.atWords("TIMESERIES") {
			p.advance()
			out = append(out, New("TimeseriesKey", Arg{"this", column}))
			if !p.match(TokCOMMA) {
				break
			}
			continue
		}
		member := New("Ordered", Arg{"this", column})
		desc := false
		switch {
		case p.atWords("DESC"):
			p.advance()
			desc = true
			member.Set("desc", true)
		case p.atWords("ASC"):
			p.advance()
			member.Set("desc", false)
		}
		member.Set("nulls_first", p.nullsFirst(desc))
		out = append(out, member)
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed key column list")
	}
	return out, nil
}

// parseFunctionRest reads everything after `CREATE FUNCTION <name>`.
//
// A function is the one CREATE whose parts are not in a fixed order: the
// properties may come before the body, after it, or on both sides, and the
// reference keeps them in the order they were WRITTEN rather than in the order
// it knows them by. So there is one loop, and each turn of it reads whichever
// part is next.
func (p *parser) parseFunctionRest(name *Expression, kind string, replace, exists, temporary bool) (*Expression, error) {
	this := name
	if p.at(TokL_PAREN) {
		params, err := p.parseFunctionParams()
		if err != nil {
			return nil, err
		}
		udf := New("UserDefinedFunction", Arg{"this", name})
		if len(params) > 0 {
			udf.Set("expressions", params)
		}
		// Always true here: a function written with parentheses is what this
		// node is for, and one written without them never reaches it.
		udf.Set("wrapped", true)
		this = udf
	}

	var properties []*Expression
	if temporary {
		properties = append(properties, New("TemporaryProperty"))
	}
	// A macro may carry SEVERAL bodies, one per parameter list, and which one
	// runs is chosen by how it is called. The shape is only recognisable from
	// the comma and parenthesis that follow the FIRST body, so it is read
	// speculatively and undone when they do not appear.
	if this.Class == "UserDefinedFunction" {
		overloads, err := p.parseMacroOverloads(this)
		if err != nil {
			return nil, err
		}
		if overloads != nil {
			if p.curr() != nil {
				return nil, p.unsupported("CREATE " + kind + " with more than this port reads")
			}
			return New("Create",
				Arg{"this", this}, Arg{"kind", kind}, Arg{"replace", replace},
				Arg{"refresh", false}, Arg{"unique", false},
				Arg{"expression", overloads}, Arg{"exists", exists},
				Arg{"properties", nil}, Arg{"indexes", []*Expression{}},
				Arg{"no_schema_binding", nil},
				// No `begin` at all: the reference never reaches the line
				// that sets it, because the overloads are read in front of
				// the body it belongs to.
				Arg{"begin", nil}, Arg{"clone", nil},
				Arg{"concurrently", false}, Arg{"clustered", nil},
			), nil
		}
	}
	var expression *Expression
	for {
		property, err := p.parseFunctionProperty()
		if err != nil {
			return nil, err
		}
		if property != nil {
			properties = append(properties, property)
			continue
		}
		body, returns, err := p.parseFunctionBody()
		if err != nil {
			return nil, err
		}
		if body == nil {
			break
		}
		if expression != nil {
			return nil, p.unsupported("a function with two bodies")
		}
		expression = body
		if returns != nil {
			properties = append(properties, returns)
		}
	}
	if !p.atStatementEnd() {
		return nil, p.unsupported("CREATE " + kind + " with more than this port reads")
	}

	var props *Expression
	if len(properties) > 0 {
		props = New("Properties", Arg{"expressions", properties})
	}
	var begin any = false
	switch {
	case expression != nil && expression.Class == "Heredoc":
		begin = nil
	case expression != nil && expression.Class == "Block":
		// Only a T-SQL statement body is a Block, opened by BEGIN.
		begin = true
	}
	return New("Create",
		Arg{"this", this},
		Arg{"kind", kind},
		Arg{"replace", replace},
		Arg{"refresh", false},
		Arg{"unique", false},
		Arg{"expression", expression},
		Arg{"exists", exists},
		Arg{"properties", props},
		Arg{"indexes", []*Expression{}},
		Arg{"no_schema_binding", nil},
		// A function carries this where a table does not: the reference sets
		// it false rather than leaving it off -- except when the body is a
		// heredoc, where it never gets as far as setting it.
		Arg{"begin", begin},
		Arg{"clone", nil},
		Arg{"concurrently", false},
		Arg{"clustered", nil},
	), nil
}

// parseFunctionParams reads the parenthesised parameter list.
//
// Two spellings live in it. `add(INT, INT)` names no parameters at all and the
// reference keeps each TYPE as a bare Identifier; `add(a INT)` names one and
// builds a ColumnDef. Which it is depends on whether anything follows the word.
func (p *parser) parseFunctionParams() ([]*Expression, error) {
	p.advance() // the opening parenthesis
	var out []*Expression
	if p.at(TokR_PAREN) {
		p.advance()
		return out, nil
	}
	for {
		param, err := p.parseFunctionParam()
		if err != nil {
			return nil, err
		}
		out = append(out, param)
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed parameter list")
	}
	return out, nil
}

// parseFunctionParam reads one parameter.
func (p *parser) parseFunctionParam() (*Expression, error) {
	mode, wasModeWord := p.parseParameterMode()
	var name *Expression
	if named := p.parseParameterName(); named != nil {
		// T-SQL names a function's parameters the way it names variables, and
		// the reference keeps the marker: `@bar` is a Parameter, not an
		// identifier that happens to start with a symbol.
		name = named
	} else if mode == nil && wasModeWord {
		// The word turned out to be the parameter's NAME -- `foo(variadic
		// INT[])` declares one called variadic -- and the tokenizer gives it a
		// keyword's token, which is not one an identifier may usually take.
		c := p.curr()
		p.advance()
		name = New("Identifier", Arg{"this", c.Text}, Arg{"quoted", false})
	} else {
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		name = id
	}
	// Nothing after the name means the name WAS the type: `add(INT, INT)`
	// declares two unnamed parameters, and the reference keeps each as a bare
	// Identifier rather than as a definition with no name.
	if p.at(TokCOMMA) || p.at(TokR_PAREN) {
		return name, nil
	}
	// A parameter's type may be introduced by AS -- `@v1 AS INTEGER` -- which
	// the reference matches and drops: the word is not part of the tree.
	p.match(TokALIAS)
	// A parameter is read as a column definition, so its type is a
	// schema's: Databricks keeps VARCHAR(3) here where a cast drops the 3.
	was := p.inColumnType
	p.inColumnType = true
	kind, err := p.parseDataType()
	p.inColumnType = was
	if err != nil {
		return nil, err
	}
	def := New("ColumnDef", Arg{"this", name}, Arg{"kind", kind})
	var constraints []*Expression
	if mode != nil {
		// The mode goes in the constraint list UNWRAPPED, unlike everything
		// else that lands there.
		constraints = append(constraints, mode)
	}
	if !p.tables.ColumnDefaultAfterEquals || p.parameterModeWord() == "" {
		rest, err := p.parseColumnConstraints()
		if err != nil {
			return nil, err
		}
		constraints = append(constraints, rest...)
	}
	if len(constraints) > 0 {
		def.Set("constraints", constraints)
	}
	// `= <value>` after the type is the parameter's DEFAULT, where the
	// dialect reads one. Probed rather than named: only T-SQL does, and it
	// reads one after any column definition rather than only a parameter's.
	if p.tables.ColumnDefaultAfterEquals && p.match(TokEQ) {
		value, err := p.parseDisjunction()
		if err != nil {
			return nil, err
		}
		def.Set("default", value)
	}
	// And after that, T-SQL's mode: OUTPUT (or OUT) hands a value back to the
	// caller, READONLY marks a table-valued parameter. The reference keeps
	// the word as written.
	if word := p.parameterModeWord(); p.tables.ColumnDefaultAfterEquals && word != "" {
		p.advance()
		def.Set("output", word)
	}
	return def, nil
}

// parameterModeWord is the T-SQL parameter mode at the cursor, as written, or
// "" when there is none.
func (p *parser) parameterModeWord() string {
	if p.atWordsAny("OUT", "OUTPUT", "READONLY") {
		return p.curr().Text
	}
	return ""
}

// parseParameterMode reads `IN`, `OUT`, `INOUT` or `VARIADIC` when one of them
// is a MODE rather than a name.
//
// `foo(out INT)` declares a parameter called `out` of type INT; `foo(OUT b
// INT)` declares an output parameter called `b`. The word is a mode only when
// a name AND a type follow it, so the decision needs a look at what comes
// after -- and the port rewinds when the guess is wrong.
func (p *parser) parseParameterMode() (mode *Expression, wasModeWord bool) {
	input, output, variadic := false, false, false
	switch {
	case p.atWords("INOUT"):
		input, output = true, true
	case p.atWords("IN"):
		input = true
	case p.atWords("OUT"):
		output = true
	case p.at(TokVARIADIC), p.atWords("VARIADIC"):
		variadic = true
	default:
		return nil, false
	}
	mark := p.index
	p.advance()
	// The word is a mode only if a NAME and a TYPE both follow it. Looking
	// for a name and "something after it" is not enough: `variadic INT[]`
	// declares a parameter CALLED variadic, and the `[` after INT would pass
	// that weaker test while the whole thing is one type, not two things. So
	// the rest is parsed for real and the position put back if it fails --
	// and nothing is asked about what comes AFTER the type, because a
	// constraint may follow one: `OUT a INT NOT NULL` is still a mode.
	after := p.index
	if _, err := p.parseIdentifier(); err != nil {
		p.index = mark
		return nil, true
	}
	if _, err := p.parseDataType(); err != nil {
		p.index = mark
		return nil, true
	}
	p.index = after
	return New("InOutColumnConstraint",
		Arg{"input_", input}, Arg{"output", output}, Arg{"variadic", variadic}), true
}

// parseFunctionProperty reads one of the words a function may be described by,
// or nil when none is here.
func (p *parser) parseFunctionProperty() (*Expression, error) {
	if p.atWords("SQL SECURITY") {
		return p.parseSQLSecurityProperty()
	}
	// T-SQL's `WITH SCHEMABINDING` and the other options read as a
	// procedure's do, as the reference reads them.
	if p.dialect == "tsql" && p.at(TokWITH) {
		options, err := p.parseProcedureOptions()
		if err != nil {
			return nil, err
		}
		return options[0], nil
	}
	switch {
	case p.at(TokLANGUAGE) || p.atWords("LANGUAGE"):
		p.advance()
		c := p.curr()
		if c == nil {
			return nil, p.unsupported("LANGUAGE without a language")
		}
		p.advance()
		// The name keeps the case it was written in.
		return New("LanguageProperty",
			Arg{"this", New("Var", Arg{"this", c.Text})}), nil
	case p.atWords("RETURNS", "NULL", "ON", "NULL", "INPUT"):
		for range 5 {
			p.advance()
		}
		// The reference records this as a second RETURNS property rather than
		// as a kind of its own.
		return New("ReturnsProperty", Arg{"is_table", false}, Arg{"null", true}), nil
	case p.atWords("RETURNS"):
		p.advance()
		return p.parseReturnsProperty()
	case p.atWords("IMMUTABLE"), p.atWords("STABLE"), p.atWords("VOLATILE"):
		word := strings.ToUpper(p.curr().Text)
		p.advance()
		return New("StabilityProperty",
			Arg{"this", New("Literal", Arg{"this", word}, Arg{"is_string", true})}), nil
	// DETERMINISTIC is the standard SQL word for the same thing IMMUTABLE
	// says, and the reference folds it into that property rather than
	// keeping a class of its own -- so it is not written back as itself.
	case p.atWords("DETERMINISTIC"):
		p.advance()
		return New("StabilityProperty",
			Arg{"this", New("Literal", Arg{"this", "IMMUTABLE"}, Arg{"is_string", true})}), nil
	case p.atWords("STRICT"):
		p.advance()
		return New("StrictProperty"), nil
	case p.atWords("HANDLER"):
		// The name of what actually runs, where the body is elsewhere.
		p.advance()
		c := p.curr()
		if c == nil || c.Type != TokSTRING {
			return nil, p.unsupported("HANDLER without a name")
		}
		p.advance()
		return New("HandlerProperty", Arg{"this",
			New("Literal", Arg{"this", c.Text}, Arg{"is_string", true})}), nil
	case p.atWords("PARAMETER", "STYLE"):
		// How the arguments reach the body: PANDAS hands them over a column
		// at a time, SCALAR a row at a time.
		p.advance()
		p.advance()
		c := p.curr()
		if c == nil {
			return nil, p.unsupported("PARAMETER STYLE without a style")
		}
		p.advance()
		return New("ParameterStyleProperty", Arg{"this", strings.ToUpper(c.Text)}), nil
	case p.atWords("ENVIRONMENT"):
		// What the body needs around it, as a parenthesised list of settings.
		p.advance()
		if !p.at(TokL_PAREN) {
			return nil, p.unsupported("ENVIRONMENT without its settings")
		}
		settings, err := p.parseParenthesisedList()
		if err != nil {
			return nil, err
		}
		// The reference spells the class without its second N.
		return New("EnviromentProperty", Arg{"expressions", settings}), nil
	case p.atWords("CALLED", "ON", "NULL", "INPUT"):
		for range 4 {
			p.advance()
		}
		return New("CalledOnNullInputProperty"), nil
	case p.atWords("READS", "SQL", "DATA"):
		for range 3 {
			p.advance()
		}
		return New("SqlReadWriteProperty", Arg{"this", "READS SQL DATA"}), nil
	case p.atWords("MODIFIES", "SQL", "DATA"):
		for range 3 {
			p.advance()
		}
		return New("SqlReadWriteProperty", Arg{"this", "MODIFIES SQL DATA"}), nil
	case p.atWords("CONTAINS", "SQL"):
		p.advance()
		p.advance()
		return New("SqlReadWriteProperty", Arg{"this", "CONTAINS SQL"}), nil
	case p.atWords("NO", "SQL"):
		p.advance()
		p.advance()
		return New("SqlReadWriteProperty", Arg{"this", "NO SQL"}), nil
	case p.at(TokSET):
		start := *p.curr()
		p.advance()
		name, err := p.parseColumn()
		if err != nil {
			return nil, err
		}
		// `TO` and `=` are the same thing here and the reference keeps neither
		// -- the item is an equality either way, and the dialect decides how
		// it is spelled back.
		if !p.match(TokALIAS) && !p.atWords("TO") && !p.at(TokEQ) {
			// `SET foo FROM CURRENT` takes its value from the session, which
			// the reference's own SET parser does not read either -- it
			// retreats to the keyword and keeps the rest of the statement as
			// raw text, the same give-up parseAsCommand replicates.
			return New("SetConfigProperty", Arg{"this", p.parseAsCommand(start)}), nil
		}
		if p.atWords("TO") || p.at(TokEQ) {
			p.advance()
		}
		value, err := p.parseExpression()
		if err != nil {
			return nil, err
		}
		if p.curr() != nil {
			// The reference reads a SET as a setting only when it ENDS the
			// statement; with anything after it, it retreats to the keyword
			// the same way and swallows the rest as raw text.
			return New("SetConfigProperty", Arg{"this", p.parseAsCommand(start)}), nil
		}
		item := New("SetItem", Arg{"this",
			New("EQ", Arg{"this", name}, Arg{"expression", value})})
		return New("SetConfigProperty", Arg{"this", New("Set",
			Arg{"expressions", []*Expression{item}},
			Arg{"unset", false}, Arg{"tag", false})}), nil
	}
	return nil, nil
}

// parseReturnsProperty reads what follows RETURNS: a type, the word TABLE, or
// TABLE with the columns it returns.
func (p *parser) parseReturnsProperty() (*Expression, error) {
	// T-SQL NAMES the table a function returns -- `RETURNS @foo TABLE (...)`
	// -- and the name lands on this property rather than on the schema, after
	// the flag that says there is one.
	named := p.parseParameterName()
	if named != nil && !p.atWords("TABLE") {
		return nil, p.unsupported("a named RETURNS that is not a table")
	}
	if !p.atWords("TABLE") {
		kind, err := p.parseDataType()
		if err != nil {
			return nil, err
		}
		return New("ReturnsProperty", Arg{"this", kind}, Arg{"is_table", false}), nil
	}
	p.advance()
	// Bare TABLE is a WORD, not a schema: the shape is what the writer looks
	// at, so the two cannot be merged.
	this := New("Var", Arg{"this", "TABLE"})
	property := New("ReturnsProperty")
	if p.at(TokL_PAREN) {
		columns, err := p.parseColumnDefs()
		if err != nil {
			return nil, err
		}
		property.Set("this", New("Schema",
			Arg{"this", this}, Arg{"expressions", columns}))
	} else {
		property.Set("this", this)
	}
	property.Set("is_table", true)
	if named != nil {
		property.Set("table", named)
	}
	return property, nil
}

// parseFunctionBody reads what the function DOES, and -- for the one dialect
// that spells a return type there -- the property that came with it.
//
// Returns (nil, nil, nil) when no body starts here.
func (p *parser) parseFunctionBody() (body, returns *Expression, err error) {
	switch {
	case p.at(TokSELECT), p.at(TokWITH), p.at(TokVALUES):
		// A function body may be a query with no AS in front of it. The
		// writer puts the AS back: `SQL SECURITY INVOKER SELECT 'abc'`
		// is `SQL SECURITY INVOKER AS SELECT 'abc'`.
		query, err := p.parseQuery()
		if err != nil {
			return nil, nil, err
		}
		return query, nil, nil
	case p.atWords("RETURN"):
		p.advance()
		inner, err := p.parseReturnBody()
		if err != nil {
			return nil, nil, err
		}
		return New("Return", Arg{"this", inner}), nil, nil
	case p.dialect == "tsql" && (p.at(TokBEGIN) || p.atWords("AS", "BEGIN")):
		p.match(TokALIAS)
		p.advance()
		body, err := p.parseTSQLStatements(true)
		return body, nil, err
	case p.match(TokALIAS):
		// `AS TABLE <query>` is DuckDB's way of saying the function returns a
		// table; elsewhere those words are not a return type at all, and
		// reading them as one would build a property the reference never made.
		if p.tables.FunctionAsTableRead && p.atWords("TABLE") {
			p.advance()
			query, err := p.parseQuery()
			if err != nil {
				return nil, nil, err
			}
			return query, New("ReturnsProperty",
				Arg{"this", New("Schema", Arg{"this", New("Var", Arg{"this", "TABLE"})})},
				Arg{"is_table", true}), nil
		}
		if p.atWords("RETURN") {
			p.advance()
			inner, err := p.parseReturnBody()
			if err != nil {
				return nil, nil, err
			}
			return New("Return", Arg{"this", inner}), nil, nil
		}
		if c := p.curr(); c != nil && c.Type == TokSTRING {
			start := p.index
			p.advance()
			body := New("Literal", Arg{"this", c.Text}, Arg{"is_string", true})
			p.locate(body, start)
			return body, nil, nil
		}
		// `AS $$ ... $$` holds a body in another language entirely, and the
		// reference keeps the text without reading it. The TAG between the
		// dollars is not kept, so `$FOO$ ... $FOO$` comes back as `$$ ... $$`.
		if c := p.curr(); c != nil && c.Type == TokHEREDOC_STRING {
			start := p.index
			p.advance()
			body := New("Heredoc", Arg{"this", c.Text})
			p.locate(body, start)
			return body, nil, nil
		}
		// Where a dialect's own `$` is a PARAMETER rather than a heredoc
		// keyword, the tokenizer never marks the body at all -- so the
		// reference reconstructs it from raw tokens instead, and this does
		// the same. Unlike the tokenizer-marked form, this ONE keeps the tag
		// a TAGGED heredoc carried: `$FOO$ ... $FOO$` writes its FOO back.
		if heredoc, matched, herr := p.parseDollarHeredoc(); herr != nil {
			return nil, nil, herr
		} else if matched {
			return heredoc, nil, nil
		}
		// ClickHouse's user-defined function IS a lambda: `AS (x) -> x + 1`.
		if p.dialect == "clickhouse" {
			inner, err := p.parseCallArgument()
			return inner, nil, err
		}
		inner, err := p.parseReturnBody()
		if err != nil {
			return nil, nil, err
		}
		return inner, nil, nil
	}
	return nil, nil, nil
}

// parseDollarHeredoc reads a dollar-quoted body -- `$$ ... $$` or a TAGGED
// `$FOO$ ... $FOO$` -- for a dialect whose tokenizer reads `$` as PARAMETER
// rather than opening one itself, so the body was never marked and is
// reconstructed from raw source text instead. Returning matched=false
// leaves the cursor where it was: the opening `$` may belong to something
// else entirely.
func (p *parser) parseDollarHeredoc() (*Expression, bool, error) {
	if c := p.curr(); c == nil || c.Text != "$" {
		return nil, false, nil
	}
	mark := p.index
	p.advance() // the first $
	if !p.isConnected() || p.curr() == nil {
		p.index = mark
		return nil, false, nil
	}
	tags := []string{"$", strings.ToUpper(p.curr().Text)}
	p.advance()
	var tagText string
	if tags[1] != "$" {
		if p.isConnected() && p.curr() != nil && p.curr().Text == "$" {
			tagText = tags[1]
			tags = append(tags, "$")
			p.advance()
		} else {
			p.index = mark
			return nil, false, nil
		}
	}
	if p.curr() == nil {
		return nil, false, p.unsupported("no closing " + strings.Join(tags, "") + " found")
	}
	start := p.curr()
	for p.curr() != nil {
		if p.atTagSequence(tags) {
			text := sliceRunes(p.sql, start.Start, p.tokens[p.index-1].End+1)
			for range tags {
				p.advance()
			}
			var tagArg any
			if tagText != "" {
				tagArg = tagText
			}
			return New("Heredoc", Arg{"this", text}, Arg{"tag", tagArg}), true, nil
		}
		p.advance()
	}
	return nil, false, p.unsupported("no closing " + strings.Join(tags, "") + " found")
}

// atTagSequence reports whether the tokens starting here spell out tags, one
// token's text per entry, without consuming them.
func (p *parser) atTagSequence(tags []string) bool {
	for i, tag := range tags {
		idx := p.index + i
		if idx >= len(p.tokens) || !strings.EqualFold(p.tokens[idx].Text, tag) {
			return false
		}
	}
	return true
}

// isConnected reports whether the token just consumed and the one standing
// now are ADJACENT in the source -- no space between them -- which is how a
// dollar-quote's own parts are told from an ordinary `$` next to a word.
func (p *parser) isConnected() bool {
	if p.index == 0 || p.index >= len(p.tokens) {
		return false
	}
	return p.tokens[p.index-1].End+1 == p.tokens[p.index].Start
}

// parseReturnBody reads the expression or query a function hands back.
func (p *parser) parseReturnBody() (*Expression, error) {
	if p.at(TokSELECT) || p.at(TokWITH) {
		return p.parseQuery()
	}
	return p.parseExpression()
}

// parseParameterName reads `@name` where a parameter's name is spelled that
// way, and nil where it is not.
func (p *parser) parseParameterName() *Expression {
	c := p.curr()
	if c == nil || c.Type != TokPARAMETER || c.Text != "@" ||
		p.tables.Placeholder.AtName != "Parameter" {
		return nil
	}
	n := p.next()
	if !isParameterName(n) {
		return nil
	}
	p.advance()
	p.advance()
	return New("Parameter", Arg{"this", New("Var", Arg{"this", n.Text})})
}

// parseGenerated reads what follows GENERATED on a column.
//
// Three constructs share the word, and what comes after AS decides which: a
// column the engine fills from a SEQUENCE (`AS IDENTITY`), one it computes
// and stores (`AS (expr) STORED`), and one it computes without storing
// (`AS (expr)`) -- which the reference records as an identity carrying an
// expression rather than as a computed column, odd as that reads.
func (p *parser) parseGenerated() (*Expression, error) {
	always := false
	onNull := false
	switch {
	case p.atWords("ALWAYS"):
		p.advance()
		always = true
	case p.atWords("BY", "DEFAULT"):
		p.advance()
		p.advance()
		if p.atWords("ON", "NULL") {
			p.advance()
			p.advance()
			onNull = true
		}
	default:
		return nil, p.unsupported("GENERATED without ALWAYS or BY DEFAULT")
	}
	if !p.match(TokALIAS) {
		return nil, p.unsupported("GENERATED without AS")
	}

	if p.at(TokL_PAREN) {
		// The parentheses are not kept: the reference kept the expression
		// alone here, unlike T-SQL's own `AS (x) PERSISTED`, which keeps them.
		p.advance()
		value, err := p.parseExpression()
		if err != nil {
			return nil, err
		}
		if !p.match(TokR_PAREN) {
			return nil, p.unsupported("unclosed generated expression")
		}
		// SQLite's own override: an expression-bearing GENERATED is always a
		// computed column, recording whether STORED (not VIRTUAL) was said.
		if p.dialect == "sqlite" {
			stored := p.atWords("STORED")
			if stored || p.atWords("VIRTUAL") {
				p.advance()
			}
			return New("ComputedColumnConstraint", Arg{"this", value}, Arg{"persisted", stored}), nil
		}
		if p.atWords("STORED") || (p.atWords("VIRTUAL") && p.dialect == "mysql") {
			// Only some dialects' own override records WHICH of the two was
			// written -- MySQL's does, PostgreSQL's does not, having no
			// VIRTUAL to tell STORED apart from in the first place.
			var persisted any
			if p.tables.GeneratedStoredSetsPersisted {
				persisted = strings.EqualFold(p.curr().Text, "STORED")
			}
			p.advance()
			return New("ComputedColumnConstraint",
				Arg{"this", value}, Arg{"persisted", persisted}), nil
		}
		if !always {
			return nil, p.unsupported("a computed column that is not ALWAYS")
		}
		// Without STORED it is a computed column in Databricks and an
		// identity CARRYING an expression everywhere else. One statement,
		// two nodes, and the dialect decides which.
		if p.tables.GeneratedExpressionIsComputed {
			return New("ComputedColumnConstraint", Arg{"this", value}), nil
		}
		return New("GeneratedAsIdentityColumnConstraint",
			Arg{"this", true}, Arg{"expression", value}), nil
	}
	// `GENERATED ALWAYS AS ROW START` says what the column TRACKS rather than
	// how it is filled: the two ends of the period a row was current for. The
	// word HIDDEN keeps it out of a `SELECT *`.
	if p.atWords("ROW") {
		p.advance()
		start := p.atWords("START")
		if start {
			p.advance()
		} else if p.at(TokEND) {
			p.advance()
		}
		hidden := p.atWords("HIDDEN")
		if hidden {
			p.advance()
		}
		return New("GeneratedAsRowColumnConstraint",
			Arg{"start", start}, Arg{"hidden", hidden}), nil
	}
	if !p.atWords("IDENTITY") {
		return nil, p.unsupported("a GENERATED column this port does not read")
	}
	p.advance()

	identity := New("GeneratedAsIdentityColumnConstraint", Arg{"this", always})
	if !always {
		identity.Set("on_null", onNull)
	}
	if !p.at(TokL_PAREN) {
		return identity, nil
	}
	p.advance()
	var start, increment, minvalue, maxvalue *Expression
	var cycle any
	for !p.at(TokR_PAREN) {
		switch {
		case p.atWords("START", "WITH"):
			p.advance()
			p.advance()
			value, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			start = value
		case p.atWords("INCREMENT", "BY"):
			p.advance()
			p.advance()
			value, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			increment = value
		case p.atWords("MINVALUE"):
			p.advance()
			value, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			minvalue = value
		case p.atWords("MAXVALUE"):
			p.advance()
			value, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			maxvalue = value
		case p.atWords("NO", "CYCLE"):
			p.advance()
			p.advance()
			cycle = false
		case p.atWords("CYCLE"):
			p.advance()
			cycle = true
		case start == nil && p.at(TokNUMBER):
			// Redshift's positional form, IDENTITY(seed, step): the reference
			// reads a comma list of numbers where no START WITH came first.
			// A lone number is the seed with no step.
			value, err := p.parseBitwise()
			if err != nil {
				return nil, err
			}
			start = value
			if p.match(TokCOMMA) {
				value, err := p.parseBitwise()
				if err != nil {
					return nil, err
				}
				increment = value
			}
		default:
			return nil, p.unsupported("an IDENTITY option this port does not read")
		}
	}
	p.advance() // the closing parenthesis
	// Set in the reference's order, which is not the order they may be
	// written in.
	if start != nil {
		identity.Set("start", start)
	}
	if increment != nil {
		identity.Set("increment", increment)
	}
	if minvalue != nil {
		identity.Set("minvalue", minvalue)
	}
	if maxvalue != nil {
		identity.Set("maxvalue", maxvalue)
	}
	if cycle != nil {
		identity.Set("cycle", cycle)
	}
	return identity, nil
}

// parseCreateBody reads the query a CREATE is given.
//
// The parentheses around one are KEPT: `CREATE TABLE t AS (SELECT 1)` holds a
// Subquery where `CREATE TABLE t AS SELECT 1` holds the Select itself, and the
// two are different trees for what an engine runs the same way.
func (p *parser) parseCreateBody() (*Expression, error) {
	if !p.at(TokL_PAREN) {
		start := p.index
		query, err := p.parseQuery()
		if err == nil {
			return query, nil
		}
		// Some dialects put a TABLE where the query goes -- `CREATE TABLE t
		// AS other` copies one table into another -- and the reference falls
		// back to reading one when no query is there. The name may be a word
		// that spells an option elsewhere: `CREATE TABLE t AS "minvalue"`.
		p.index = start
		if table, terr := p.parseTableName(); terr == nil && p.curr() == nil {
			return table, nil
		}
		p.index = start
		return nil, err
	}
	p.advance()
	inner, err := p.parseQuery()
	if err != nil {
		return nil, err
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed query")
	}
	// A parenthesised query may be the LEFT of a set operation: `CREATE TABLE
	// t AS (SELECT 1) UNION ALL (SELECT 2)` makes the table from both.
	return p.parseSetOperations(New("Subquery", Arg{"this", inner}))
}

// parseIndexRest reads everything after `CREATE [UNIQUE] INDEX`.
//
// The name is OPTIONAL -- PostgreSQL lets the server choose one -- and the
// columns are ORDERED members, each of which may say where its nulls go.
func (p *parser) parseIndexRest(replace, unique, temporary bool, kind string, clustered any) (*Expression, error) {
	if temporary {
		return nil, p.unsupported("CREATE TEMPORARY INDEX")
	}
	concurrently := false
	// A QUOTED name that happens to spell the word is a name, not the option:
	// `CREATE INDEX "concurrently" ON t(x)` names an index.
	if c := p.curr(); c != nil && c.Type != TokIDENTIFIER && p.atWords("CONCURRENTLY") {
		p.advance()
		concurrently = true
	}
	exists := false
	if p.atWords("IF", "NOT", "EXISTS") {
		p.advance()
		p.advance()
		p.advance()
		exists = true
	}

	index := New("Index")
	if !p.atWords("ON") {
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		index.Set("this", name)
	}
	if !p.atWords("ON") {
		return nil, p.unsupported("CREATE INDEX without ON")
	}
	p.advance()
	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	index.Set("table", table)
	params, err := p.parseIndexParameters()
	if err != nil {
		return nil, err
	}
	index.Set("params", params)
	if !p.atStatementEnd() {
		return nil, p.unsupported("CREATE INDEX with more than this port reads")
	}

	return New("Create",
		Arg{"this", index},
		Arg{"kind", kind},
		Arg{"replace", replace},
		Arg{"refresh", false},
		Arg{"unique", unique},
		Arg{"expression", nil},
		Arg{"exists", exists},
		Arg{"properties", nil},
		Arg{"indexes", []*Expression{}},
		Arg{"no_schema_binding", nil},
		Arg{"begin", nil},
		Arg{"clone", nil},
		Arg{"concurrently", concurrently},
		Arg{"clustered", clustered},
	), nil
}

// parseIndexParameters reads everything that says HOW an index is built, in
// the one order the reference reads them: the method, the columns, what is
// carried alongside them, where they are stored, which rows they cover, and
// what they are put on.
//
// The same parts describe an EXCLUDE constraint, which is why this is not
// inside the CREATE INDEX reader: a constraint that names a method and a set
// of operators is an index by another name.
func (p *parser) parseIndexParameters() (*Expression, error) {
	// Read in the order they are WRITTEN and set in the order the reference
	// BUILDS them, which is not the same: the where comes after the storage
	// on the page and before it in the node, and a dump compares key order.
	params := New("IndexParameters")
	var using, where, tablespace, on *Expression
	var columns, include []*Expression
	var storage any = false
	// `USING gin(...)` names the method the index is built with. The word
	// after it is kept as a bare Var whatever it is.
	if p.at(TokUSING) {
		p.advance()
		method := p.curr()
		if method == nil {
			return nil, p.unsupported("USING without a method")
		}
		p.advance()
		using = New("Var", Arg{"this", method.Text})
	}
	// The reference never requires a column list here: `CREATE INDEX ix ON
	// t` names an index over none, same as a COLUMNSTORE index that covers
	// the whole table rather than a chosen set of columns.
	if p.at(TokL_PAREN) {
		read, err := p.parseIndexColumns()
		if err != nil {
			return nil, err
		}
		columns = read
	}
	// Columns carried ALONGSIDE the index rather than indexed: they are there
	// to be read without going back to the table.
	if p.atWords("INCLUDE") {
		p.advance()
		names, err := p.parseWrappedCSV(p.parseIdentifier)
		if err != nil {
			return nil, err
		}
		include = names
	}
	// How the index is STORED, as a list of settings under one WITH.
	if p.at(TokWITH) {
		p.advance()
		read, err := p.parseWrappedProperties()
		if err != nil {
			return nil, err
		}
		// Absent is FALSE rather than nothing: the reference records the
		// match itself, and an absent key is a different tree.
		storage = read
	}
	if p.atWords("USING", "INDEX", "TABLESPACE") {
		p.advance()
		p.advance()
		p.advance()
		space := p.curr()
		if space == nil {
			return nil, p.unsupported("TABLESPACE without a name")
		}
		p.advance()
		tablespace = New("Var", Arg{"this", space.Text})
	}
	// A PARTIAL index covers only the rows a condition picks out.
	if p.at(TokWHERE) {
		p.advance()
		condition, err := p.parseDisjunction()
		if err != nil {
			return nil, err
		}
		where = New("Where", Arg{"this", condition})
	}
	// What the index is put ON: a filegroup by name, or a partition scheme
	// with the column it is partitioned by.
	if p.atWords("ON") {
		p.advance()
		read, err := p.parseIndexOn()
		if err != nil {
			return nil, err
		}
		on = read
	}
	params.Set("using", using)
	params.Set("columns", columns)
	params.Set("include", include)
	params.Set("where", where)
	params.Set("with_storage", storage)
	params.Set("tablespace", tablespace)
	params.Set("on", on)
	return params, nil
}

// parseIndexOn reads what an index is stored on: `ON PRIMARY` names a
// filegroup, `ON scheme([col])` a partition scheme and the column it splits by.
func (p *parser) parseIndexOn() (*Expression, error) {
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("ON without a filegroup")
	}
	if p.next() != nil && p.next().Type == TokL_PAREN {
		return p.parseFunction()
	}
	return p.parseIdentifier()
}

// parseIndexColumns reads the `(a, b DESC NULLS LAST)` an index is over. Each
// member is an Ordered, whether or not it says anything about order.
// parseIndexedColumn reads one member of an index: a column, and the operator
// CLASS it is indexed with where one is named. The class is told from what
// follows the column -- a word that orders it, or the punctuation that ends
// the member, means there is none.
func (p *parser) parseIndexedColumn() (*Expression, error) {
	this, err := p.parseExpression()
	if err != nil {
		return nil, err
	}
	if c := p.curr(); c != nil {
		// A name written in QUOTES is a name, never the word it spells, so a
		// quoted "nulls" here is the opclass, not the NULLS keyword ending
		// the member.
		if c.Type != TokIDENTIFIER {
			if _, orders := p.tables.OpclassFollowWords[strings.ToUpper(c.Text)]; orders {
				return this, nil
			}
		}
		if _, ends := p.tables.OpclassFollowTokens[c.Type]; ends {
			return this, nil
		}
	} else {
		return this, nil
	}
	class, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	return New("Opclass", Arg{"this", this}, Arg{"expression", class}), nil
}

func (p *parser) parseIndexColumns() ([]*Expression, error) {
	p.advance() // the opening parenthesis
	var out []*Expression
	for {
		column, err := p.parseIndexedColumn()
		if err != nil {
			return nil, err
		}
		member := New("Ordered", Arg{"this", column})
		desc := false
		switch {
		case p.atWords("DESC"):
			p.advance()
			desc = true
			member.Set("desc", true)
		case p.atWords("ASC"):
			p.advance()
			member.Set("desc", false)
		}
		switch {
		case p.atWords("NULLS", "FIRST"):
			p.advance()
			p.advance()
			member.Set("nulls_first", true)
		case p.atWords("NULLS", "LAST"):
			p.advance()
			p.advance()
			member.Set("nulls_first", false)
		default:
			member.Set("nulls_first", p.nullsFirst(desc))
		}
		// `WITH &&` names the OPERATOR the member is compared with, which is
		// what makes an EXCLUDE an exclusion rather than a uniqueness rule.
		if p.at(TokWITH) {
			p.advance()
			op := p.curr()
			if op == nil {
				return nil, p.unsupported("WITH without an operator")
			}
			p.advance()
			out = append(out, New("WithOperator",
				Arg{"this", member}, Arg{"op", New("Var", Arg{"this", op.Text})}))
		} else {
			out = append(out, member)
		}
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed index column list")
	}
	return out, nil
}

// The statements that are barely statements: a table emptied, a database
// chosen, a transaction opened or closed. Each is small, and each CHANGES
// something, which is why the guard above this port has to see them.

// parseTruncate reads `TRUNCATE TABLE [IF EXISTS] [ONLY] t[, ...]
// [RESTART|CONTINUE IDENTITY] [CASCADE|RESTRICT]`.
func (p *parser) parseTruncate() (*Expression, error) {
	// TRUNCATE(x, n) is the function, not the statement.
	if n := p.next(); n != nil && n.Type == TokL_PAREN {
		return p.parseFunction()
	}
	p.advance() // TRUNCATE
	if !p.atWords("TABLE") {
		return nil, p.unsupported("TRUNCATE without TABLE")
	}
	p.advance()
	exists := false
	if p.atWords("IF", "EXISTS") {
		p.advance()
		p.advance()
		exists = true
	}

	var tables []*Expression
	for {
		only := false
		if p.atWords("ONLY") {
			p.advance()
			only = true
		}
		table, err := p.parseTableName()
		if err != nil {
			return nil, err
		}
		// `t2*` says the table AND everything that inherits from it, which is
		// the default -- the star is written and recorded nowhere.
		if p.at(TokSTAR) {
			p.advance()
		}
		if only {
			table.Set("only", true)
		}
		tables = append(tables, table)
		if !p.match(TokCOMMA) {
			break
		}
	}

	node := New("TruncateTable", Arg{"expressions", tables},
		Arg{"is_database", false}, Arg{"exists", exists})
	// Only a slice of the table's rows: `TRUNCATE TABLE t PARTITION(a = 1)`.
	// What stands inside the parentheses is whatever picks the partition out,
	// which need not be an equality -- `city LIKE 'LA'` picks one too.
	if p.atWords("PARTITION") && p.next() != nil && p.next().Type == TokL_PAREN {
		p.advance()
		members, err := p.parseParenthesisedList()
		if err != nil {
			return nil, err
		}
		node.Set("partition", New("Partition",
			Arg{"subpartition", false}, Arg{"expressions", members}))
	} else if p.dialect == "tsql" && p.atWords("WITH") {
		// T-SQL's OWN partition list -- `WITH (PARTITIONS(1, 2 TO 5, 84))` --
		// where a bare number picks one partition and `lo TO hi` picks a
		// range of them.
		partition, err := p.parseTSQLTruncatePartitions()
		if err != nil {
			return nil, err
		}
		if partition != nil {
			node.Set("partition", partition)
		}
	}
	switch {
	case p.atWords("RESTART", "IDENTITY"):
		p.advance()
		p.advance()
		node.Set("identity", "RESTART")
	case p.atWords("CONTINUE", "IDENTITY"):
		p.advance()
		p.advance()
		node.Set("identity", "CONTINUE")
	}
	switch {
	case p.atWords("CASCADE"):
		p.advance()
		node.Set("option", "CASCADE")
	case p.atWords("RESTRICT"):
		p.advance()
		node.Set("option", "RESTRICT")
	}
	if !p.atStatementEnd() {
		return nil, p.unsupported("TRUNCATE with more than this port reads")
	}
	return node, nil
}

// parseTSQLTruncatePartitions reads T-SQL's own `WITH (PARTITIONS(...))`, a
// partition list spelled as its own property rather than the generic
// `PARTITION(...)` other dialects use. A bare number names one partition;
// `lo TO hi` names a range of them. Returning (nil, nil) leaves the WITH for
// something else to read, the same as the generic case leaves a non-PARTITION
// word alone.
func (p *parser) parseTSQLTruncatePartitions() (*Expression, error) {
	if p.next() == nil || p.next().Type != TokL_PAREN {
		return nil, nil
	}
	mark := p.index
	p.advance() // WITH
	p.advance() // (
	if !p.atWords("PARTITIONS") || p.next() == nil || p.next().Type != TokL_PAREN {
		p.index = mark
		return nil, nil
	}
	p.advance() // PARTITIONS
	p.advance() // (
	var members []*Expression
	for {
		low, err := p.parseBitwise()
		if err != nil {
			return nil, err
		}
		if p.atWords("TO") {
			p.advance()
			high, err := p.parseBitwise()
			if err != nil {
				return nil, err
			}
			members = append(members, New("PartitionRange", Arg{"this", low}, Arg{"expression", high}))
		} else {
			members = append(members, low)
		}
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed PARTITIONS")
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed WITH")
	}
	// T-SQL's own builder never says SUBPARTITION, so the reference's tree
	// never carries the key at all -- unlike the generic PARTITION(...)
	// reader above, which always passes it (false, when the word written was
	// PARTITION rather than SUBPARTITION).
	return New("Partition", Arg{"expressions", members}), nil
}

// parseUse reads `USE [SCHEMA|CATALOG|...] <name>`. The kind is a WORD and
// lands on the node before the name, whatever order the two are read in.
func (p *parser) parseUse() (*Expression, error) {
	p.advance() // USE
	node := New("Use")
	for _, word := range []string{"SCHEMA", "CATALOG", "DATABASE", "WAREHOUSE", "ROLE"} {
		if c := p.curr(); c != nil && c.Type != TokIDENTIFIER && p.atWords(word) {
			p.advance()
			node.Set("kind", New("Var", Arg{"this", word}))
			break
		}
	}
	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	node.Set("this", table)
	if p.curr() != nil {
		return nil, p.unsupported("USE with more than this port reads")
	}
	return node, nil
}

// parseTransaction reads BEGIN, COMMIT and ROLLBACK, each of which may name
// the transaction it acts on -- and ROLLBACK may name a SAVEPOINT instead,
// which is a different argument because it is a different action.
func (p *parser) parseTransaction() (*Expression, error) {
	// The class comes from the TOKEN, not the word: Presto's "START" tokenizes
	// as BEGIN the same way T-SQL's own "BEGIN" does, and reads the same
	// Transaction either way -- the reference dispatches purely on token
	// type here, with COMMIT/ROLLBACK handled by an entirely separate
	// function, not by branching on which word this one was written with.
	tokenType := p.curr().Type
	verb := strings.ToUpper(p.curr().Text)
	// PostgreSQL reads a bare END as COMMIT. Everywhere else the word names
	// something or closes a block, which is why this is asked of the dialect
	// rather than assumed.
	if verb == "END" {
		verb = "COMMIT"
	}
	// A bare BEGIN, with nothing after the word, is the Command the reference
	// builds: the word, and an empty payload. A BEGIN that still has a body
	// opens a block, and that body stays refused. TRANSACTION (or TRAN) is
	// the transaction form and is read below.
	if verb == "BEGIN" && !p.tables.BareBeginIsATransaction {
		n := p.next()
		if n == nil {
			p.advance()
			return New("Command", Arg{"this", "BEGIN"}, Arg{"expression", ""}), nil
		}
		if !strings.EqualFold(n.Text, "TRANSACTION") && !strings.EqualFold(n.Text, "TRAN") {
			return nil, p.unsupported("BEGIN opening a block")
		}
	}
	p.advance()
	class := map[TokenType]string{
		TokBEGIN: "Transaction", TokCOMMIT: "Commit", TokROLLBACK: "Rollback", TokEND: "Commit",
	}[tokenType]
	node := New(class)

	if verb == "ROLLBACK" && p.atWords("TO") {
		p.advance()
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		node.Set("savepoint", name)
		if p.curr() != nil {
			return nil, p.unsupported(verb + " with more than this port reads")
		}
		return node, nil
	}
	// The word is optional and says nothing: `COMMIT` and `COMMIT TRANSACTION`
	// are the same node, and only T-SQL writes it back.
	// SQLite-style BEGIN names how the transaction takes its locks; the
	// reference keeps that word as written, in `this`.
	if class == "Transaction" && p.dialect != "tsql" && p.dialect != "fabric" &&
		(p.atWords("DEFERRED") || p.atWords("IMMEDIATE") || p.atWords("EXCLUSIVE")) {
		node.Set("this", p.curr().Text)
		p.advance()
	}
	// T-SQL takes WORK for the name of a transaction rather than for noise.
	if p.atWords("TRANSACTION") || p.atWords("TRAN") ||
		(p.atWords("WORK") && p.dialect != "tsql" && p.dialect != "fabric") {
		p.advance()
	}
	if p.atStatementEnd() {
		return node, nil
	}
	// `AND CHAIN` starts a new transaction where the old one ended, and
	// `AND NO CHAIN` says so explicitly. Only a COMMIT records it.
	if p.at(TokAND) {
		p.advance()
		chain := true
		if p.atWords("NO") {
			p.advance()
			chain = false
		}
		if !p.matchUnquotedWord("CHAIN") {
			return nil, p.unsupported("AND without CHAIN")
		}
		if verb == "COMMIT" {
			node.Set("chain", chain)
		}
		if p.curr() != nil {
			return nil, p.unsupported(verb + " with more than this port reads")
		}
		return node, nil
	}
	// Outside T-SQL what follows BEGIN is a comma-separated list of transaction
	// MODES -- `READ WRITE, ISOLATION LEVEL SERIALIZABLE` -- each a run of
	// words, and nothing names the transaction.
	if class == "Transaction" && p.dialect != "tsql" && p.dialect != "fabric" && p.curr() != nil {
		var modes []string
		for {
			var words []string
			for p.at(TokVAR) || p.at(TokNOT) {
				words = append(words, p.curr().Text)
				p.advance()
			}
			if len(words) > 0 {
				modes = append(modes, strings.Join(words, " "))
			}
			if !p.match(TokCOMMA) {
				break
			}
		}
		if len(modes) > 0 {
			node.Set("modes", modes)
		}
		if p.curr() != nil {
			return nil, p.unsupported(verb + " with more than this port reads")
		}
		return node, nil
	}
	if !p.atStatementEnd() {
		name, err := p.parsePrimary()
		if err != nil {
			return nil, err
		}
		if name.Class == "Column" {
			// A bare word here NAMES the transaction; the reference keeps the
			// identifier rather than a reference to a column.
			name = name.This()
		}
		node.Set("this", name)
	}
	// T-SQL's own BEGIN TRANSACTION may leave a MARK in the log, an optional
	// description the transaction is later found by.
	if verb == "BEGIN" && p.dialect == "tsql" && p.atWords("WITH", "MARK") {
		p.advance()
		p.advance()
		if s := p.curr(); s != nil && s.Type == TokSTRING {
			p.advance()
			node.Set("mark", New("Literal", Arg{"this", s.Text}, Arg{"is_string", true}))
		}
		if p.curr() != nil {
			return nil, p.unsupported(verb + " with more than this port reads")
		}
		return node, nil
	}
	// `WITH (DELAYED_DURABILITY = ON)` says the commit need not wait for the
	// log to reach disk. The reference keeps only whether it was on.
	if p.at(TokWITH) && verb == "COMMIT" {
		p.advance()
		if !p.match(TokL_PAREN) {
			return nil, p.unsupported("COMMIT WITH nothing in parentheses")
		}
		if !p.atWords("DELAYED_DURABILITY") {
			return nil, p.unsupported("COMMIT WITH something other than a durability")
		}
		p.advance()
		if !p.match(TokEQ) {
			return nil, p.unsupported("DELAYED_DURABILITY without a setting")
		}
		on := p.curr()
		if on == nil {
			return nil, p.unsupported("DELAYED_DURABILITY without a setting")
		}
		switch strings.ToUpper(on.Text) {
		case "ON":
			node.Set("durability", true)
		case "OFF":
			node.Set("durability", false)
		default:
			return nil, p.unsupported("DELAYED_DURABILITY = " + on.Text)
		}
		p.advance()
		if !p.match(TokR_PAREN) {
			return nil, p.unsupported("unclosed COMMIT WITH")
		}
	}
	if !p.atStatementEnd() {
		return nil, p.unsupported(verb + " with more than this port reads")
	}
	return node, nil
}

// parseGrant reads `GRANT <privileges> ON [<kind>] <name> TO <principals>
// [WITH GRANT OPTION]`, and the REVOKE that undoes it.
//
// A permission change is not a query and is not read-only, and it is one of
// the few statements whose whole point is what a caller is allowed to do
// next -- which is exactly what a guard is for.
func (p *parser) parseGrant() (*Expression, error) {
	start := *p.curr()
	class := "Grant"
	if p.at(TokREVOKE) {
		class = "Revoke"
	}
	p.advance()

	node := New(class)
	// `REVOKE GRANT OPTION FOR SELECT` takes away the right to pass the
	// privilege on rather than the privilege itself.
	grantOption := false
	if class == "Revoke" && p.atWords("GRANT", "OPTION", "FOR") {
		p.advance()
		p.advance()
		p.advance()
		grantOption = true
	}

	privileges, err := p.parsePrivileges()
	if err != nil {
		return nil, err
	}
	node.Set("privileges", privileges)

	if !p.atWords("ON") {
		return nil, p.unsupported(class + " without ON")
	}
	p.advance()
	// The kind is a WORD and is written only when it was: `ON TABLE t` and
	// `ON t` are different trees.
	for _, word := range []string{"TABLE", "VIEW", "FUNCTION", "SCHEMA", "DATABASE"} {
		if c := p.curr(); c != nil && c.Type != TokIDENTIFIER && p.atWords(word) {
			p.advance()
			node.Set("kind", word)
			break
		}
	}
	// `ON FUNCTION calculate_bonus(integer)` names a CALL, not a bare name,
	// and the reference reads the securable through its general table
	// parser -- which reads a call too -- rather than a name-only one.
	var securable *Expression
	if p.namesAFunctionCall() {
		fn, ferr := p.parseFunction()
		if ferr != nil {
			return nil, ferr
		}
		securable = New("Table", Arg{"this", fn})
	} else {
		securable, err = p.parseTableName()
		if err != nil {
			return nil, err
		}
	}
	node.Set("securable", securable)

	if class == "Grant" && !p.atWords("TO") {
		return nil, p.unsupported("GRANT without TO")
	}
	if class == "Revoke" && !p.atWords("FROM") && !p.at(TokFROM) {
		return nil, p.unsupported("REVOKE without FROM")
	}
	p.advance()

	var principals []*Expression
	for {
		principal := New("GrantPrincipal")
		// The word is a KIND only when a name follows it. `FROM user
		// RESTRICT` revokes from a principal CALLED user -- reading the word
		// as a kind took RESTRICT for the name and the restriction with it.
		kind := ""
		for _, word := range []string{"ROLE", "USER", "GROUP"} {
			c := p.curr()
			if c == nil || c.Type == TokIDENTIFIER || !p.atWords(word) {
				continue
			}
			if n := p.next(); n == nil || endsAPrincipal(n) {
				break
			}
			p.advance()
			kind = word
			break
		}
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		principal.Set("this", name)
		if kind == "" {
			principal.Set("kind", false)
		} else {
			principal.Set("kind", kind)
		}
		principals = append(principals, principal)
		if !p.match(TokCOMMA) {
			break
		}
	}
	node.Set("principals", principals)

	if class == "Grant" && p.atWords("WITH", "GRANT", "OPTION") {
		p.advance()
		p.advance()
		p.advance()
		grantOption = true
	}
	node.Set("grant_option", grantOption)
	switch {
	case p.atWords("RESTRICT"):
		p.advance()
		node.Set("cascade", "RESTRICT")
	case p.atWords("CASCADE"):
		p.advance()
		node.Set("cascade", "CASCADE")
	}
	if p.curr() != nil {
		// `GRANT ... AS role` says who is doing the granting, and the
		// reference gives up on it and keeps the raw text.
		return p.parseAsCommand(start), nil
	}
	return node, nil
}

// parsePrivileges reads the comma-separated rights a GRANT hands over. Each is
// a WORD, and some are two: `ALL PRIVILEGES` is one privilege, not two.
func (p *parser) parsePrivileges() ([]*Expression, error) {
	var out []*Expression
	for {
		c := p.curr()
		if c == nil {
			return nil, p.unsupported("a privilege with no name")
		}
		name := strings.ToUpper(c.Text)
		p.advance()
		if name == "ALL" && p.atWords("PRIVILEGES") {
			p.advance()
			name = "ALL PRIVILEGES"
		}
		priv := New("GrantPrivilege", Arg{"this", New("Var", Arg{"this", name})})
		// `SELECT(a, b)` names the columns the privilege covers. The reference
		// reads them as columns, including an outer-join mark where the
		// dialect records one.
		if p.at(TokL_PAREN) {
			cols, err := p.parsePrivilegeColumns()
			if err != nil {
				return nil, err
			}
			priv.Set("expressions", cols)
		}
		out = append(out, priv)
		if !p.match(TokCOMMA) {
			return out, nil
		}
	}
}

// parsePrivilegeColumns reads `(a, b)` on a privilege. Each name is a column,
// and a dialect that records an outer-join mark on a column records it here.
func (p *parser) parsePrivilegeColumns() ([]*Expression, error) {
	return p.parseWrappedCSV(func() (*Expression, error) {
		col, err := p.parseColumn()
		if err != nil {
			return nil, err
		}
		if p.tables.SupportsColumnJoinMarks && col != nil && col.Class == "Column" {
			col.Set("join_mark", p.match(TokJOIN_MARKER))
		}
		return col, nil
	})
}

// endsAPrincipal reports whether a token closes the list of principals rather
// than naming one. The words that may follow the list are few, and they are
// what tells `FROM user RESTRICT` from `FROM ROLE public`.
func endsAPrincipal(t *Token) bool {
	if t == nil {
		return true
	}
	switch strings.ToUpper(t.Text) {
	case "RESTRICT", "CASCADE", "WITH", "AS":
		return true
	}
	return t.Type == TokCOMMA || t.Type == TokSEMICOLON
}

// parseComment reads `COMMENT ON <kind> <name> IS '<text>'`.
//
// The name is a COLUMN where the kind says so and a table-shaped name
// otherwise -- the same words, two nodes, and the kind is what decides.
func (p *parser) parseComment() (*Expression, error) {
	p.advance() // COMMENT
	if !p.atWords("ON") {
		return nil, p.unsupported("COMMENT without ON")
	}
	p.advance()
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("COMMENT without a kind")
	}
	// A MATERIALIZED view is the same kind said twice: the word is a flag on
	// the node and the kind stays VIEW.
	materialized := false
	if strings.EqualFold(c.Text, "MATERIALIZED") {
		p.advance()
		materialized = true
		c = p.curr()
		if c == nil {
			return nil, p.unsupported("COMMENT ON MATERIALIZED without a kind")
		}
	}
	kind := strings.ToUpper(c.Text)
	switch kind {
	case "TABLE", "VIEW", "COLUMN", "TYPE", "SEQUENCE", "SCHEMA", "DATABASE", "INDEX",
		"PROCEDURE", "FUNCTION":
	default:
		return nil, p.unsupported("COMMENT ON " + kind)
	}
	p.advance()

	var this *Expression
	var err error
	if kind == "COLUMN" {
		this, err = p.parseColumn()
	} else {
		this, err = p.parseTableName()
	}
	if err != nil {
		return nil, err
	}
	// A PROCEDURE or FUNCTION is named with its SIGNATURE, because a name
	// alone need not say which of them is meant.
	if p.at(TokL_PAREN) {
		params, err := p.parseFunctionParams()
		if err != nil {
			return nil, err
		}
		udf := New("UserDefinedFunction", Arg{"this", this})
		if len(params) > 0 {
			udf.Set("expressions", params)
		}
		udf.Set("wrapped", true)
		this = udf
	}
	if !p.atWords("IS") {
		return nil, p.unsupported("COMMENT without IS")
	}
	p.advance()
	// The comment is a string, in any of the spellings the tokenizer tells
	// apart: a plain one, T-SQL's N'...', PostgreSQL's $$...$$. `IS NULL`
	// removes the comment instead, which the reference does not read either.
	text := p.curr()
	var comment *Expression
	switch {
	case text == nil:
		return nil, p.unsupported("COMMENT without a string")
	case text.Type == TokSTRING:
		comment = New("Literal", Arg{"this", text.Text}, Arg{"is_string", true})
	case text.Type == TokNATIONAL_STRING:
		comment = New("National", Arg{"this", text.Text})
	case text.Type == TokRAW_STRING, text.Type == TokHEREDOC_STRING:
		comment = New("RawString", Arg{"this", text.Text})
	default:
		return nil, p.unsupported("COMMENT without a string")
	}
	p.advance()
	if p.curr() != nil {
		return nil, p.unsupported("COMMENT with more than this port reads")
	}
	return New("Comment",
		Arg{"this", this},
		Arg{"kind", kind},
		Arg{"expression", comment},
		Arg{"exists", false},
		Arg{"materialized", materialized},
	), nil
}

// parseSet reads `SET [<scope>] <name> = <value>[, ...]`.
//
// The `=` is optional -- T-SQL writes `SET XACT_ABORT ON` -- and the reference
// records an equality either way, so the sign is a spelling rather than part
// of the tree.
func (p *parser) parseSet() (*Expression, error) {
	if p.dialect == "tsql" && p.next() != nil && p.next().Type == TokPARAMETER &&
		p.index+4 < len(p.tokens) && p.tokens[p.index+3].Type == TokEQ && p.tokenIsWordAt(p.index+4, "CURSOR") {
		return p.parseTSQLSetCursor()
	}
	p.advance() // SET
	var items []*Expression
	for {
		item, err := p.parseSetStatementItem()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.atStatementEnd() {
		return nil, p.unsupported("SET with more than this port reads")
	}
	return New("Set", Arg{"expressions", items},
		Arg{"unset", false}, Arg{"tag", false}), nil
}

// parseMySQLUnquotedField is the reference's own `_parse_unquoted_field`: a
// quoted string is read as itself, and anything else -- a bare word, or a
// keyword like DEFAULT -- is read as a Var of its own text instead.
func (p *parser) parseMySQLUnquotedField() (*Expression, error) {
	if lit := p.tryParseStringLiteral(); lit != nil {
		return lit, nil
	}
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("SET without a value")
	}
	p.advance()
	return New("Var", Arg{"this", c.Text}), nil
}

// transactionCharacteristicPhrases is the reference's own
// TRANSACTION_CHARACTERISTICS: a fixed reference-level constant, so it is
// written out once here rather than generated -- longest phrase in each
// branch checked first, as every such table in this port is.
var transactionCharacteristicPhrases = [][]string{
	{"ISOLATION", "LEVEL", "REPEATABLE", "READ"},
	{"ISOLATION", "LEVEL", "READ", "COMMITTED"},
	{"ISOLATION", "LEVEL", "READ", "UNCOMITTED"}, //nolint:misspell // the reference's own spelling
	{"ISOLATION", "LEVEL", "SERIALIZABLE"},
	{"READ", "WRITE"},
	{"READ", "ONLY"},
}

// parseTransactionCharacteristics is the reference's own
// `_parse_set_transaction`, minus the leading (optional) TRANSACTION word
// and the `global_`/`kind` wrapping its caller supplies: a CSV of matched
// phrases, each one Var of its own whole matched text.
func (p *parser) parseTransactionCharacteristics() []*Expression {
	var out []*Expression
	for {
		var matched []string
		for _, phrase := range transactionCharacteristicPhrases {
			if p.atWords(phrase...) && len(phrase) > len(matched) {
				matched = phrase
			}
		}
		if matched == nil {
			break
		}
		for range matched {
			p.advance()
		}
		out = append(out, New("Var", Arg{"this", strings.Join(matched, " ")}))
		if !p.match(TokCOMMA) {
			break
		}
	}
	return out
}

// parseSetStatementItem reads one setting, with the scope word that may come
// in front of it.
func (p *parser) parseSetStatementItem() (*Expression, error) {
	// `SET [GLOBAL|SESSION] TRANSACTION ...` is the reference's own base
	// `_parse_set_transaction`, universal rather than a MySQL-only shape,
	// even though MySQL's corpus is the first to exercise it here.
	if p.atWords("TRANSACTION") {
		p.advance()
		chars := p.parseTransactionCharacteristics()
		return New("SetItem",
			Arg{"expressions", chars}, Arg{"kind", "TRANSACTION"}, Arg{"global_", false}), nil
	}
	// MySQL's own `SET CHARACTER SET`/`SET CHARSET`/`SET NAMES` build a
	// wholly different SetItem shape -- `this` holds the charset directly,
	// no `EQ` wrapping a name -- not the scope-word-then-assignment form
	// everything else here reads.
	if p.dialect == "mysql" {
		switch {
		case p.atWords("CHARACTER", "SET"):
			p.advance()
			p.advance()
			this, err := p.parseMySQLUnquotedField()
			if err != nil {
				return nil, err
			}
			return New("SetItem", Arg{"this", this}, Arg{"kind", "CHARACTER SET"}), nil
		case p.atWords("CHARSET"):
			p.advance()
			this, err := p.parseMySQLUnquotedField()
			if err != nil {
				return nil, err
			}
			return New("SetItem", Arg{"this", this}, Arg{"kind", "CHARACTER SET"}), nil
		case p.atWords("NAMES"):
			p.advance()
			this, err := p.parseMySQLUnquotedField()
			if err != nil {
				return nil, err
			}
			var collate *Expression
			if p.atWords("COLLATE") {
				p.advance()
				c, err := p.parseMySQLUnquotedField()
				if err != nil {
					return nil, err
				}
				collate = c
			}
			return New("SetItem",
				Arg{"this", this}, Arg{"collate", collate}, Arg{"kind", "NAMES"}), nil
		}
	}
	kind := ""
	scopeWords := map[string]string{
		"GLOBAL": "GLOBAL", "SESSION": "SESSION", "LOCAL": "LOCAL",
		"VARIABLE": "VARIABLE", "VAR": "VARIABLE",
	}
	// PERSIST/PERSIST_ONLY are MySQL's own SET_PARSERS entries, not a fact
	// the reference's base class carries for every dialect -- gated here
	// rather than added to the shared map above.
	if p.dialect == "mysql" {
		scopeWords["PERSIST"] = "PERSIST"
		scopeWords["PERSIST_ONLY"] = "PERSIST_ONLY"
	}
	for word, records := range scopeWords {
		c := p.curr()
		if c == nil || c.Type == TokIDENTIFIER || !p.atWords(word) {
			continue
		}
		// The word is a SCOPE only when a name follows it; `SET local = 1`
		// sets a setting CALLED local.
		if n := p.next(); n == nil || n.Type == TokEQ || strings.EqualFold(n.Text, "TO") {
			break
		}
		p.advance()
		kind = records
		break
	}

	// `SET GLOBAL TRANSACTION ...`/`SET SESSION TRANSACTION ...`: the scope
	// just read belongs to the TRANSACTION statement, not to a name that
	// follows it -- the reference's own `_parse_set_item_assignment` checks
	// for this before ever trying to read a name.
	if (kind == "GLOBAL" || kind == "SESSION") && p.atWords("TRANSACTION") {
		p.advance()
		chars := p.parseTransactionCharacteristics()
		return New("SetItem",
			Arg{"expressions", chars}, Arg{"kind", "TRANSACTION"},
			Arg{"global_", kind == "GLOBAL"}), nil
	}

	var name *Expression
	var err error
	switch {
	case p.at(TokL_PAREN):
		// `SET VARIABLE (v1, v2) = (SELECT 1, 2)` sets several at once from
		// one query, and the names are a Tuple.
		members, err := p.parseParenthesisedList()
		if err != nil {
			return nil, err
		}
		name = New("Tuple", Arg{"expressions", members})
	case p.at(TokPARAMETER):
		// The marker is the dialect's -- `@x` in T-SQL, `$x` in PostgreSQL --
		// and which node it builds is the dialect's too, so the ordinary
		// reader is asked rather than a rule of this statement's own.
		name, err = p.parsePrimary()
		if err != nil {
			return nil, err
		}
	default:
		// A CALL may stand here as well as a name: DuckDB reads `SET @x = 1`
		// as `SET ABS(x) = 1`, and a reader that only took names could not
		// read back what the port itself wrote.
		name, err = p.parsePrimary()
		if err != nil {
			return nil, err
		}
	}

	if name.Class == "Parameter" {
		assignment, err := p.parseCompoundAssignmentValue(name)
		if err != nil || assignment != nil {
			return New("SetItem", Arg{"this", assignment}), err
		}
	}

	// `TO` and `=` are the same thing, and a setting may be written with
	// neither: `SET XACT_ABORT ON`.
	if !p.at(TokEQ) && !p.atWords("TO") && (p.dialect != "mysql" || !p.at(TokCOLON_EQ)) {
		// The sign-less form is T-SQL's alone; elsewhere the reference gives
		// up on it and keeps the raw text. Reading it everywhere let the port
		// read `SET@0B` as a setting and write back SQL it could not read --
		// the generator fuzzer found 111 of those in one run.
		if !p.tables.SetWithoutASign || p.curr() == nil {
			return nil, p.unsupported("SET without a value")
		}
	} else {
		p.advance()
	}
	value, err := p.parseSetValue()
	if err != nil {
		return nil, err
	}

	item := New("SetItem",
		Arg{"this", New("EQ", Arg{"this", name}, Arg{"expression", value})})
	if kind != "" {
		item.Set("kind", kind)
	}
	return item, nil
}

// parseSetValue reads what a setting is set TO. A bare word is a Var rather
// than a column: nothing here refers to anything.
func (p *parser) parseSetValue() (*Expression, error) {
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("SET without a value")
	}
	// A WORD standing alone here is a Var whatever the tokenizer called it:
	// `SET XACT_ABORT ON` sets a setting to the word ON, and ON is a keyword
	// that no expression rule would accept in this position.
	// In a T-SQL batch the next statement may follow with no semicolon.
	if n := p.next(); (n == nil || n.Type == TokCOMMA || n.Type == TokSEMICOLON || p.nextBeginsStatement()) &&
		isBareWord(c.Text) && c.Type != TokIDENTIFIER && !stringTokens[c.Type] {
		p.advance()
		return New("Var", Arg{"this", c.Text}), nil
	}
	return p.parseExpression()
}

// stringTokens are the tokens whose text is a string's contents, without the
// quotes round it: `N'on'` is the string on, never the word ON.
var stringTokens = map[TokenType]bool{
	TokSTRING: true, TokNATIONAL_STRING: true, TokUNICODE_STRING: true, TokRAW_STRING: true,
	TokHEREDOC_STRING: true, TokBIT_STRING: true, TokBYTE_STRING: true, TokHEX_STRING: true,
}

// isBareWord reports whether a token's text is a word rather than punctuation
// or a number -- which is what makes it a name for something. A NUMBER passes
// the character test and is not a word: `SET x = 1` sets a value, not a name.
func isBareWord(text string) bool {
	if text == "" {
		return false
	}
	for i, r := range text {
		if !isIdentifierChar(r) {
			return false
		}
		if i == 0 && unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// parsePragma reads `PRAGMA <whatever>`.
//
// What follows the word is an ordinary EXPRESSION -- a name, a qualified call,
// or an equality -- and the reference keeps it as one rather than giving the
// statement a grammar of its own.
func (p *parser) parsePragma() (*Expression, error) {
	p.advance() // PRAGMA
	this, err := p.parseExpression()
	if err != nil {
		return nil, err
	}
	if p.curr() != nil {
		return nil, p.unsupported("PRAGMA with more than this port reads")
	}
	return New("Pragma", Arg{"this", this}), nil
}

// parseOnConflict reads what an INSERT does when a row is already there:
// `ON CONFLICT (keys) [WHERE ...] DO NOTHING`, or DO UPDATE with the
// assignments that follow.
//
// The keys are ORDERED members, the same shape an index keeps its columns in
// -- the conflict is decided by an index, and this names which one.
func (p *parser) parseOnConflict() (*Expression, error) {
	if p.atWords("ON", "DUPLICATE", "KEY") {
		return p.parseOnDuplicateKey()
	}
	p.advance() // ON
	p.advance() // CONFLICT

	node := New("OnConflict", Arg{"duplicate", false})
	var keys []*Expression
	var constraint, indexPredicate *Expression
	switch {
	case p.atWords("ON", "CONSTRAINT"):
		p.advance()
		p.advance()
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		constraint = name
	case p.at(TokL_PAREN):
		members, err := p.parseParenthesisedList()
		if err != nil {
			return nil, err
		}
		for _, member := range members {
			keys = append(keys, New("Ordered",
				Arg{"this", member},
				Arg{"nulls_first", p.nullsFirst(false)}))
		}
		if p.at(TokWHERE) {
			p.advance()
			cond, err := p.parseDisjunction()
			if err != nil {
				return nil, err
			}
			indexPredicate = New("Where", Arg{"this", cond})
		}
	}

	var assignments []*Expression
	var where *Expression
	action := ""
	switch {
	case p.atWords("DO", "NOTHING"):
		p.advance()
		p.advance()
		action = "DO NOTHING"
	case p.atWords("DO", "UPDATE"):
		p.advance()
		p.advance()
		action = "DO UPDATE"
		if !p.match(TokSET) {
			return nil, p.unsupported("DO UPDATE without SET")
		}
		items, err := p.parseAssignments()
		if err != nil {
			return nil, err
		}
		assignments = items
		if p.at(TokWHERE) {
			p.advance()
			cond, err := p.parseDisjunction()
			if err != nil {
				return nil, err
			}
			where = New("Where", Arg{"this", cond})
		}
	default:
		return nil, p.unsupported("ON CONFLICT without DO")
	}

	// Set in the reference's order, which is not the order they are written.
	if len(assignments) > 0 {
		node.Set("expressions", assignments)
	}
	node.Set("action", New("Var", Arg{"this", action}))
	if len(keys) > 0 {
		node.Set("conflict_keys", keys)
	}
	if indexPredicate != nil {
		node.Set("index_predicate", indexPredicate)
	}
	if where != nil {
		node.Set("where", where)
	}
	if constraint != nil {
		node.Set("constraint", constraint)
	}
	return node, nil
}

// parseAlterSet reads `ALTER TABLE t SET <what>`, where what is set may be a
// WORD, a tablespace, an access method, or a parenthesised list of settings.
//
// Each lands in an argument of its own rather than a shared one, because they
// are different things rather than different spellings.
func (p *parser) parseAlterSet() (*Expression, error) {
	node := New("AlterSet")
	switch {
	case p.atWords("WITHOUT", "OIDS"), p.atWords("WITHOUT", "CLUSTER"):
		word := strings.ToUpper(p.curr().Text) + " " + strings.ToUpper(p.next().Text)
		p.advance()
		p.advance()
		node.Set("option", New("Var", Arg{"this", word}))
	case p.atWords("LOGGED"), p.atWords("UNLOGGED"):
		word := strings.ToUpper(p.curr().Text)
		p.advance()
		node.Set("option", New("Var", Arg{"this", word}))
	case p.atWords("TABLESPACE"):
		p.advance()
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		node.Set("tablespace", name)
	case p.atWords("ACCESS", "METHOD"):
		p.advance()
		p.advance()
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		node.Set("access_method", name)
	case p.at(TokL_PAREN) && p.tables.AlterSetIsWrapped:
		// The parentheses are the SYNTAX's here, not a list's: what is inside
		// them is read as table PROPERTIES, each with a class of its own,
		// rather than as a list of equalities.
		p.advance()
		items, err := p.parseAlterSetProperties()
		if err != nil {
			return nil, err
		}
		if !p.match(TokR_PAREN) {
			return nil, p.unsupported("unclosed ALTER TABLE SET")
		}
		node.Set("expressions", items)
	case p.at(TokL_PAREN):
		// T-SQL reads the same words as table PROPERTIES, each with a class
		// of its own, rather than as equalities.
		if !p.tables.AlterSetListIsSettings {
			return nil, p.unsupported("an ALTER TABLE SET of properties")
		}
		settings, err := p.parseParenthesisedList()
		if err != nil {
			return nil, err
		}
		for _, setting := range settings {
			if setting.Class != "EQ" {
				return nil, p.unsupported("an ALTER SET item that is not a setting")
			}
		}
		node.Set("expressions", settings)
	case p.dialect == "redshift" && p.atWords("TABLE", "PROPERTIES"):
		p.advance()
		p.advance()
		settings, err := p.parseWrappedCSV(p.parseAssignment)
		if err != nil {
			return nil, err
		}
		node.Set("expressions", settings)
	case p.dialect == "redshift" && p.atWords("LOCATION"):
		p.advance()
		field, err := p.parseAlterSetField()
		if err != nil {
			return nil, err
		}
		node.Set("location", field)
	case p.dialect == "redshift" && (p.atWords("FILE", "FORMAT") || p.atWords("FILEFORMAT")):
		if p.atWords("FILE", "FORMAT") {
			p.advance()
		}
		p.advance()
		field, err := p.parseAlterSetField()
		if err != nil {
			return nil, err
		}
		node.Set("file_format", []*Expression{field})
	default:
		return nil, p.unsupported("an ALTER TABLE SET this port does not read")
	}
	return node, nil
}

// parseAlterSetField reads what `_parse_field` reads for the redshift SET
// clauses: a string, or a bare name.
func (p *parser) parseAlterSetField() (*Expression, error) {
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("ALTER TABLE SET without a value")
	}
	if c.Type == TokSTRING {
		p.advance()
		return New("Literal", Arg{"this", c.Text}, Arg{"is_string", true}), nil
	}
	if c.Type == TokVAR || c.Type == TokIDENTIFIER {
		return p.parseIdentifier()
	}
	return nil, p.unsupported("an ALTER TABLE SET value this port does not read")
}

// parseAlterSetProperties reads what a wrapped ALTER TABLE SET holds. A name
// the reference has a property for becomes one, gathered under a Properties of
// its own; anything else is the equality it was written as.
func (p *parser) parseAlterSetProperties() ([]*Expression, error) {
	if p.atWords("FILESTREAM_ON") {
		setting, err := p.parseAssignment()
		if err != nil {
			return nil, err
		}
		return []*Expression{setting}, nil
	}
	if prop, own, err := p.parseBespokeProperty(false); err != nil {
		return nil, err
	} else if own {
		return []*Expression{New("Properties", Arg{"expressions", []*Expression{prop}})}, nil
	}
	// Any other name is a plain key = value property, gathered the same way.
	setting, err := p.parseKeyValueProperty()
	if err != nil {
		return nil, err
	}
	return []*Expression{New("Properties", Arg{"expressions", []*Expression{setting}})}, nil
}

// parseColumnType reads the type of a COLUMN, where a fixed-size array is a
// type in every dialect. Outside a column only the dialects that have them
// read `INT[3]` that way, which is why the position is recorded rather than
// asked of the type alone.
// signedToUnsignedTypeKind is the reference's own
// `SIGNED_TO_UNSIGNED_TYPE_TOKEN`: a fixed reference-level constant, so it is
// written out once here rather than generated.
var signedToUnsignedTypeKind = map[DataTypeKind]DataTypeKind{
	"BIGINT": "UBIGINT", "INT": "UINT", "MEDIUMINT": "UMEDIUMINT",
	"SMALLINT": "USMALLINT", "TINYINT": "UTINYINT",
	"DECIMAL": "UDECIMAL", "DOUBLE": "UDOUBLE",
}

func (p *parser) parseColumnType() (*Expression, error) {
	was := p.inColumnType
	p.inColumnType = true
	kind, err := p.parseDataType()
	p.inColumnType = was
	if err != nil || kind == nil {
		return kind, err
	}
	if p.atWords("UNSIGNED") {
		signed, _ := kind.Args["this"].(DataTypeKind)
		unsigned, ok := signedToUnsignedTypeKind[signed]
		if !ok {
			return nil, p.unsupported("UNSIGNED after a type this port cannot make unsigned")
		}
		p.advance()
		kind.Set("this", unsigned)
	}
	return kind, nil
}

// parseAttachDetach reads ATTACH and DETACH, which open a database file for
// the session to name and close it again.
//
// The two share a grammar and differ only in which way round the existence
// test reads -- ATTACH takes IF NOT EXISTS and DETACH takes IF EXISTS -- so
// the reference parses them with one function, and so does this.
//
// The word DATABASE is optional and is NOT kept: `ATTACH DATABASE 'f'` and
// `ATTACH 'f'` make the same tree. DETACH puts it back when writing, but only
// where IF EXISTS is written too, because DuckDB requires it there and
// nowhere else -- so the word is the GENERATOR's, recovered from `exists`,
// rather than anything the parser saw.
//
// Only DuckDB has these statements. The port needs no flag to say so: ATTACH
// is a keyword in DuckDB's table alone, and elsewhere the word tokenizes as
// an ordinary name and never reaches here.
func (p *parser) parseAttachDetach() (*Expression, error) {
	isAttach := p.at(TokATTACH)
	p.advance()
	if p.at(TokDATABASE) {
		p.advance()
	}

	exists := false
	switch {
	case isAttach && p.atWords("IF", "NOT", "EXISTS"):
		p.advance()
		p.advance()
		p.advance()
		exists = true
	case !isAttach && p.atWords("IF", "EXISTS"):
		p.advance()
		p.advance()
		exists = true
	}

	this, err := p.parseAttachTarget()
	if err != nil {
		return nil, err
	}
	// The alias is EXPLICIT: `ATTACH 'f' db_alias` is not a name for the
	// database, it is a syntax error, and the reference refuses it too.
	if p.at(TokALIAS) {
		p.advance()
		alias, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		this = New("Alias", Arg{"this", this}, Arg{"alias", alias})
	}

	class := "Detach"
	if isAttach {
		class = "Attach"
	}
	node := New(class, Arg{"this", this}, Arg{"exists", exists})

	if p.at(TokL_PAREN) {
		options, err := p.parseAttachOptions()
		if err != nil {
			return nil, err
		}
		node.Set("expressions", options)
	}
	if p.curr() != nil {
		return nil, p.unsupported(class + " with more than this port reads")
	}
	return node, nil
}

// parseAttachTarget reads WHICH database is being attached or detached: a
// string naming a file, or a bare word naming one already known.
//
// A QUOTED name is refused. The reference reads it as a bare word and throws
// the quotes away, so `DETACH "My DB"` is written back as `DETACH My DB` --
// a different name, and one the reference itself can no longer read. See
// docs/upstream-issues.md.
func (p *parser) parseAttachTarget() (*Expression, error) {
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("ATTACH without a database")
	}
	switch {
	case c.Type == TokIDENTIFIER:
		return nil, p.unsupported("a quoted database name in ATTACH")
	case c.Type == TokSTRING:
		p.advance()
		return New("Literal", Arg{"this", c.Text}, Arg{"is_string", true}), nil
	case c.Type == TokNUMBER:
		p.advance()
		return New("Literal", Arg{"this", c.Text}, Arg{"is_string", false}), nil
	case isBareWord(c.Text):
		p.advance()
		return New("Var", Arg{"this", c.Text}), nil
	}
	return nil, p.unsupported("a database name in ATTACH")
}

// parseAttachOptions reads the parenthesised settings an ATTACH may carry --
// `(READ_ONLY, TYPE sqlite, SCHEMA 'public')`.
//
// Each is a bare word naming the setting and, optionally, one value: a
// boolean, a number, a string, or a name. There is no `=` and no comma
// between the two halves, so the VALUE is recognised by there being another
// token before the comma or the closing paren rather than by any marker.
func (p *parser) parseAttachOptions() ([]*Expression, error) {
	p.advance() // (
	var options []*Expression
	for {
		c := p.curr()
		if c == nil {
			return nil, p.unsupported("unclosed ATTACH option list")
		}
		// As above: the reference takes this name unquoted whatever it was
		// written as, and `("Q" 1)` comes back as `(Q 1)`.
		if c.Type == TokIDENTIFIER {
			return nil, p.unsupported("a quoted ATTACH option name")
		}
		if !isBareWord(c.Text) {
			return nil, p.unsupported("an ATTACH option that is not a setting")
		}
		p.advance()
		option := New("AttachOption", Arg{"this", New("Var", Arg{"this", c.Text})})
		if n := p.curr(); n != nil && n.Type != TokCOMMA && n.Type != TokR_PAREN {
			value, err := p.parseAttachOptionValue()
			if err != nil {
				return nil, err
			}
			option.Set("expression", value)
		}
		options = append(options, option)
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed ATTACH option list")
	}
	return options, nil
}

// parseAttachOptionValue reads what one ATTACH setting is set TO.
//
// A quoted name keeps its quotes HERE, alone among the four positions in
// these statements that take a name: this is the only one the reference reads
// as a field rather than as a bare word.
func (p *parser) parseAttachOptionValue() (*Expression, error) {
	c := p.curr()
	switch c.Type {
	case TokSTRING:
		p.advance()
		return New("Literal", Arg{"this", c.Text}, Arg{"is_string", true}), nil
	case TokNUMBER:
		p.advance()
		return New("Literal", Arg{"this", c.Text}, Arg{"is_string", false}), nil
	case TokTRUE, TokFALSE:
		p.advance()
		return New("Boolean", Arg{"this", c.Type == TokTRUE}), nil
	}
	return p.parseIdentifier()
}

// parseInstall reads DuckDB's `[FORCE] INSTALL <extension> [FROM <source>]`,
// which loads an extension into the engine.
//
// FORCE is a statement of its own in the reference's grammar and only two
// words may follow it: INSTALL, which is this, and anything else -- CHECKPOINT
// included -- which the reference's own _parse_force gives up on and keeps as
// raw text, matched here with parseAsCommand.
func (p *parser) parseInstall() (*Expression, error) {
	force := p.at(TokFORCE)
	if force {
		start := *p.curr()
		p.advance()
		if !p.at(TokINSTALL) {
			return p.parseAsCommand(start), nil
		}
	}
	p.advance() // INSTALL

	this, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	node := New("Install", Arg{"this", this})
	if p.match(TokFROM) {
		// A single word or a string: the repository to take it from, which
		// is a name like `community` or a URL. A dotted name is not read
		// here, by the reference either.
		c := p.curr()
		switch {
		case c == nil:
			return nil, p.unsupported("INSTALL FROM without a source")
		case c.Type == TokSTRING:
			p.advance()
			node.Set("from_", New("Literal", Arg{"this", c.Text}, Arg{"is_string", true}))
		case c.Type != TokIDENTIFIER && isBareWord(c.Text):
			p.advance()
			node.Set("from_", New("Var", Arg{"this", c.Text}))
		default:
			return nil, p.unsupported("an INSTALL source this port does not read")
		}
	}
	node.Set("force", force)
	if p.curr() != nil {
		return nil, p.unsupported("INSTALL with more than this port reads")
	}
	return node, nil
}

// parseCommand reads a statement the TOKENIZER decided was opaque.
//
// A handful of keywords -- EXPLAIN, CALL, VACUUM, OPTIMIZE, PREPARE, SHOW,
// FETCH, RENAME, and each dialect's own additions -- put the tokenizer into a
// mode where the rest of the line is taken verbatim as one string, and no
// grammar is applied to it at all. The tree is the keyword and that string.
//
// The port makes this node where the TOKENIZER gave up, and nowhere else. The
// reference has a second Command it reaches from inside two dozen parsers --
// `_parse_as_command`, "I got part-way through a CREATE and could not go on"
// -- and reproducing that would mean giving up in exactly the same places the
// reference gives up. The port gives up in different places, so a Command
// built that way would be a Command the reference did not build. Those are
// refused instead.
//
// A Command is not an understood statement. It parses, and nothing can be
// asked of it: which tables it touches, whether it writes, whether the payload
// is even SQL. IsWrite says true for that reason -- not because EXPLAIN
// changes anything, but because nothing here can show that it does not.
// parseAsCommand is the reference's `_parse_as_command`: keep the keyword
// and the rest of the statement as text. Only used where the reference
// itself emits a Command -- a Command built from a different give-up is a
// different tree.
func (p *parser) parseAsCommand(start Token) *Expression {
	// The reference reads a statement at a time, cut at each semicolon, so
	// the text stops there; what follows is another statement, which the
	// caller refuses.
	end := start.End
	if p.index > 0 && p.index <= len(p.tokens) {
		end = p.tokens[p.index-1].End
	}
	for p.curr() != nil && !p.at(TokSEMICOLON) {
		end = p.curr().End
		p.advance()
	}
	text := sliceRunes(p.sql, start.Start, end+1)
	size := len(start.Text)
	if size > len(text) {
		size = len(text)
	}
	return New("Command", Arg{"this", text[:size]}, Arg{"expression", text[size:]})
}

func sliceRunes(s string, start, end int) string {
	runes := []rune(s)
	if start < 0 {
		start = 0
	}
	if end > len(runes) {
		end = len(runes)
	}
	if start >= end {
		return ""
	}
	return string(runes[start:end])
}

func (p *parser) parseCommand() (*Expression, error) {
	c := p.curr()
	p.advance()
	// The keyword upper-cased, as a plain string rather than a node: this is
	// the one class whose `this` is not an expression.
	node := New("Command", Arg{"this", strings.ToUpper(c.Text)})
	// The payload, where the tokenizer found one. It took everything up to
	// the end of the statement, so the only thing that can follow is the
	// semicolon that ended it -- which is parseOne's to deal with, and is
	// how `EXPLAIN; SELECT 1` is reported as two statements rather than one.
	if s := p.curr(); s != nil && s.Type == TokSTRING {
		p.advance()
		node.Set("expression", New("Literal", Arg{"this", s.Text}, Arg{"is_string", true}))
	}
	return node, nil
}

// atCommand reports whether the current token opens one of those statements.
//
// The set is the TOKENIZER's, per dialect, and it is asked here rather than
// inferred from the token stream: DuckDB takes SHOW out of it because it
// reads SHOW as a statement of its own, and T-SQL puts END in and takes
// EXECUTE out.
func (p *parser) atCommand() bool {
	c := p.curr()
	if c == nil {
		return false
	}
	_, ok := p.cfg.Commands[c.Type]
	return ok
}

// parseCache reads `CACHE [LAZY] [TABLE] <table> [OPTIONS(k = v)] [AS <query>]`,
// which holds a table in memory for the queries that follow.
//
// The word TABLE is optional on the way in and always written on the way out,
// so `CACHE x` and `CACHE TABLE x` are one statement spelled two ways.
func (p *parser) parseCache() (*Expression, error) {
	p.advance() // CACHE
	lazy := false
	if p.atWords("LAZY") {
		p.advance()
		lazy = true
	}
	if p.at(TokTABLE) {
		p.advance()
	}
	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	node := New("Cache", Arg{"this", table}, Arg{"lazy", lazy})

	if p.atWords("OPTIONS") {
		options, err := p.parseCacheOptions()
		if err != nil {
			return nil, err
		}
		node.Set("options", options)
	}
	if p.match(TokALIAS) {
		// The reference DROPS a dangling AS and writes the statement without
		// it. Refusing beats writing back something shorter than what came
		// in, as with `INSTALL x FROM`.
		if p.curr() == nil {
			return nil, p.unsupported("CACHE with an AS and no query")
		}
		body, err := p.parseCreateBody()
		if err != nil {
			return nil, err
		}
		node.Set("expression", body)
	}
	if p.curr() != nil {
		return nil, p.unsupported("CACHE with more than this port reads")
	}
	return node, nil
}

// parseCacheOptions reads the ONE setting a CACHE may carry.
//
// One, not a list: the reference reads a single `'key' = 'value'` and refuses
// a second pair, and both halves have to be strings. It keeps them as two
// members of a list rather than as an equality, so the `=` is the writer's.
//
// A missing value is refused. The reference reads `OPTIONS('k')` and writes
// `OPTIONS('k' = )`, which is not SQL and which it cannot read back.
func (p *parser) parseCacheOptions() ([]*Expression, error) {
	p.advance() // OPTIONS
	if !p.match(TokL_PAREN) {
		return nil, p.unsupported("CACHE OPTIONS without a setting")
	}
	key, err := p.parseCacheString()
	if err != nil {
		return nil, err
	}
	if !p.match(TokEQ) {
		return nil, p.unsupported("a CACHE option that is not a setting")
	}
	value, err := p.parseCacheString()
	if err != nil {
		return nil, err
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("more than one CACHE option")
	}
	return []*Expression{key, value}, nil
}

// parseCacheString reads one half of that setting. A national string keeps
// its prefix, which is why this is not simply a Literal.
func (p *parser) parseCacheString() (*Expression, error) {
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("a CACHE option without a value")
	}
	switch c.Type {
	case TokSTRING:
		p.advance()
		return New("Literal", Arg{"this", c.Text}, Arg{"is_string", true}), nil
	case TokNATIONAL_STRING:
		p.advance()
		return New("National", Arg{"this", c.Text}), nil
	}
	return nil, p.unsupported("a CACHE option that is not a string")
}

// parseUncache reads `UNCACHE TABLE [IF EXISTS] <table>`, which lets the table
// go again. TABLE is required here, unlike in a CACHE.
func (p *parser) parseUncache() (*Expression, error) {
	p.advance() // UNCACHE
	if !p.match(TokTABLE) {
		return nil, p.unsupported("UNCACHE without TABLE")
	}
	exists := false
	if p.atWords("IF", "EXISTS") {
		p.advance()
		p.advance()
		exists = true
	}
	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	if p.curr() != nil {
		return nil, p.unsupported("UNCACHE with more than this port reads")
	}
	// `exists` first: the reference builds it before the table, and the
	// arguments dump in the order they were assigned.
	return New("Uncache", Arg{"exists", exists}, Arg{"this", table}), nil
}

// describeStyles are the words that say HOW a DESCRIBE should answer, as
// against naming the thing to describe.
var describeStyles = map[string]bool{
	"ANALYZE": true, "EXTENDED": true, "FORMATTED": true, "HISTORY": true,
}

// parseDescribe reads `DESCRIBE [<style>] <table-or-statement> [AS JSON]`.
//
// The style word and a database name are told apart by ONE token of
// lookahead: `DESCRIBE HISTORY a.b` asks for the history of a.b, and
// `DESCRIBE history.tbl` describes a table in a schema that happens to be
// called history. A dot after the word settles it, and the reference backs up
// and re-reads when it finds one.
//
// The KIND -- `DESCRIBE TABLE x` -- is not read. The reference reads the word
// and then writes the statement without it, so `DESCRIBE VIEW x` comes back
// as `DESCRIBE x`, which asks about whatever object holds that name. The
// FORMAT clause, a PARTITION and trailing properties are not read either;
// none appears in the corpus and each would be a shape to guess at.
func (p *parser) parseDescribe() (*Expression, error) {
	node, err := p.parseDescribeBody()
	if err != nil {
		return nil, err
	}
	if p.curr() != nil {
		return nil, p.unsupported("DESCRIBE with more than this port reads")
	}
	return node, nil
}

// parseDescribeBody reads DESCRIBE without requiring it to be the whole
// statement -- the one place besides the top level it may appear is
// `FROM (DESCRIBE t)`, a statement standing where a table goes, closed by
// the caller's own parenthesis rather than by the end of input.
func (p *parser) parseDescribeBody() (*Expression, error) {
	p.advance() // DESCRIBE
	style := ""
	// A QUOTED name is never one of these words, however it is spelled:
	// `DESCRIBE "history"` describes the table called history. The reference
	// excludes every quoted and string token from a match on text, and this
	// is the position where that mattered.
	if c := p.curr(); c != nil && c.Type != TokIDENTIFIER &&
		describeStyles[strings.ToUpper(c.Text)] {
		if n := p.next(); n == nil || n.Type != TokDOT {
			style = strings.ToUpper(c.Text)
			p.advance()
		}
	}

	this, err := p.parseDescribeSubject()
	if err != nil {
		return nil, err
	}
	node := New("Describe", Arg{"this", this})
	if style != "" {
		node.Set("style", style)
	}
	asJSON := false
	if p.atWords("AS", "JSON") {
		p.advance()
		p.advance()
		asJSON = true
	}
	node.Set("as_json", asJSON)
	return node, nil
}

// parseDescribeSubject reads WHAT is being described: a whole statement where
// one begins here, and a table name otherwise.
func (p *parser) parseDescribeSubject() (*Expression, error) {
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("DESCRIBE without a subject")
	}
	if p.at(TokSELECT) || p.at(TokWITH) {
		return p.parseStatement()
	}
	if _, isStatement := p.tables.StatementTokens[c.Type]; isStatement {
		return p.parseStatementBody()
	}
	return p.parseTableName()
}

// analyzeStyles are the words that say HOW an ANALYZE should run, before it
// says what to run over. PostgreSQL and MySQL each contribute some.
var analyzeStyles = map[string]bool{
	"BUFFER_USAGE_LIMIT": true, "FULL": true, "LOCAL": true,
	"NO_WRITE_TO_BINLOG": true, "SAMPLE": true, "SKIP_LOCKED": true, "VERBOSE": true,
}

// parseAnalyze reads `ANALYZE [<styles>] [<kind>] [<tables>] [PARTITION(...)]
// [COMPUTE STATISTICS ...]`, which gathers the statistics a planner uses.
//
// One statement across three grammars. DuckDB writes it bare; PostgreSQL puts
// its options in front and lists tables; Databricks names a kind and finishes
// with a COMPUTE clause. The reference reads all three into one node and the
// port does the same rather than splitting it by dialect -- nothing here is
// per-dialect, and a PostgreSQL option read in Databricks is refused by the
// engine rather than by this.
//
// The styles and the kind are kept as plain STRINGS rather than as nodes,
// which is the reference's choice: `BUFFER_USAGE_LIMIT 1337` is one option
// with a number inside it, and `TABLES FROM` is one kind made of two words.
func (p *parser) parseAnalyze() (*Expression, error) {
	p.advance() // ANALYZE
	if p.curr() == nil {
		// DuckDB's whole statement.
		return New("Analyze"), nil
	}

	options, err := p.parseAnalyzeOptions()
	if err != nil {
		return nil, err
	}

	node := New("Analyze")
	kind, tables, err := p.parseAnalyzeSubject()
	if err != nil {
		return nil, err
	}
	if kind != "" {
		node.Set("kind", kind)
	}
	if len(tables) > 0 {
		node.Set("tables", tables)
	}

	if p.atWords("PARTITION") && p.next() != nil && p.next().Type == TokL_PAREN {
		p.advance()
		members, err := p.parseParenthesisedList()
		if err != nil {
			return nil, err
		}
		node.Set("partition", New("Partition",
			Arg{"subpartition", false}, Arg{"expressions", members}))
	}

	// MySQL's histograms and Redshift's column sets.
	if p.atWords("UPDATE") || p.atWords("DROP") {
		histogram, err := p.parseAnalyzeHistogram()
		if err != nil {
			return nil, err
		}
		node.Set("expression", histogram)
	} else if p.atWords("ALL") || p.atWords("PREDICATE") {
		if n := p.next(); n != nil && strings.EqualFold(n.Text, "COLUMNS") {
			this := strings.ToUpper(p.curr().Text) + " COLUMNS"
			p.advance()
			p.advance()
			node.Set("expression", New("AnalyzeColumns", Arg{"this", this}))
		}
	}
	if p.atUnquotedWord("COMPUTE") || p.atUnquotedWord("ESTIMATE") {
		statistics, err := p.parseAnalyzeStatistics()
		if err != nil {
			return nil, err
		}
		node.Set("expression", statistics)
	}
	if p.at(TokWITH) && p.next() != nil && p.next().Type == TokL_PAREN {
		p.advance()
		items, err := p.parseWrappedProperties()
		if err != nil {
			return nil, err
		}
		node.Set("properties", New("Properties", Arg{"expressions", items}))
	}
	if len(options) > 0 {
		node.Set("options", options)
	}
	if p.curr() != nil {
		return nil, p.unsupported("ANALYZE with more than this port reads")
	}
	return node, nil
}

// parseAnalyzeOptions reads the words in front of the subject. Only
// BUFFER_USAGE_LIMIT takes a value, and it keeps it inside the option's own
// text rather than beside it.
func (p *parser) parseAnalyzeOptions() ([]string, error) {
	var options []string
	for {
		c := p.curr()
		if c == nil || c.Type == TokIDENTIFIER || !analyzeStyles[strings.ToUpper(c.Text)] {
			return options, nil
		}
		word := strings.ToUpper(c.Text)
		p.advance()
		if word == "BUFFER_USAGE_LIMIT" {
			n := p.curr()
			if n == nil || n.Type != TokNUMBER {
				return nil, p.unsupported("a BUFFER_USAGE_LIMIT without a limit")
			}
			p.advance()
			word += " " + n.Text
		}
		options = append(options, word)
	}
}

// parseAnalyzeSubject reads WHAT is being analysed, and the word that says
// which sort of thing it is.
//
// The kind is read off the token BEFORE anything is matched, so `ANALYZE
// TABLES COMPUTE STATISTICS` keeps the kind TABLES with no table beside it.
// A bare list of tables has no kind at all.
func (p *parser) parseAnalyzeSubject() (string, []*Expression, error) {
	switch {
	case p.at(TokTABLE):
		p.advance()
		tables, err := p.parseAnalyzeTables()
		return "TABLE", tables, err

	case p.atUnquotedWord("TABLES"):
		p.advance()
		if !p.at(TokFROM) && !p.at(TokIN) {
			return "TABLES", nil, nil
		}
		word := strings.ToUpper(p.curr().Text)
		p.advance()
		// A database reference: the name is the DB rather than the table,
		// which is why it cannot go through the ordinary table reader.
		db, err := p.parseIdentifier()
		if err != nil {
			return "", nil, err
		}
		return "TABLES " + word, []*Expression{New("Table", Arg{"db", db})}, nil

	case p.at(TokINDEX), p.atUnquotedWord("DATABASE"), p.atUnquotedWord("CLUSTER"):
		// Each reads its subject a different way and none is in the corpus,
		// so there is no tree here to agree with.
		return "", nil, p.unsupported("ANALYZE of something other than tables")
	}

	tables, err := p.parseAnalyzeTables()
	return "", tables, err
}

// parseAnalyzeTables reads the comma-separated tables an ANALYZE runs over.
//
// A name followed by a parenthesised column list is read as a CALL --
// `ANALYZE TBL(col1, col2)` holds an Anonymous, not a table with columns.
// That is the reference's reading of the position and it is reproduced rather
// than tidied: the columns are what PostgreSQL analyses, and a tree that said
// otherwise would not be the reference's.
func (p *parser) parseAnalyzeTables() ([]*Expression, error) {
	var tables []*Expression
	for {
		table, err := p.parseTableName()
		if err != nil {
			return nil, err
		}
		if p.at(TokL_PAREN) {
			name, _ := table.Args["this"].(*Expression)
			if len(table.Keys) != 1 || name == nil {
				return nil, p.unsupported("a qualified name with a column list in ANALYZE")
			}
			columns, err := p.parseParenthesisedList()
			if err != nil {
				return nil, err
			}
			text, _ := name.Args["this"].(string)
			table = New("Table", Arg{"this", New("Anonymous",
				Arg{"this", text}, Arg{"expressions", columns})})
		}
		tables = append(tables, table)
		if !p.match(TokCOMMA) {
			return tables, nil
		}
	}
}

// parseAnalyzeStatistics reads Databricks' `COMPUTE [DELTA] STATISTICS
// [NOSCAN | FOR ALL COLUMNS | FOR COLUMNS a, b]`.
//
// SAMPLE, and the other seven words the reference accepts in this position,
// are not read: each builds a node of its own and none appears in the corpus.
func (p *parser) parseAnalyzeStatistics() (*Expression, error) {
	kind := strings.ToUpper(p.curr().Text)
	p.advance()
	node := New("AnalyzeStatistics", Arg{"kind", kind})
	if p.atUnquotedWord("DELTA") {
		p.advance()
		node.Set("option", "DELTA")
	}
	if !p.atUnquotedWord("STATISTICS") {
		return nil, p.unsupported("a COMPUTE that is not of STATISTICS")
	}
	p.advance()

	switch {
	case p.atUnquotedWord("NOSCAN"):
		p.advance()
		node.Set("this", "NOSCAN")
	case p.at(TokFOR):
		p.advance()
		switch {
		case p.atUnquotedWord("ALL") && p.next() != nil && strings.EqualFold(p.next().Text, "COLUMNS"):
			p.advance()
			p.advance()
			node.Set("this", "FOR ALL COLUMNS")
		case p.atUnquotedWord("COLUMNS"):
			p.advance()
			node.Set("this", "FOR COLUMNS")
			columns, err := p.parseAnalyzeColumns()
			if err != nil {
				return nil, err
			}
			node.Set("expressions", columns)
		default:
			return nil, p.unsupported("STATISTICS FOR something this port does not read")
		}
	}
	return node, nil
}

// parseAnalyzeColumns reads the columns statistics are gathered for. Each is
// a plain Column, not an expression: only a name may stand here.
func (p *parser) parseAnalyzeColumns() ([]*Expression, error) {
	var columns []*Expression
	for {
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		columns = append(columns, New("Column", Arg{"this", name}))
		if !p.match(TokCOMMA) {
			return columns, nil
		}
	}
}

// atUnquotedWord reports whether the current token spells this word AND was
// written as a word rather than quoted. `ANALYZE "tables"` names a table
// called tables, and the reference excludes every quoted and string token
// from a match on text for exactly that reason.
func (p *parser) atUnquotedWord(word string) bool {
	c := p.curr()
	return c != nil && c.Type != TokIDENTIFIER && c.Type != TokSTRING &&
		strings.EqualFold(c.Text, word)
}

// namesATemporaryTable reports whether a table's own name carries T-SQL's
// mark for a temporary one. The mark lives on the Identifier, and two nodes
// above it -- an Into and a Create -- record it again.
func namesATemporaryTable(table *Expression) bool {
	if table == nil || table.Class != "Table" {
		return false
	}
	name, _ := table.Args["this"].(*Expression)
	return name != nil && name.Args["temporary"] == true
}

// applyDefaultCharLength stamps a bare VARCHAR/CHAR column of a CREATE
// TABLE's schema with an implicit length of 1, in place: Fabric's own
// reading of T-SQL's rule for what a missing length means.
func applyDefaultCharLength(this *Expression) {
	if this == nil || this.Class != "Schema" {
		return
	}
	columns, _ := this.Args["expressions"].([]*Expression)
	for _, col := range columns {
		if col.Class != "ColumnDef" {
			continue
		}
		kind, _ := col.Args["kind"].(*Expression)
		if kind == nil || kind.Class != "DataType" {
			continue
		}
		if kind.Args["this"] != DataTypeKind("VARCHAR") && kind.Args["this"] != DataTypeKind("CHAR") {
			continue
		}
		if items, _ := kind.Args["expressions"].([]*Expression); len(items) > 0 {
			continue
		}
		// Rebuilt rather than `.Set()`, which would only APPEND the new key
		// to a DataType that never had one -- landing "expressions" after
		// "nested" instead of the canonical order the dump holds it to.
		nested, _ := kind.Args["nested"].(bool)
		col.Set("kind", New("DataType",
			Arg{"this", kind.Args["this"]},
			Arg{"expressions", []*Expression{New("Literal", Arg{"this", "1"}, Arg{"is_string", false})}},
			Arg{"nested", nested},
		))
	}
}

// createdTable digs the table out of what a CREATE was given, which is the
// table itself where no columns were written and a Schema wrapping it where
// they were.
func createdTable(this *Expression) *Expression {
	if this != nil && this.Class == "Schema" {
		inner, _ := this.Args["this"].(*Expression)
		return inner
	}
	return this
}

// parseLoadData reads Hive's `LOAD DATA [LOCAL] INPATH '<file>' [OVERWRITE]
// INTO TABLE <table> [PARTITION(...)] [INPUTFORMAT '<f>'] [SERDE '<s>']`,
// which loads a file into a table without reading a row of it here.
//
// Three of its arguments are FALSE when the clause is absent rather than
// missing: the reference writes `matched and self._parse_string()`, which
// yields the boolean when the match fails. An argument present-and-false is a
// different tree from one absent, so the port sets them the same way.
func (p *parser) parseLoadData() (*Expression, error) {
	p.advance() // LOAD
	if !p.atUnquotedWord("DATA") {
		// Everything else the word opens is kept as raw text by the
		// reference, which is a tree this port does not build.
		return nil, p.unsupported("LOAD of something other than DATA")
	}
	p.advance()

	local := false
	if p.atUnquotedWord("LOCAL") {
		p.advance()
		local = true
	}
	if !p.atUnquotedWord("INPATH") {
		return nil, p.unsupported("LOAD DATA without an INPATH")
	}
	p.advance()
	inpath := p.curr()
	if inpath == nil || inpath.Type != TokSTRING {
		return nil, p.unsupported("LOAD DATA without a path")
	}
	p.advance()

	overwrite := p.match(TokOVERWRITE)
	if !p.match(TokINTO) {
		return nil, p.unsupported("LOAD DATA without INTO")
	}
	// The reference reads TEMPORARY here and then writes the statement
	// without it, which loads the file into a table that outlives the
	// session. Refusing beats writing a different statement.
	if p.at(TokTEMPORARY) {
		return nil, p.unsupported("LOAD DATA INTO a temporary table")
	}
	if !p.match(TokTABLE) {
		return nil, p.unsupported("LOAD DATA INTO something other than a TABLE")
	}
	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}

	node := New("LoadData",
		Arg{"this", table},
		Arg{"local", local},
		Arg{"overwrite", overwrite},
		Arg{"temp", false},
		Arg{"inpath", New("Literal", Arg{"this", inpath.Text}, Arg{"is_string", true})},
		Arg{"files", false},
	)
	if p.atWords("PARTITION") && p.next() != nil && p.next().Type == TokL_PAREN {
		p.advance()
		members, err := p.parseParenthesisedList()
		if err != nil {
			return nil, err
		}
		node.Set("partition", New("Partition",
			Arg{"subpartition", false}, Arg{"expressions", members}))
	}
	for _, clause := range []struct{ word, key string }{
		{"INPUTFORMAT", "input_format"},
		{"SERDE", "serde"},
	} {
		value := false
		if p.atUnquotedWord(clause.word) {
			p.advance()
			text := p.curr()
			if text == nil || text.Type != TokSTRING {
				return nil, p.unsupported("LOAD DATA " + clause.word + " without a string")
			}
			p.advance()
			node.Set(clause.key, New("Literal", Arg{"this", text.Text}, Arg{"is_string", true}))
			continue
		}
		node.Set(clause.key, value)
	}
	if p.curr() != nil {
		return nil, p.unsupported("LOAD DATA with more than this port reads")
	}
	return node, nil
}

// parseDeclare reads `DECLARE [OR REPLACE] <name> [, <name>...] <type> [= v]`,
// which makes a variable.
//
// The commas are ambiguous on their face -- `DECLARE x, y INT` declares two
// variables of one type and `DECLARE @x INT, @y CHAR` declares two of two --
// and the reference settles it by reading the names as a list of their own
// and stopping where a type follows without a comma. That is the same rule
// here, and it needs no lookahead.
func (p *parser) parseDeclare() (*Expression, error) {
	if p.dialect == "tsql" && p.startsTSQLCursorDeclaration() {
		return p.parseTSQLDeclareCursor()
	}
	start := *p.curr()
	p.advance() // DECLARE

	replace := false
	if p.atWords("OR", "REPLACE") {
		p.advance()
		p.advance()
		replace = true
	}

	// The reference tries its own item parser and CATCHES what it raises --
	// `PRIMARY KEY CLUSTERED (...)` is a constraint shape this port's own
	// column-def reader has no case for, and the reference gives up on it
	// the same way rather than treating it as a broken statement. A failure
	// retreats to where the items began; leftover tokens after a clean parse
	// do not, matching the reference's own asymmetry between the two.
	mark := p.index
	items, err := p.parseDeclareItems()
	if err != nil {
		p.index = mark
	}
	if err != nil || len(items) == 0 || !p.atStatementEnd() {
		return p.parseAsCommand(start), nil
	}
	return New("Declare", Arg{"expressions", items}, Arg{"replace", replace}), nil
}

func (p *parser) parseDeclareItems() ([]*Expression, error) {
	var items []*Expression
	for {
		item, err := p.parseDeclareItem()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		if !p.match(TokCOMMA) {
			break
		}
	}
	return items, nil
}

// parseDeclareItem reads one variable, or the several that share a type.
func (p *parser) parseDeclareItem() (*Expression, error) {
	// Databricks lets the word VAR or VARIABLE stand in front, and writes
	// neither back out: the two spellings are one tree.
	if !p.matchUnquotedWord("VAR") {
		p.matchUnquotedWord("VARIABLE")
	}

	var names []*Expression
	for {
		name, err := p.parseDeclaredName()
		if err != nil {
			return nil, err
		}
		names = append(names, name)
		if !p.match(TokCOMMA) {
			break
		}
	}

	p.match(TokALIAS) // an optional AS before the type

	var kind *Expression
	if p.match(TokTABLE) {
		// A bare `DECLARE @x TABLE` names no columns at all, and the
		// reference reads that as a DeclareItem with no kind rather than
		// refusing it -- kind stays nil, the same absence the dump shows.
		if p.at(TokL_PAREN) {
			columns, err := p.parseColumnDefs()
			if err != nil {
				return nil, err
			}
			// A Schema with no name: the columns are the whole of the type.
			kind = New("Schema", Arg{"expressions", columns})
		}
	} else {
		var err error
		kind, err = p.parseDataType()
		if err != nil {
			return nil, err
		}
	}

	item := New("DeclareItem", Arg{"this", names}, Arg{"kind", kind})
	// An initial value is introduced by either word, and its absence is
	// recorded as FALSE rather than left out.
	if p.match(TokDEFAULT) || p.match(TokEQ) {
		value, err := p.parseBitwise()
		if err != nil {
			return nil, err
		}
		item.Set("default", value)
	} else {
		item.Set("default", false)
	}
	return item, nil
}

// parseDeclaredName reads the name a DECLARE gives: a parameter in T-SQL,
// where variables are written with an @, and a plain identifier elsewhere.
func (p *parser) parseDeclaredName() (*Expression, error) {
	if param := p.parseParameter(); param != nil {
		return param, nil
	}
	return p.parseIdentifier()
}

// parseKill reads `KILL [CONNECTION|QUERY] <id>`, which stops something the
// server is doing.
func (p *parser) parseKill() (*Expression, error) {
	p.advance() // KILL

	var kind *Expression
	if c := p.curr(); c != nil && (p.atUnquotedWord("CONNECTION") || p.atUnquotedWord("QUERY")) {
		p.advance()
		kind = New("Var", Arg{"this", c.Text})
	}
	this, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	node := New("Kill", Arg{"this", this})
	if kind != nil {
		node.Set("kind", kind)
	}
	if p.curr() != nil {
		return nil, p.unsupported("KILL with more than this port reads")
	}
	return node, nil
}

// parseExecute reads `EXEC[UTE] [@status =] <procedure> [args]`, which runs a
// stored procedure.
//
// The status variable and the procedure's name look the same at the point the
// first is read, so the reference reads a parameter and puts it back where no
// `=` follows it. So does this.
func (p *parser) parseExecute() (*Expression, error) {
	p.advance() // EXEC or EXECUTE
	if p.dialect == "tsql" {
		if p.atWords("AS") {
			return p.parseTSQLExecuteAs()
		}
		if p.at(TokL_PAREN) {
			return p.parseTSQLDynamicExecute()
		}
	}

	var returnStatus *Expression
	if p.at(TokPARAMETER) {
		mark := p.index
		param := p.parseParameter()
		if param != nil && p.match(TokEQ) {
			returnStatus = param
		} else {
			p.index = mark
		}
	}

	this, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	var args []*Expression
	if !p.atStatementEnd() {
		for {
			arg, err := p.parseExecuteArgument()
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
			if !p.match(TokCOMMA) {
				break
			}
		}
	}
	if !p.atStatementEnd() {
		return nil, p.unsupported("EXECUTE with more than this port reads")
	}

	// One procedure has a class of its own: sp_executesql runs a string as a
	// statement, which is exactly what a guard above this port wants to see.
	class := "Execute"
	if strings.EqualFold(this.Name(), "sp_executesql") {
		class = "ExecuteSql"
	}
	node := New(class, Arg{"this", this}, Arg{"expressions", args})
	if returnStatus != nil {
		node.Set("return_status", returnStatus)
	}
	return node, nil
}

// parseExecuteArgument reads one procedure argument, `value` or `@name =
// value`, where a variable may be marked OUTPUT (or OUT) to receive what the
// procedure writes back. The reference stops at the marker; T-SQL needs it on
// every output parameter, so the port reads it into an OutputParameter
// around the variable, keeping a named argument's EQ intact.
func (p *parser) parseExecuteArgument() (*Expression, error) {
	arg, err := p.parseExpression()
	if err != nil {
		return nil, err
	}
	if !p.atAny(TokRETURNING, TokOUT) || !p.atWordsAny("OUTPUT", "OUT") {
		return arg, nil
	}
	p.advance()
	target := arg
	if arg.Class == "EQ" {
		target, _ = arg.Args["expression"].(*Expression)
	}
	if target == nil || target.Class != "Parameter" {
		return nil, p.unsupported("an OUTPUT argument that is not a variable")
	}
	output := New("OutputParameter", Arg{"this", target})
	if arg.Class == "EQ" {
		arg.Set("expression", output)
		return arg, nil
	}
	return output, nil
}

// atWordsAny reports whether the current token spells one of the words.
func (p *parser) atWordsAny(words ...string) bool {
	for _, word := range words {
		if p.atWords(word) {
			return true
		}
	}
	return false
}

// parseShow reads the phrases this dialect gives SHOW a statement for. The
// phrases are the reference's own table; anything outside it is text it keeps
// rather than a tree, and is refused here.
func (p *parser) parseShow() (*Expression, error) {
	p.advance() // SHOW

	// Longest phrase first: ALL TABLES is not TABLES.
	var kind string
	for phrase := range p.tables.ShowKinds {
		words := strings.Split(phrase, " ")
		if !p.atWords(words...) {
			continue
		}
		if len(phrase) > len(kind) {
			kind = phrase
		}
	}
	if kind == "" {
		return nil, p.unsupported("SHOW of something this port does not read")
	}
	for range strings.Split(kind, " ") {
		p.advance()
	}

	if p.dialect == "mysql" {
		if spec, ok := mysqlShowKinds[kind]; ok {
			return p.parseShowMySQL(spec)
		}
	}

	node := New("Show", Arg{"this", kind})
	if p.match(TokFROM) {
		from, err := p.parseTableName()
		if err != nil {
			return nil, err
		}
		node.Set("from_", from)
	}
	if p.curr() != nil {
		return nil, p.unsupported("SHOW with more than this port reads")
	}
	return node, nil
}

// mysqlShowSpec is one entry of MySQL's own SHOW_PARSERS: the phrase written
// may differ from the CANONICAL name the tree records (SCHEMAS -> DATABASES,
// SLAVE STATUS -> REPLICA STATUS), and a TARGET identifier may follow, bare
// or introduced by a word of its own (FROM, FOR) -- read out of the
// reference's own dict verbatim rather than probed, since MySQL is the only
// dialect landed so far with a SHOW this rich.
type mysqlShowSpec struct {
	This string
	// Target is "" for no target at all, "BARE" for one with no introducing
	// word, or the word itself (FROM, FOR).
	Target string
	Full   bool
	Global bool
}

var mysqlShowKinds = map[string]mysqlShowSpec{
	"BINARY LOGS":       {This: "BINARY LOGS"},
	"MASTER LOGS":       {This: "BINARY LOGS"},
	"BINLOG EVENTS":     {This: "BINLOG EVENTS"},
	"CHARACTER SET":     {This: "CHARACTER SET"},
	"CHARSET":           {This: "CHARACTER SET"},
	"COLLATION":         {This: "COLLATION"},
	"FULL COLUMNS":      {This: "COLUMNS", Target: "FROM", Full: true},
	"COLUMNS":           {This: "COLUMNS", Target: "FROM"},
	"CREATE DATABASE":   {This: "CREATE DATABASE", Target: "BARE"},
	"CREATE EVENT":      {This: "CREATE EVENT", Target: "BARE"},
	"CREATE FUNCTION":   {This: "CREATE FUNCTION", Target: "BARE"},
	"CREATE PROCEDURE":  {This: "CREATE PROCEDURE", Target: "BARE"},
	"CREATE TABLE":      {This: "CREATE TABLE", Target: "BARE"},
	"CREATE TRIGGER":    {This: "CREATE TRIGGER", Target: "BARE"},
	"CREATE VIEW":       {This: "CREATE VIEW", Target: "BARE"},
	"DATABASES":         {This: "DATABASES"},
	"SCHEMAS":           {This: "DATABASES"},
	"ENGINE":            {This: "ENGINE", Target: "BARE"},
	"STORAGE ENGINES":   {This: "ENGINES"},
	"ENGINES":           {This: "ENGINES"},
	"ERRORS":            {This: "ERRORS"},
	"EVENTS":            {This: "EVENTS"},
	"FUNCTION CODE":     {This: "FUNCTION CODE", Target: "BARE"},
	"FUNCTION STATUS":   {This: "FUNCTION STATUS"},
	"GRANTS":            {This: "GRANTS", Target: "FOR"},
	"INDEX":             {This: "INDEX", Target: "FROM"},
	"MASTER STATUS":     {This: "MASTER STATUS"},
	"OPEN TABLES":       {This: "OPEN TABLES"},
	"PLUGINS":           {This: "PLUGINS"},
	"PROCEDURE CODE":    {This: "PROCEDURE CODE", Target: "BARE"},
	"PROCEDURE STATUS":  {This: "PROCEDURE STATUS"},
	"PRIVILEGES":        {This: "PRIVILEGES"},
	"FULL PROCESSLIST":  {This: "PROCESSLIST", Full: true},
	"PROCESSLIST":       {This: "PROCESSLIST"},
	"PROFILE":           {This: "PROFILE"},
	"PROFILES":          {This: "PROFILES"},
	"RELAYLOG EVENTS":   {This: "RELAYLOG EVENTS"},
	"REPLICAS":          {This: "REPLICAS"},
	"SLAVE HOSTS":       {This: "REPLICAS"},
	"REPLICA STATUS":    {This: "REPLICA STATUS"},
	"SLAVE STATUS":      {This: "REPLICA STATUS"},
	"GLOBAL STATUS":     {This: "STATUS", Global: true},
	"SESSION STATUS":    {This: "STATUS"},
	"STATUS":            {This: "STATUS"},
	"TABLE STATUS":      {This: "TABLE STATUS"},
	"FULL TABLES":       {This: "TABLES", Full: true},
	"TABLES":            {This: "TABLES"},
	"TRIGGERS":          {This: "TRIGGERS"},
	"GLOBAL VARIABLES":  {This: "VARIABLES", Global: true},
	"SESSION VARIABLES": {This: "VARIABLES"},
	"VARIABLES":         {This: "VARIABLES"},
	"WARNINGS":          {This: "WARNINGS"},
}

// matchWords consumes every one of words in order if they are ALL present,
// or none of them if the sequence breaks partway through -- the atomic
// version of atWords, for a phrase that is only sometimes there.
func (p *parser) matchWords(words ...string) bool {
	if !p.atWords(words...) {
		return false
	}
	for range words {
		p.advance()
	}
	return true
}

func (p *parser) tryParseStringLiteral() *Expression {
	c := p.curr()
	if c == nil || c.Type != TokSTRING {
		return nil
	}
	p.advance()
	return New("Literal", Arg{"this", c.Text}, Arg{"is_string", true})
}

func (p *parser) tryParseNumberLiteral() *Expression {
	c := p.curr()
	if c == nil || c.Type != TokNUMBER {
		return nil
	}
	p.advance()
	return New("Literal", Arg{"this", c.Text}, Arg{"is_string", false})
}

// parseShowMySQL is the reference's own `_parse_show_mysql`: most of what
// follows the kind is read the same way whatever the kind is (LIKE, WHERE,
// FOR CHANNEL, the old-style LIMIT/OFFSET pair, FOR TABLE/GROUP/USER/ROLE,
// INTO OUTFILE); only the TARGET, whether a DB name may follow, and the
// PROFILE-specific fields vary by kind, and spec already carries what does.
func (p *parser) parseShowMySQL(spec mysqlShowSpec) (*Expression, error) {
	json := p.matchUnquotedWord("JSON")

	var targetID *Expression
	if spec.Target != "" {
		if spec.Target != "BARE" {
			p.matchUnquotedWord(spec.Target)
		}
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		targetID = id
	}

	var position, db *Expression
	if spec.This == "BINLOG EVENTS" || spec.This == "RELAYLOG EVENTS" {
		if p.match(TokFROM) {
			position = p.tryParseNumberLiteral()
		}
	} else if p.match(TokFROM) || p.matchUnquotedWord("IN") {
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		db = id
	} else if p.match(TokDOT) {
		db = targetID
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		targetID = id
	}

	var channel *Expression
	if p.matchWords("FOR", "CHANNEL") {
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		channel = id
	}

	var like *Expression
	if p.matchUnquotedWord("LIKE") {
		like = p.tryParseStringLiteral()
		if like == nil {
			return nil, p.unsupported("SHOW LIKE with a pattern this port does not read")
		}
	}
	var where *Expression
	if p.at(TokWHERE) {
		p.advance()
		cond, err := p.parseDisjunction()
		if err != nil {
			return nil, err
		}
		where = New("Where", Arg{"this", cond})
	}

	var types []*Expression
	var query, offset, limit *Expression
	if spec.This == "PROFILE" {
		var err error
		types, query, offset, limit, err = p.parseMySQLShowProfile()
		if err != nil {
			return nil, err
		}
	} else if p.matchUnquotedWord("LIMIT") {
		first := p.tryParseNumberLiteral()
		if first == nil {
			return nil, p.unsupported("SHOW LIMIT without a count")
		}
		if p.match(TokCOMMA) {
			second := p.tryParseNumberLiteral()
			if second == nil {
				return nil, p.unsupported("SHOW LIMIT without a second count")
			}
			offset, limit = first, second
		} else {
			limit = first
		}
	}

	var mutex any
	if p.matchUnquotedWord("MUTEX") {
		mutex = true
	} else if p.matchUnquotedWord("STATUS") {
		mutex = false
	}

	var forTable *Expression
	if p.matchWords("FOR", "TABLE") {
		id, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		forTable = id
	}
	var forGroup, forUser, forRole *Expression
	if p.matchWords("FOR", "GROUP") {
		forGroup = p.tryParseStringLiteral()
	}
	if p.matchWords("FOR", "USER") {
		forUser = p.tryParseStringLiteral()
	}
	if p.matchWords("FOR", "ROLE") {
		forRole = p.tryParseStringLiteral()
	}
	var intoOutfile *Expression
	if p.matchWords("INTO", "OUTFILE") {
		intoOutfile = p.tryParseStringLiteral()
	}

	if p.curr() != nil {
		return nil, p.unsupported("SHOW with more than this port reads")
	}

	// full and global_ are None in the reference unless the KIND itself asks
	// for them (only FULL COLUMNS/PROCESSLIST/TABLES and GLOBAL
	// STATUS/VARIABLES ever pass True) -- never explicitly False the way
	// json always is, since _match_text_seq answers a real bool every time
	// it runs and these two are plain constructor defaults instead.
	var full, global_ any
	if spec.Full {
		full = true
	}
	if spec.Global {
		global_ = true
	}
	node := New("Show",
		Arg{"this", spec.This}, Arg{"target", targetID}, Arg{"full", full},
		Arg{"log", nil}, Arg{"position", position}, Arg{"db", db},
		Arg{"channel", channel}, Arg{"like", like}, Arg{"where", where},
		Arg{"types", types}, Arg{"query", query}, Arg{"offset", offset}, Arg{"limit", limit},
		Arg{"mutex", mutex}, Arg{"for_table", forTable}, Arg{"for_group", forGroup},
		Arg{"for_user", forUser}, Arg{"for_role", forRole}, Arg{"into_outfile", intoOutfile},
		Arg{"json", json}, Arg{"global_", global_})
	return node, nil
}

// parseCopy reads `COPY [INTO] <target> FROM|TO <files> [WITH (<params>)]`,
// which moves rows between a table and a file. It is the statement a guard
// most wants to see: the file is outside the database entirely.
//
// The direction is a FLAG rather than a word on the node -- FROM loads and TO
// unloads -- and the reference reads a missing direction as a load.
func (p *parser) parseCopy() (*Expression, error) {
	p.advance() // COPY
	p.match(TokINTO)

	var this *Expression
	var err error
	if p.at(TokL_PAREN) {
		this, err = p.parseScalarSubquery()
	} else {
		this, err = p.parseCopyTarget()
	}
	if err != nil {
		return nil, err
	}

	kind := true
	if !p.match(TokFROM) {
		if p.matchUnquotedWord("TO") {
			kind = false
		}
	}

	var files []*Expression
	for {
		file, ferr := p.parseCopyField()
		if ferr != nil {
			return nil, ferr
		}
		files = append(files, file)
		if !p.match(TokCOMMA) {
			break
		}
	}

	// The credentials are read even where none are written: the reference
	// always builds the node, empty when nothing after FILES names one.
	credentials, err := p.parseCredentials()
	if err != nil {
		return nil, err
	}

	p.matchUnquotedWord("WITH")
	// The parentheses around the settings are OPTIONAL: Databricks writes
	// them bare, and the port wrote them that way too and could not read its
	// own output back. Without them the list runs to the end of the
	// statement, which is where the reference stops as well.
	var params []*Expression
	wrapped := p.match(TokL_PAREN)
	for p.curr() != nil && !p.at(TokR_PAREN) {
		param, perr := p.parseCopyParameter()
		if perr != nil {
			return nil, perr
		}
		params = append(params, param)
		if p.tables.CopyParamsAreCSV {
			p.match(TokCOMMA)
		}
	}
	if wrapped && !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed COPY parameters")
	}
	if p.curr() != nil {
		return nil, p.unsupported("COPY with more than this port reads")
	}
	return New("Copy",
		Arg{"this", this},
		Arg{"kind", kind},
		Arg{"credentials", credentials},
		Arg{"files", files},
		Arg{"params", params},
	), nil
}

// parseCopyTarget reads the table a COPY moves rows through, with the columns
// it names where it names them.
func (p *parser) parseCopyTarget() (*Expression, error) {
	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	if !p.at(TokL_PAREN) {
		return table, nil
	}
	columns, err := p.parseParenthesisedIdentifiers()
	if err != nil {
		return nil, err
	}
	return New("Schema", Arg{"this", table}, Arg{"expressions", columns}), nil
}

func (p *parser) parseParenthesisedIdentifiers() ([]*Expression, error) {
	p.advance() // the opening parenthesis
	var out []*Expression
	for {
		name, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		out = append(out, name)
		if !p.match(TokCOMMA) {
			break
		}
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed column list")
	}
	return out, nil
}

// parseCopyParameter reads one `NAME value` setting. The name is whatever
// word stands there, and what separates it from its value -- nothing, an `=`
// or an `AS` -- says nothing and is not recorded.
func (p *parser) parseCopyParameter() (*Expression, error) {
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("COPY parameter without a name")
	}
	// The name is kept as a bare Var and written back with nothing round it,
	// so a name that would need quotes is refused rather than written
	// unreadably. The generator fuzzer found the port writing a parameter
	// called `(` with the quotes taken off.
	if c.Type == TokIDENTIFIER || !isBareWord(c.Text) {
		return nil, p.unsupported("a COPY parameter named " + c.Text)
	}
	p.advance()
	name := New("Var", Arg{"this", c.Text})

	p.match(TokEQ)
	sawAlias := p.match(TokALIAS)

	// Redshift's FORMAT parameter takes AVRO/JSON straight after the AS
	// rather than as a value: the reference folds the whole "FORMAT AS
	// AVRO" spelling into the parameter's own name and reads one more
	// field for whatever follows (e.g. 's3://.../avro.json').
	if sawAlias && strings.ToUpper(c.Text) == "FORMAT" && (p.atUnquotedWord("AVRO") || p.atUnquotedWord("JSON")) {
		word := strings.ToUpper(p.curr().Text)
		p.advance()
		combined := New("Var", Arg{"this", "FORMAT AS " + word})
		var value *Expression
		if p.canStartCopyValue() {
			v, err := p.parseCopyField()
			if err != nil {
				return nil, err
			}
			value = v
		}
		return New("CopyParameter", Arg{"this", combined}, Arg{"expression", value}), nil
	}

	// A name whose value is a LIST of settings -- FORMAT_OPTIONS, COPY_OPTIONS,
	// CREDENTIAL -- is read as one under `expressions` rather than the single
	// `expression` every other parameter carries.
	if _, varlen := p.tables.CopyVarlenOptions[strings.ToUpper(c.Text)]; varlen && p.at(TokL_PAREN) {
		opts, err := p.parseCopyOptionsList()
		if err != nil {
			return nil, err
		}
		return New("CopyParameter", Arg{"this", name}, Arg{"expressions", opts}), nil
	}
	// The value is OPTIONAL: a bare setting like `HEADER` carries none, and the
	// reference leaves the CopyParameter's expression unset rather than
	// demanding something be there.
	var value *Expression
	if p.canStartCopyValue() {
		v, err := p.parseCopyField()
		if err != nil {
			return nil, err
		}
		value = v
	}
	return New("CopyParameter", Arg{"this", name}, Arg{"expression", value}), nil
}

// parseCopyOptionsList reads a parenthesised, comma-separated list of
// `key = value` settings -- Databricks' FORMAT_OPTIONS/COPY_OPTIONS, T-SQL's
// CREDENTIAL.
//
// The reference's general property reader tries a key-value pair first and,
// between two of them, tries its SEQUENCE properties reader before that --
// which matches nothing here but still eats the comma and returns an EMPTY
// SequenceProperties rather than nothing at all. That placeholder node
// between every pair is reproduced here rather than treated as a bug: it is
// what the reference's own tree holds, and a comma is optional either way --
// missing one just skips the placeholder, the same leniency the reference
// falls into by trying and failing to match one first.
func (p *parser) parseCopyOptionsList() ([]*Expression, error) {
	if !p.match(TokL_PAREN) {
		return nil, p.unsupported("COPY parameter's list of settings without (")
	}
	var opts []*Expression
	for p.curr() != nil && !p.at(TokR_PAREN) {
		if len(opts) > 0 && p.match(TokCOMMA) {
			opts = append(opts, New("SequenceProperties"))
		}
		item, err := p.parseKeyValueProperty()
		if err != nil {
			return nil, err
		}
		opts = append(opts, item)
	}
	if !p.match(TokR_PAREN) {
		return nil, p.unsupported("unclosed COPY parameter's list of settings")
	}
	return opts, nil
}

// canStartCopyValue reports whether the current token could begin a COPY
// value, without consuming it. A name and a value are separated by nothing
// more than whitespace, so the reference tells them apart only by whether the
// token in second position is one it would accept as a field -- a keyword
// like AS is not, and is left for the next parameter's name instead.
func (p *parser) canStartCopyValue() bool {
	c := p.curr()
	if c == nil {
		return false
	}
	if p.namesAFunctionCall() {
		return true
	}
	switch c.Type {
	case TokL_PAREN, TokL_BRACE, TokSTRING, TokNUMBER, TokTRUE, TokFALSE, TokNULL, TokIDENTIFIER, TokNATIONAL_STRING:
		return true
	}
	if atWord(c) {
		_, ok := p.tables.IDVarTokens[c.Type]
		return ok
	}
	return false
}

// parseCredentials reads the optional STORAGE_INTEGRATION/CREDENTIALS/
// ENCRYPTION/IAM_ROLE/REGION clauses between a COPY's file list and its
// WITH-parameters, always building the node even where none of them are
// written. Each keyword is tried once, in this fixed order -- the reference
// checks them with separate `if`s rather than a loop, so out-of-order
// keywords are simply left for whatever reads next (typically the parameter
// list, or a give-up into Command).
func (p *parser) parseCredentials() (*Expression, error) {
	creds := New("Credentials")
	if p.matchUnquotedWord("STORAGE_INTEGRATION") {
		p.match(TokEQ)
		v, err := p.parsePrimary()
		if err != nil {
			return nil, err
		}
		creds.Set("storage", v)
	}
	if p.matchUnquotedWord("CREDENTIALS") {
		var v *Expression
		var err error
		if p.match(TokEQ) {
			return nil, p.unsupported("CREDENTIALS = (...) options list")
		}
		v, err = p.parsePrimary()
		if err != nil {
			return nil, err
		}
		creds.Set("credentials", v)
	}
	if p.matchUnquotedWord("ENCRYPTION") {
		return nil, p.unsupported("COPY ENCRYPTION options list")
	}
	if p.matchUnquotedWord("IAM_ROLE") {
		if p.at(TokDEFAULT) {
			word := p.curr().Text
			p.advance()
			creds.Set("iam_role", New("Var", Arg{"this", word}))
		} else {
			v, err := p.parsePrimary()
			if err != nil {
				return nil, err
			}
			creds.Set("iam_role", v)
		}
	}
	if p.matchUnquotedWord("REGION") {
		v, err := p.parsePrimary()
		if err != nil {
			return nil, err
		}
		creds.Set("region", v)
	}
	return creds, nil
}

// parseCopyField reads a file name or a parameter's value: a literal, a bare
// word as a Var, or a parenthesised list as a Tuple.
func (p *parser) parseCopyField() (*Expression, error) {
	c := p.curr()
	if c == nil {
		return nil, p.unsupported("COPY without a value")
	}
	switch {
	// A word with an argument list after it is a CALL, not a name followed by
	// something else: the reference reads a file location as an ordinary
	// field, and the port wrote `A(NOT 0)` and then read the brackets as its
	// own parameter list. The generator fuzzer found it.
	case p.namesAFunctionCall():
		return p.parseFunction()
	// DuckDB's KV_METADATA takes a bare `{...}` struct literal, the same
	// shape `parsePrimary` already reads everywhere else in this port.
	case c.Type == TokL_BRACE:
		return p.parsePrimary()
	case c.Type == TokL_PAREN:
		p.advance()
		var items []*Expression
		for {
			item, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			items = append(items, item)
			if !p.match(TokCOMMA) {
				break
			}
		}
		if !p.match(TokR_PAREN) {
			return nil, p.unsupported("unclosed COPY value")
		}
		return New("Tuple", Arg{"expressions", items}), nil
	case c.Type == TokSTRING:
		p.advance()
		return New("Literal", Arg{"this", c.Text}, Arg{"is_string", true}), nil
	case c.Type == TokNUMBER:
		p.advance()
		return New("Literal", Arg{"this", c.Text}, Arg{"is_string", false}), nil
	case c.Type == TokTRUE, c.Type == TokFALSE:
		p.advance()
		return New("Boolean", Arg{"this", c.Type == TokTRUE}), nil
	case c.Type == TokNULL:
		p.advance()
		return New("Null"), nil
	case c.Type == TokIDENTIFIER:
		p.advance()
		return New("Identifier", Arg{"this", c.Text}, Arg{"quoted", true}), nil
	case c.Type == TokNATIONAL_STRING:
		p.advance()
		return New("National", Arg{"this", c.Text}), nil
	case atWord(c):
		// A reserved word like AS is a bare word by spelling but not a value
		// the reference accepts here: it is the separator between a
		// parameter's name and value, and left alone reads as the NEXT
		// parameter's name instead. Falls through to the unsupported return.
		if _, ok := p.tables.IDVarTokens[c.Type]; ok {
			p.advance()
			return New("Var", Arg{"this", c.Text}), nil
		}
	}
	return nil, p.unsupported("COPY value this port does not read")
}

// atWord reports whether a token was written as a bare word, whatever the
// tokenizer made of it: a COPY's settings are named with keywords as often as
// not, and the reference takes whatever stands there.
//
// The whole TEXT has to be a word, not just its first character: a national
// string arrives as `N'...'` whose text is what was inside the quotes, and
// reading `N'CopY A'` as a word called `CopY A` wrote it back without the
// quotes. The generator fuzzer found it.
func atWord(c *Token) bool {
	return c != nil && isBareWord(c.Text)
}

// parseSequenceProperties reads what a CREATE SEQUENCE says about the numbers
// it hands out. Everything is optional and the order is the statement's, so
// this loops until it meets a word it does not know.
func (p *parser) parseSequenceProperties() (*Expression, error) {
	seq := New("SequenceProperties")
	var options []*Expression
	read := false

	for p.curr() != nil {
		p.match(TokCOMMA)
		if p.match(TokALIAS) {
			if p.dialect != "tsql" {
				return nil, p.unsupported("SEQUENCE AS type in this dialect")
			}
			dtype, err := p.parseDataType()
			if err != nil {
				return nil, err
			}
			seq.Set("dtype", dtype)
			read = true
			continue
		}
		var key string
		switch {
		case p.matchUnquotedWord("INCREMENT"):
			p.matchUnquotedWord("BY")
			p.match(TokEQ)
			key = "increment"
		case p.matchUnquotedWord("MINVALUE"):
			key = "minvalue"
		case p.matchUnquotedWord("MAXVALUE"):
			key = "maxvalue"
		case p.matchUnquotedWord("START"):
			p.matchUnquotedWord("WITH")
			p.match(TokEQ)
			key = "start"
		case p.atWords("OWNED", "BY"):
			p.advance()
			p.advance()
			// `OWNED BY NONE` is the default and records nothing.
			if p.matchUnquotedWord("NONE") {
				read = true
				continue
			}
			owner, err := p.parseColumn()
			if err != nil {
				return nil, err
			}
			seq.Set("owned", owner)
			read = true
			continue
		case p.matchUnquotedWord("CACHE"):
			// T-SQL allows a bare CACHE, whose size the engine picks.
			if c := p.curr(); c != nil && c.Type == TokNUMBER {
				p.advance()
				seq.Set("cache", New("Literal", Arg{"this", c.Text}, Arg{"is_string", false}))
			} else {
				seq.Set("cache", true)
			}
			read = true
			continue
		}
		if key != "" {
			value, err := p.parseTerm()
			if err != nil {
				return nil, err
			}
			seq.Set(key, value)
			read = true
			continue
		}
		// A word that carries no value. Some of them take a second word --
		// `NO CYCLE` is one option, not two -- and the pair is recorded as
		// one Var holding both.
		word := p.atSequenceOption()
		if word == "" {
			break
		}
		options = append(options, New("Var", Arg{"this", word}))
		read = true
	}
	if !read {
		return nil, nil
	}
	if len(options) > 0 {
		seq.Set("options", options)
	}
	return seq, nil
}

// atSequenceOption consumes one valueless option and returns it as written,
// with the word that follows it where there is one.
func (p *parser) atSequenceOption() string {
	c := p.curr()
	if c == nil {
		return ""
	}
	word := strings.ToUpper(c.Text)
	followers, ok := p.tables.SequenceOptions[word]
	if !ok {
		return ""
	}
	p.advance()
	if n := p.curr(); n != nil {
		for _, follower := range followers {
			if strings.EqualFold(n.Text, follower) {
				p.advance()
				return word + " " + strings.ToUpper(n.Text)
			}
		}
	}
	return word
}

// parseSequenceRest finishes a CREATE SEQUENCE.
func (p *parser) parseSequenceRest(table *Expression, replace, exists bool) (*Expression, error) {
	seq, err := p.parseSequenceProperties()
	if err != nil {
		return nil, err
	}
	if !p.atStatementEnd() {
		return nil, p.unsupported("CREATE SEQUENCE with more than this port reads")
	}
	var properties *Expression
	if seq != nil {
		properties = New("Properties", Arg{"expressions", []*Expression{seq}})
	}
	return New("Create",
		Arg{"this", table},
		Arg{"kind", "SEQUENCE"},
		Arg{"replace", replace},
		Arg{"refresh", false},
		Arg{"unique", false},
		Arg{"exists", exists},
		Arg{"properties", properties},
		Arg{"concurrently", false},
	), nil
}

// parseTablePart reads one part of a table's name.
//
// A STRING there is a QUOTED name rather than a literal: DuckDB reads a file
// path as a table, so `FROM 'x.y'` names one table called `x.y` rather than
// two parts of a name -- and the reference writes it back as `"x.y"`.
func (p *parser) parseTablePart() (*Expression, error) {
	if c := p.curr(); c != nil && c.Type == TokSTRING {
		p.advance()
		return New("Identifier", Arg{"this", c.Text}, Arg{"quoted", true}), nil
	}
	return p.parseIdentifierWhere(true)
}

// atTablePart reports whether a name may begin here.
func (p *parser) atTablePart() bool {
	c := p.curr()
	return c != nil && (c.Type == TokSTRING || p.atIdentifierWhere(true))
}

// parseCreateLike reads `LIKE other [INCLUDING|EXCLUDING what]...`, which
// copies another table's shape.
func (p *parser) parseCreateLike() (*Expression, error) {
	p.advance() // LIKE

	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}
	node := New("LikeProperty", Arg{"this", table})

	var options []*Expression
	for {
		word := ""
		switch {
		case p.atUnquotedWord("INCLUDING"):
			word = "INCLUDING"
		case p.atUnquotedWord("EXCLUDING"):
			word = "EXCLUDING"
		default:
		}
		if word == "" {
			break
		}
		p.advance()
		what, err := p.parseIdentifier()
		if err != nil {
			return nil, err
		}
		// The thing named is upper-cased into a bare word, whatever case it
		// was written in.
		options = append(options, New("Property",
			Arg{"this", word},
			Arg{"value", New("Var", Arg{"this", strings.ToUpper(what.Name())})}))
	}
	if len(options) > 0 {
		node.Set("expressions", options)
	}
	return node, nil
}

// parseTypeRest reads what follows the name in `CREATE TYPE t AS ...`: either
// the values the type may take or the fields it is made of.
//
// The reference reads only those two and hands the rest to its Command
// fallback -- `CREATE TYPE widget`, which names a type and says nothing about
// it, and `AS RANGE (...)`, which says something this port has no node for --
// at the exact three points below, which is why matching them with
// parseAsCommand is safe: it is the reference's own give-up, not a different
// one the port picked.
func (p *parser) parseTypeRest(start Token, table *Expression, replace bool) (*Expression, error) {
	if !p.match(TokALIAS) {
		return p.parseAsCommand(start), nil
	}
	var expression *Expression
	tableType := false
	switch {
	case p.match(TokENUM):
		expression = New("DataType", Arg{"this", DataTypeKind("ENUM")})
		// An ENUM of NO members is a type all the same, and the reference
		// records it as one carrying nothing -- so the empty list is read
		// here rather than by the list reader, which everywhere else in this
		// port would be reading an empty list into an absent one.
		if p.at(TokL_PAREN) && p.next() != nil && p.next().Type == TokR_PAREN {
			p.advance()
			p.advance()
			break
		}
		// The members are STRINGS -- the values the type may take -- rather
		// than the parameters a sized type carries.
		members, err := p.parseWrappedCSV(p.parseTypeMember)
		if err != nil {
			return nil, err
		}
		expression.Set("expressions", members)
	case p.at(TokL_PAREN):
		columns, err := p.parseColumnDefs()
		if err != nil {
			return nil, err
		}
		// A Schema with no `this`: the fields belong to the type being made,
		// which is already named on the statement.
		expression = New("Schema", Arg{"expressions", columns})
	// T-SQL's table type, which the reference keeps as text: the columns and
	// constraints of a table, named by the type.
	case p.dialect == "tsql" && p.at(TokTABLE) && p.next() != nil && p.next().Type == TokL_PAREN:
		p.advance()
		columns, err := p.parseColumnDefs()
		if err != nil {
			return nil, err
		}
		expression = New("Schema", Arg{"expressions", columns})
		tableType = true
	default:
		return p.parseAsCommand(start), nil
	}
	if !p.atStatementEnd() {
		return p.parseAsCommand(start), nil
	}
	node := New("Create",
		Arg{"this", table},
		Arg{"kind", "TYPE"},
		Arg{"replace", replace},
		Arg{"refresh", false},
		Arg{"unique", false},
		Arg{"expression", expression},
		Arg{"exists", false},
		Arg{"properties", nil},
		Arg{"indexes", []*Expression{}},
		Arg{"no_schema_binding", nil},
		Arg{"begin", nil},
		Arg{"clone", nil},
		Arg{"concurrently", false},
		Arg{"clustered", nil},
	)
	if tableType {
		node.Set("tsql_table_type", true)
	}
	return node, nil
}

// parseTypeMember reads one value an ENUM may take. They are strings, and a
// list of none of them is allowed.
func (p *parser) parseTypeMember() (*Expression, error) {
	c := p.curr()
	if c == nil || c.Type != TokSTRING {
		return nil, p.unsupported("an ENUM member that is not a string")
	}
	p.advance()
	return New("Literal", Arg{"this", c.Text}, Arg{"is_string", true}), nil
}

// parseMacroOverloads reads a macro's several bodies, one per parameter list:
// `CREATE MACRO m (a) AS a, (a, b) AS a + b`.
//
// Nothing in front of the first body says there will be more than one, so the
// first is read and the tokens after it are what decide: a comma opening
// another parameter list means these are overloads, and anything else means
// this was an ordinary function body, which is put back untouched.
//
// It returns nil, and consumes nothing, where the statement is not one of
// these -- which is every CREATE FUNCTION outside DuckDB, and most inside it.
func (p *parser) parseMacroOverloads(udf *Expression) (*Expression, error) {
	if wrapped, _ := udf.Args["wrapped"].(bool); !wrapped {
		return nil, nil
	}
	mark := p.index
	undo := func() (*Expression, error) { p.index = mark; return nil, nil }

	if !p.match(TokALIAS) {
		return undo()
	}
	first, isTable, err := p.parseMacroBody()
	if err != nil || first == nil {
		return undo()
	}
	// The comma and the parenthesis together. A comma alone follows plenty of
	// ordinary bodies, and reading one as an overload would take the rest of
	// the statement with it.
	if !p.at(TokCOMMA) || p.next() == nil || p.next().Type != TokL_PAREN {
		return undo()
	}

	// The first overload's parameters are the ones written after the NAME, so
	// they move off the function and onto the overload that used them. What
	// is left names the macro and nothing else.
	params, _ := udf.Args["expressions"].([]*Expression)
	udf.Set("expressions", nil)
	udf.Set("wrapped", false)
	overloads := []*Expression{New("MacroOverload",
		Arg{"this", first}, Arg{"expressions", params}, Arg{"is_table", isTable})}

	for p.match(TokCOMMA) {
		if !p.at(TokL_PAREN) {
			break
		}
		params, err := p.parseFunctionParams()
		if err != nil {
			return nil, err
		}
		if !p.match(TokALIAS) {
			break
		}
		body, isTable, err := p.parseMacroBody()
		if err != nil {
			return nil, err
		}
		overloads = append(overloads, New("MacroOverload",
			Arg{"this", body}, Arg{"expressions", params}, Arg{"is_table", isTable}))
	}
	return New("MacroOverloads", Arg{"expressions", overloads}), nil
}

// parseMacroBody reads one overload's body, and whether it was written as a
// TABLE. The word says the body is a query rather than a value; what follows
// it is read as an ordinary expression either way, so `AS TABLE (SELECT 1)`
// keeps the parentheses as the Subquery they are.
func (p *parser) parseMacroBody() (*Expression, bool, error) {
	isTable := false
	if p.atWords("TABLE") {
		p.advance()
		isTable = true
	}
	body, err := p.parseExpression()
	if err != nil {
		return nil, false, err
	}
	return body, isTable, nil
}

// parseTriggerRest reads `CREATE TRIGGER t <timing> <events> ON <table>
// [FOR EACH ROW] [WHEN (cond)] EXECUTE FUNCTION f()`.
//
// The reference hands the whole statement to its Command fallback wherever it
// cannot read one of these parts, which is what it does with every T-SQL
// trigger -- those put the timing after the table and a whole block after AS.
// Those are emitted as the same Command.
func (p *parser) parseTriggerRest(replace bool, start Token, constraintTrigger bool) (*Expression, error) {
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}

	// INSTEAD OF is two words for one timing; BEFORE and AFTER are one each.
	timing := ""
	switch {
	case p.atWords("INSTEAD", "OF"):
		p.advance()
		p.advance()
		timing = "INSTEAD OF"
	case p.atWords("BEFORE"), p.atWords("AFTER"):
		timing = strings.ToUpper(p.curr().Text)
		p.advance()
	default:
		// T-SQL writes ON <table> before the timing, and a block after AS.
		// The reference gives up and emits a Command; matching that is the
		// only tree that agrees.
		if p.at(TokON) && p.dialect == "tsql" {
			return p.parseAsCommand(start), nil
		}
		return nil, p.unsupported("a trigger without BEFORE, AFTER or INSTEAD OF")
	}

	events, err := p.parseTriggerEvents()
	if err != nil {
		return nil, err
	}
	if !p.match(TokON) {
		return nil, p.unsupported("a trigger with no table to fire on")
	}
	table, err := p.parseTableName()
	if err != nil {
		return nil, err
	}

	// A CONSTRAINT TRIGGER may say WHEN its own check happens -- at once, or
	// deferred to the end of the transaction -- which only makes sense
	// because it can be deferred at all, so INITIALLY only follows a
	// DEFERRABLE that was actually written.
	var deferrable, initially string
	switch {
	case p.atWords("NOT", "DEFERRABLE"):
		p.advance()
		p.advance()
		deferrable = "NOT DEFERRABLE"
	case p.atWords("DEFERRABLE"):
		p.advance()
		deferrable = "DEFERRABLE"
	}
	if deferrable != "" && p.atWords("INITIALLY") {
		p.advance()
		switch {
		case p.atWords("IMMEDIATE"):
			p.advance()
			initially = "IMMEDIATE"
		case p.atWords("DEFERRED"):
			p.advance()
			initially = "DEFERRED"
		}
	}

	forEach := ""
	if p.atWords("FOR", "EACH") {
		p.advance()
		p.advance()
		if !p.atWords("ROW") && !p.atWords("STATEMENT") {
			return nil, p.unsupported("FOR EACH something other than a ROW or a STATEMENT")
		}
		forEach = strings.ToUpper(p.curr().Text)
		p.advance()
	}
	var when *Expression
	if p.atWords("WHEN") {
		p.advance()
		if !p.match(TokL_PAREN) {
			return nil, p.unsupported("a trigger condition without parentheses")
		}
		condition, err := p.parseDisjunction()
		if err != nil {
			return nil, err
		}
		if !p.match(TokR_PAREN) {
			return nil, p.unsupported("unclosed trigger condition")
		}
		when = condition
	}

	// The word after EXECUTE is not kept: the reference writes FUNCTION
	// whichever of the two was written, so `EXECUTE PROCEDURE f()` comes back
	// as `EXECUTE FUNCTION f()`. Both name the same thing.
	if !p.match(TokEXECUTE) {
		// The reference reads no trigger without an EXECUTE, and keeps the
		// statement as text instead: MySQL's `BEGIN ... END` body is one.
		return p.parseAsCommand(start), nil
	}
	if !p.atWords("FUNCTION") && !p.atWords("PROCEDURE") {
		return nil, p.unsupported("EXECUTE without FUNCTION or PROCEDURE")
	}
	p.advance()
	// The reference reads a COLUMN here, which is what a call to a function
	// with no arguments comes back as when the name is followed by an empty
	// argument list. The port's column reader stops at the name, so the call
	// is read as the primary it is.
	call, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}

	// Built in the order the reference builds it, which is the order the
	// arguments are declared rather than the order they were WRITTEN: what
	// the trigger runs comes before how often it runs. A tree whose keys are
	// in another order is a different tree to the differential.
	var deferrableArg, initiallyArg any
	if deferrable != "" {
		deferrableArg = deferrable
	}
	if initially != "" {
		initiallyArg = initially
	}
	props := New("TriggerProperties",
		Arg{"table", table}, Arg{"timing", timing}, Arg{"events", events},
		Arg{"execute", New("TriggerExecute", Arg{"this", call})},
		// Present and false where the statement said nothing about them: an
		// absent argument is a different tree from a false one.
		Arg{"constraint", constraintTrigger},
		Arg{"referenced_table", nil},
		Arg{"deferrable", deferrableArg},
		Arg{"initially", initiallyArg},
		Arg{"referencing", nil})
	if forEach != "" {
		props.Set("for_each", forEach)
	}
	if when != nil {
		props.Set("when", when)
	} else {
		props.Set("when", false)
	}
	if p.curr() != nil {
		return nil, p.unsupported("CREATE TRIGGER with more than this port reads")
	}
	return New("Create",
		Arg{"this", name},
		Arg{"kind", "TRIGGER"},
		Arg{"replace", replace},
		Arg{"refresh", false},
		Arg{"unique", false},
		Arg{"exists", false},
		Arg{"properties", New("Properties", Arg{"expressions", []*Expression{props}})},
		Arg{"indexes", []*Expression{}},
		Arg{"no_schema_binding", nil},
		Arg{"begin", nil},
		Arg{"clone", nil},
		Arg{"concurrently", false},
		Arg{"clustered", nil},
	), nil
}

// parseTriggerEvents reads what makes the trigger fire: one of INSERT, UPDATE,
// DELETE or TRUNCATE, or several joined by OR. An UPDATE may name the columns
// it watches.
func (p *parser) parseTriggerEvents() ([]*Expression, error) {
	var out []*Expression
	for {
		word := ""
		for _, w := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
			if p.atWords(w) {
				word = w
				break
			}
		}
		if word == "" {
			return nil, p.unsupported("a trigger event this port does not read")
		}
		p.advance()
		event := New("TriggerEvent", Arg{"this", word})
		if word == "UPDATE" && p.atWords("OF") {
			p.advance()
			var columns []*Expression
			for {
				column, err := p.parseColumn()
				if err != nil {
					return nil, err
				}
				columns = append(columns, column)
				if !p.match(TokCOMMA) {
					break
				}
			}
			event.Set("columns", columns)
		}
		out = append(out, event)
		if !p.match(TokOR) {
			break
		}
	}
	return out, nil
}

// parseComputedColumn reads `AS <expr> [PERSISTED|STORED|VIRTUAL] [NOT NULL]`,
// the column whose value is worked out from the others rather than stored.
//
// PERSISTED and STORED say the same thing in two dialects' words -- the value
// is written down rather than recomputed -- and VIRTUAL says the opposite. One
// flag carries all three.
func (p *parser) parseComputedColumn() (*Expression, error) {
	p.advance() // AS
	value, err := p.parseDisjunction()
	if err != nil {
		return nil, err
	}
	persisted := false
	switch {
	case p.atWords("PERSISTED"), p.atWords("STORED"):
		p.advance()
		persisted = true
	case p.atWords("VIRTUAL"):
		p.advance()
	}
	notNull := false
	if p.atWords("NOT", "NULL") {
		p.advance()
		p.advance()
		notNull = true
	}
	return New("ColumnConstraint", Arg{"kind", New("ComputedColumnConstraint",
		Arg{"this", value}, Arg{"persisted", persisted}, Arg{"not_null", notNull})}), nil
}

// parseOnDuplicateKey reads MySQL's `ON DUPLICATE KEY UPDATE a = 1, ...`, which
// the reference keeps as an OnConflict flagged `duplicate`.
func (p *parser) parseOnDuplicateKey() (*Expression, error) {
	p.advance()
	p.advance()
	p.advance()
	if !p.atWords("UPDATE") {
		return nil, p.unsupported("ON DUPLICATE KEY without UPDATE")
	}
	p.advance()
	p.match(TokSET)
	items, err := p.parseAssignments()
	if err != nil {
		return nil, err
	}
	node := New("OnConflict", Arg{"duplicate", true}, Arg{"expressions", items},
		Arg{"action", New("Var", Arg{"this", "UPDATE"})})
	if p.at(TokWHERE) {
		p.advance()
		cond, err := p.parseDisjunction()
		if err != nil {
			return nil, err
		}
		node.Set("where", New("Where", Arg{"this", cond}))
	}
	return node, nil
}

// parseAnalyzeHistogram reads MySQL's `UPDATE|DROP HISTOGRAM ON <cols> [WITH n
// BUCKETS] [AUTO|MANUAL UPDATE | USING DATA '<json>']`.
func (p *parser) parseAnalyzeHistogram() (*Expression, error) {
	this := strings.ToUpper(p.curr().Text)
	p.advance()
	node := New("AnalyzeHistogram", Arg{"this", this})
	var expressions []*Expression
	var expression *Expression
	var updateOptions any
	if p.atWords("HISTOGRAM", "ON") {
		p.advance()
		p.advance()
		for {
			column, err := p.parseColumn()
			if err != nil {
				return nil, err
			}
			expressions = append(expressions, column)
			if !p.match(TokCOMMA) {
				break
			}
		}
		var withs []string
		for p.at(TokWITH) {
			p.advance()
			if p.atWords("SYNC") || p.atWords("ASYNC") {
				return nil, p.unsupported("an ANALYZE histogram in SYNC/ASYNC mode")
			}
			n := p.curr()
			if n == nil || n.Type != TokNUMBER {
				return nil, p.unsupported("an ANALYZE histogram WITH no bucket count")
			}
			p.advance()
			if !p.atWords("BUCKETS") {
				return nil, p.unsupported("an ANALYZE histogram WITH no BUCKETS")
			}
			p.advance()
			withs = append(withs, n.Text+" BUCKETS")
		}
		if len(withs) > 0 {
			expression = New("AnalyzeWith", Arg{"expressions", withs})
		}
		switch {
		case (p.atWords("MANUAL") || p.atWords("AUTO")) && p.next() != nil && p.next().Type == TokUPDATE:
			updateOptions = strings.ToUpper(p.curr().Text)
			p.advance()
			p.advance()
		case p.atWords("USING", "DATA"):
			p.advance()
			p.advance()
			c := p.curr()
			if c == nil || c.Type != TokSTRING {
				return nil, p.unsupported("USING DATA without a string")
			}
			p.advance()
			expression = New("UsingData", Arg{"this", New("Literal", Arg{"this", c.Text}, Arg{"is_string", true})})
		}
	}
	node.Set("expressions", expressions)
	node.Set("expression", expression)
	node.Set("update_options", updateOptions)
	return node, nil
}
