package sqlglot

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// One writer per node class the parser builds. Each is held to the reference's
// own output by the differential, so where a shape looks arbitrary -- AS before
// a table alias, TOP where the dialect wants TOP -- it is arbitrary in the same
// way the reference is.
//
// Writers return a string and nothing else: a failure anywhere is recorded on
// the generator and reported once, by Generate.

// isPrestoFamily reports whether the current dialect inherits Presto's own
// generator behavior wholesale -- Trino subclasses PrestoGenerator directly
// and overrides none of the writers this reports for, confirmed against the
// reference's own TrinoGenerator class body, not assumed from the family
// name alone.
func isPrestoFamily(dialect string) bool {
	return dialect == "presto" || dialect == "trino"
}

var generators map[string]func(*generator, *Expression) string

// Registered in init rather than as a literal: the writers call back into the
// dispatcher, and Go will not let a package-level map close that loop.
func init() {
	generators = map[string]func(*generator, *Expression) string{
		"LowerHex":                            (*generator).writeLowerHex,
		"InputOutputFormat":                   (*generator).writeInputOutputFormat,
		"StorageHandlerProperty":              (*generator).writeStorageHandlerProperty,
		"LockingProperty":                     (*generator).writeLockingProperty,
		"Lock":                                (*generator).writeLock,
		"RecursiveWithSearch":                 (*generator).writeRecursiveWithSearch,
		"Connect":                             (*generator).writeConnect,
		"JSON":                                (*generator).writeJSON,
		"Select":                              (*generator).writeSelect,
		"Copy":                                (*generator).writeCopy,
		"NextValueFor":                        (*generator).writeNextValueFor,
		"LikeProperty":                        (*generator).writeLikeProperty,
		"SequenceProperties":                  (*generator).writeSequenceProperties,
		"Credentials":                         (*generator).writeCredentials,
		"CopyParameter":                       (*generator).writeCopyParameter,
		"DeclareItem":                         (*generator).writeDeclareItem,
		"TsOrDsToDate":                        (*generator).writeTsOrDsToDate,
		"TimeToStr":                           (*generator).writeTimeToStr,
		"Show":                                (*generator).writeShow,
		"RenameIndex":                         (*generator).writeRenameIndex,
		"AlterIndex":                          (*generator).writeAlterIndex,
		"DropPrimaryKey":                      (*generator).writeDropPrimaryKey,
		"Introducer":                          (*generator).writeIntroducer,
		"MatchAgainst":                        (*generator).writeMatchAgainst,
		"AnalyzeWith":                         (*generator).writeAnalyzeWith,
		"UsingData":                           (*generator).writeUsingData,
		"AnalyzeColumns":                      (*generator).writeAnalyzeColumns,
		"AnalyzeHistogram":                    (*generator).writeAnalyzeHistogram,
		"OverflowTruncateBehavior":            (*generator).writeOverflowTruncate,
		"IndexTableHint":                      (*generator).writeIndexTableHint,
		"JSONExtractQuote":                    (*generator).writeJSONExtractQuote,
		"OnCondition":                         (*generator).writeOnCondition,
		"JSONValue":                           (*generator).writeJSONValue,
		"Initcap":                             (*generator).writeInitcap,
		"MatchRecognize":                      (*generator).writeMatchRecognize,
		"MatchRecognizeMeasure":               (*generator).writeMatchRecognizeMeasure,
		"First":                               (*generator).writeFirstOrLast,
		"Last":                                (*generator).writeFirstOrLast,
		"Refresh":                             (*generator).writeRefresh,
		"FunctionSpecification":               (*generator).writeFunctionSpecification,
		"IfBlock":                             (*generator).writeIfBlock,
		"CaseStatement":                       (*generator).writeCaseStatement,
		"WhileBlock":                          (*generator).writeWhileBlock,
		"LoopBlock":                           (*generator).writeLoopBlock,
		"RepeatBlock":                         (*generator).writeRepeatBlock,
		"Leave":                               (*generator).writeLeave,
		"Iterate":                             (*generator).writeIterate,
		"TimeStrToTime":                       (*generator).writeTimeStrToTime,
		"DateDiff":                            (*generator).writeDateDiff,
		"Encode":                              (*generator).writeEncodeDecode,
		"Decode":                              (*generator).writeEncodeDecode,
		"OpenJSONColumnDef":                   (*generator).writeOpenJSONColumnDef,
		"Union":                               (*generator).writeSetOperation,
		"Except":                              (*generator).writeSetOperation,
		"Intersect":                           (*generator).writeSetOperation,
		"With":                                (*generator).writeWith,
		"CTE":                                 (*generator).writeCTE,
		"TableAlias":                          (*generator).writeTableAlias,
		"From":                                (*generator).writeFrom,
		"Table":                               (*generator).writeTable,
		"Join":                                (*generator).writeJoin,
		"Lateral":                             (*generator).writeLateral,
		"Subquery":                            (*generator).writeSubquery,
		"Where":                               (*generator).writeWhere,
		"Group":                               (*generator).writeGroup,
		"Having":                              (*generator).writeHaving,
		"Order":                               (*generator).writeOrder,
		"Ordered":                             (*generator).writeOrdered,
		"Limit":                               (*generator).writeLimit,
		"Offset":                              (*generator).writeOffset,
		"Into":                                (*generator).writeInto,
		"Star":                                (*generator).writeStar,
		"VarMap":                              (*generator).writeVarMap,
		"Column":                              (*generator).writeColumn,
		"Identifier":                          (*generator).writeIdentifier,
		"Literal":                             (*generator).writeLiteral,
		"National":                            (*generator).writeNational,
		"RawString":                           (*generator).writeQuotedString,
		"ByteString":                          (*generator).writeQuotedString,
		"UnicodeString":                       (*generator).writeQuotedString,
		"HexString":                           (*generator).writeQuotedString,
		"BitString":                           (*generator).writeQuotedString,
		"Boolean":                             (*generator).writeBoolean,
		"Null":                                (*generator).writeNull,
		"Alias":                               (*generator).writeAlias,
		"Paren":                               (*generator).writeParen,
		"Case":                                (*generator).writeCase,
		"If":                                  (*generator).writeIf,
		"Cast":                                (*generator).writeCast,
		"TryCast":                             (*generator).writeCast,
		"DataType":                            (*generator).writeNullableDataType,
		"AnonymousAggFunc":                    (*generator).writeAggregateCombinator,
		"CombinedAggFunc":                     (*generator).writeAggregateCombinator,
		"ParameterizedAgg":                    (*generator).writeAggregateCombinator,
		"CombinedParameterizedAgg":            (*generator).writeAggregateCombinator,
		"Aliases":                             (*generator).writeAliases,
		"PseudoType":                          (*generator).writeNamedTypeWord,
		"ObjectIdentifier":                    (*generator).writeNamedTypeWord,
		"DataTypeParam":                       (*generator).writeChildThis,
		"Placeholder":                         (*generator).writePlaceholder,
		"Escape":                              (*generator).writeEscape,
		"Parameter":                           (*generator).writeParameter,
		"ColumnDef":                           (*generator).writeColumnDef,
		"Create":                              (*generator).writeCreate,
		"Block":                               (*generator).writeBlock,
		"StoredProcedure":                     (*generator).writeStoredProcedure,
		"EndStatement":                        (*generator).writeEndStatement,
		"Property":                            (*generator).writeProperty,
		"Properties":                          (*generator).writePropertyList,
		"Concat":                              (*generator).writeConcat,
		"Median":                              (*generator).writeMedian,
		"List":                                (*generator).writeList,
		"TsOrDsAdd":                           (*generator).writeTsOrDsAdd,
		"TsOrDsDiff":                          (*generator).writeTsOrDsDiff,
		"Alter":                               (*generator).writeAlter,
		"AlterDistStyle":                      (*generator).writeAlterDistStyle,
		"AlterSortKey":                        (*generator).writeAlterSortKey,
		"AlterRename":                         (*generator).writeAlterRename,
		"RenameColumn":                        (*generator).writeRenameColumn,
		"AddConstraint":                       (*generator).writeAddConstraint,
		"AddPartition":                        (*generator).writeAddPartition,
		"XMLNamespace":                        (*generator).writeXMLNamespace,
		"XMLTable":                            (*generator).writeXMLTable,
		"Comprehension":                       (*generator).writeComprehension,
		"AlterColumn":                         (*generator).writeAlterColumn,
		"ColumnConstraint":                    (*generator).writeColumnConstraint,
		"Reference":                           (*generator).writeReference,
		"Index":                               (*generator).writeIndex,
		"Hint":                                (*generator).writeHint,
		"PositionalColumn":                    (*generator).writePositionalColumn,
		"ExcludeColumnConstraint":             (*generator).writeExcludeConstraint,
		"WithOperator":                        (*generator).writeWithOperator,
		"Opclass":                             (*generator).writeOpclass,
		"ColumnPosition":                      (*generator).writeColumnPosition,
		"WithDataProperty":                    (*generator).writeWithDataProperty,
		"PartitionedOfProperty":               (*generator).writePartitionedOfProperty,
		"PartitionBoundSpec":                  (*generator).writePartitionBoundSpec,
		"Clone":                               (*generator).writeClone,
		"MacroOverloads":                      (*generator).writeMacroOverloads,
		"SplitPart":                           (*generator).writeSplitPart,
		"FileFormatProperty":                  (*generator).writeFileFormat,
		"TextImageOnProperty":                 (*generator).writeTextImageOnProperty,
		"EncodeProperty":                      (*generator).writeEncodeProperty,
		"DateAdd":                             (*generator).writeDateAdd,
		"DateSub":                             (*generator).writeDateSub,
		"DatetimeAdd":                         (*generator).writeDatetimeAdd,
		"DatetimeSub":                         (*generator).writeDatetimeSub,
		"TableSample":                         (*generator).writeTableSample,
		"WithinGroup":                         (*generator).writeWithinGroup,
		"RegexpReplace":                       (*generator).writeRegexpFlagged,
		"RegexpExtract":                       (*generator).writeRegexpFlagged,
		"RegexpExtractAll":                    (*generator).writeRegexpFlagged,
		"IgnoreNulls":                         (*generator).writeIgnoreNulls,
		"RespectNulls":                        (*generator).writeRespectNulls,
		"TriggerProperties":                   (*generator).writeTriggerProperties,
		"TriggerEvent":                        (*generator).writeTriggerEvent,
		"TriggerExecute":                      (*generator).writeTriggerExecute,
		"OutputParameter":                     (*generator).writeOutputParameter,
		"Throw":                               (*generator).writeThrow,
		"Goto":                                (*generator).writeTSQLControlFlow,
		"Label":                               (*generator).writeTSQLControlFlow,
		"Break":                               (*generator).writeTSQLControlFlow,
		"Continue":                            (*generator).writeTSQLControlFlow,
		"Raiserror":                           (*generator).writeTSQLRaiserror,
		"ExecuteAs":                           (*generator).writeTSQLExecuteAs,
		"Revert":                              (*generator).writeTSQLRevert,
		"Print":                               (*generator).writeTSQLPrint,
		"While":                               (*generator).writeTSQLWhile,
		"TryCatch":                            (*generator).writeTSQLTryCatch,
		"DeclareCursor":                       (*generator).writeTSQLDeclareCursor,
		"SetCursor":                           (*generator).writeTSQLSetCursor,
		"UpdateStatistics":                    (*generator).writeTSQLUpdateStatistics,
		"StatisticsSample":                    (*generator).writeTSQLStatisticsSample,
		"OpenCursor":                          (*generator).writeTSQLCursorAction,
		"FetchCursor":                         (*generator).writeTSQLFetchCursor,
		"CloseCursor":                         (*generator).writeTSQLCursorAction,
		"DeallocateCursor":                    (*generator).writeTSQLCursorAction,
		"CreateEventSession":                  (*generator).writeCreateEventSession,
		"AlterEventSession":                   (*generator).writeAlterEventSession,
		"DropEventSession":                    (*generator).writeDropEventSession,
		"EventSessionEvent":                   (*generator).writeEventSessionEvent,
		"EventSessionTarget":                  (*generator).writeEventSessionTarget,
		"EventSessionOption":                  (*generator).writeEventSessionOption,
		"Execute":                             (*generator).writeExecute,
		"ExecuteSql":                          (*generator).writeExecute,
		"MacroOverload":                       (*generator).writeMacroOverload,
		"AlterSet":                            (*generator).writeAlterSet,
		"Partition":                           (*generator).writePartition,
		"OnConflict":                          (*generator).writeOnConflict,
		"Pragma":                              (*generator).writePragma,
		"Comment":                             (*generator).writeComment,
		"Grant":                               (*generator).writeGrant,
		"Revoke":                              (*generator).writeGrant,
		"GrantPrivilege":                      (*generator).writeGrantPrivilege,
		"GrantPrincipal":                      (*generator).writeGrantPrincipal,
		"TruncateTable":                       (*generator).writeTruncate,
		"Use":                                 (*generator).writeUse,
		"Attach":                              (*generator).writeAttach,
		"Detach":                              (*generator).writeDetach,
		"AttachOption":                        (*generator).writeAttachOption,
		"Install":                             (*generator).writeInstall,
		"Command":                             (*generator).writeCommand,
		"Cache":                               (*generator).writeCache,
		"Uncache":                             (*generator).writeUncache,
		"Describe":                            (*generator).writeDescribe,
		"Analyze":                             (*generator).writeAnalyze,
		"LoadData":                            (*generator).writeLoadData,
		"Kwarg":                               (*generator).writeKwarg,
		"AnalyzeStatistics":                   (*generator).writeAnalyzeStatistics,
		"Transaction":                         (*generator).writeTransaction,
		"Commit":                              (*generator).writeTransaction,
		"Rollback":                            (*generator).writeTransaction,
		"WithTableHint":                       (*generator).writeTableHint,
		"UserDefinedFunction":                 (*generator).writeUserDefinedFunction,
		"Return":                              (*generator).writeReturn,
		"ReturnsProperty":                     (*generator).writeReturnsProperty,
		"LanguageProperty":                    (*generator).writeLanguageProperty,
		"StabilityProperty":                   (*generator).writeStabilityProperty,
		"StrictProperty":                      (*generator).writeStrictProperty,
		"CalledOnNullInputProperty":           (*generator).writeCalledOnNullInputProperty,
		"SqlReadWriteProperty":                (*generator).writeSqlReadWriteProperty,
		"SetConfigProperty":                   (*generator).writeSetConfigProperty,
		"Heredoc":                             (*generator).writeHeredoc,
		"Set":                                 (*generator).writeSet,
		"SetItem":                             (*generator).writeSetItem,
		"InOutColumnConstraint":               (*generator).writeInOutConstraint,
		"PrimaryKey":                          (*generator).writePrimaryKey,
		"ForeignKey":                          (*generator).writeForeignKey,
		"Constraint":                          (*generator).writeConstraint,
		"CheckColumnConstraint":               (*generator).writeCheckConstraint,
		"ComputedColumnConstraint":            (*generator).writeComputedConstraint,
		"GeneratedAsIdentityColumnConstraint": (*generator).writeGeneratedAsIdentity,
		"NotNullColumnConstraint":             (*generator).writeNotNullConstraint,
		"DefaultColumnConstraint":             (*generator).writeDefaultConstraint,
		"PrimaryKeyColumnConstraint":          (*generator).writePrimaryKeyConstraint,
		"UniqueColumnConstraint":              (*generator).writeUniqueConstraint,
		"AutoIncrementColumnConstraint":       (*generator).writeAutoIncrementConstraint,
		"CommentColumnConstraint":             (*generator).writeCommentConstraint,
		"CollateColumnConstraint":             (*generator).writeCollateConstraint,
		"Insert":                              (*generator).writeInsert,
		"Update":                              (*generator).writeUpdate,
		"Delete":                              (*generator).writeDelete,
		"Merge":                               (*generator).writeMerge,
		"Whens":                               (*generator).writeWhens,
		"When":                                (*generator).writeWhen,
		"Returning":                           (*generator).writeReturning,
		"Values":                              (*generator).writeValues,
		"Drop":                                (*generator).writeDrop,
		"Schema":                              (*generator).writeSchema,
		"Anonymous":                           (*generator).writeAnonymous,
		"In":                                  (*generator).writeIn,
		"Between":                             (*generator).writeBetween,
		"Dot":                                 (*generator).writeDot,
		"Distinct":                            (*generator).writeDistinct,
		"Array":                               (*generator).writeArray,
		"Window":                              (*generator).writeWindow,
		"Interval":                            (*generator).writeInterval,
		"Lambda":                              (*generator).writeLambda,
		"Struct":                              (*generator).writeStruct,
		"Unnest":                              (*generator).writeUnnest,
		"AtTimeZone":                          (*generator).writeAtTimeZone,
		"UnixToTime":                          (*generator).writeUnixToTime,
		"JSONPath":                            (*generator).writeJSONPath,
		"JSONKeyValue":                        (*generator).writeJSONKeyValue,
		"Pivot":                               (*generator).writePivot,
		"Space":                               (*generator).writeSpace,
		"Version":                             (*generator).writeVersion,
		"HistoricalData":                      (*generator).writeHistoricalData,
		"TimeseriesKey":                       (*generator).writeTimeseriesKey,
		"Directory":                           (*generator).writeDirectory,
		"OnCommitProperty":                    (*generator).writeOnCommitProperty,
		"CompressColumnConstraint":            (*generator).writeCompressConstraint,
		"CaseSpecificColumnConstraint":        (*generator).writeCaseSpecificConstraint,
		"RowFormatDelimitedProperty":          (*generator).writeRowFormatDelimited,
		"Tuple":                               (*generator).writeTuple,
		"ToMap":                               (*generator).writeToMap,
		"GroupConcat":                         (*generator).writeGroupConcat,
		"GroupingSets":                        (*generator).writeGrouping,
		"Cube":                                (*generator).writeGrouping,
		"Rollup":                              (*generator).writeGrouping,
		"ForClause":                           (*generator).writeForClause,
		"QueryOption":                         (*generator).writeQueryOption,
		"XMLKeyValueOption":                   (*generator).writeXMLKeyValueOption,
		"JSONExtract":                         (*generator).writeJSONExtractOp,
		"JSONExtractScalar":                   (*generator).writeJSONExtractOp,
		"PropertyEQ":                          (*generator).writePropertyEQ,
		"Filter":                              (*generator).writeFilter,
		"Extract":                             (*generator).writeSyntaxFunction,
		"Trim":                                (*generator).writeSyntaxFunction,
		"Substring":                           (*generator).writeSyntaxFunction,
		"StrPosition":                         (*generator).writeSyntaxFunction,
		"IntervalSpan":                        (*generator).writeIntervalSpan,
		"Var":                                 (*generator).writeVar,
		"WindowSpec":                          (*generator).writeWindowSpec,
		"Bracket":                             (*generator).writeBracket,
		"Slice":                               (*generator).writeSlice,
		"All":                                 (*generator).writeQuantifier,
		"Any":                                 (*generator).writeQuantifier,
		"Like":                                (*generator).writeLike,
		"ILike":                               (*generator).writeLike,
		"Is":                                  (*generator).writeIs,
	}
}

func (g *generator) writeChildThis(e *Expression) string { return g.child(e, "this") }

// eliminateDistinctOn rewrites a `SELECT DISTINCT ON (cols) ...` into a
// `ROW_NUMBER()`-windowed subquery, for a dialect with no `DISTINCT ON` of
// its own: `SELECT <cols>, ROW_NUMBER() OVER (PARTITION BY <on> ORDER BY
// ...) AS _row_number FROM (<original, minus DISTINCT>) WHERE _row_number =
// 1`, mirroring the reference's own `eliminate_distinct_on` preprocessing
// transform. Returns nil where `e` is not a DISTINCT ON select at all, so
// the caller's ordinary rendering runs unchanged.
func eliminateDistinctOn(e *Expression) *Expression {
	distinct, _ := e.Args["distinct"].(*Expression)
	if distinct == nil {
		return nil
	}
	on, _ := distinct.Args["on"].(*Expression)
	if on == nil || on.Class != "Tuple" {
		return nil
	}
	distinctCols, _ := on.Args["expressions"].([]*Expression)

	sel := e.Copy()
	sel.Set("distinct", nil)

	order, _ := sel.Args["order"].(*Expression)
	if order != nil {
		sel.Set("order", nil)
	} else {
		order = New("Order", Arg{"expressions", distinctCols})
	}
	window := New("Window",
		Arg{"this", New("RowNumber")},
		Arg{"partition_by", distinctCols},
		Arg{"order", order},
		Arg{"spec", nil},
		Arg{"alias", nil},
		Arg{"over", "OVER"},
		Arg{"first", nil},
	)

	selects, _ := sel.Args["expressions"].([]*Expression)
	rowNumberAlias := uniqueSelectName(selects, "_row_number")
	windowAlias := New("Alias", Arg{"this", window},
		Arg{"alias", New("Identifier", Arg{"this", rowNumberAlias}, Arg{"quoted", false})})

	outerSelects := make([]*Expression, 0, len(selects))
	// A STAR leaves the inner list UNCHANGED -- the reference only replaces
	// the outer one and stops looking, so a star reached partway through
	// still means the earlier items were aliased for nothing a caller ever
	// reads back; copying `selects` up front and overwriting only what the
	// loop actually finishes is what keeps that faithful.
	innerSelects := append([]*Expression{}, selects...)
	taken := map[string]bool{rowNumberAlias: true}
	star := false
	for i, item := range selects {
		if item.Class == "Star" {
			star = true
			break
		}
		var name string
		if item.Class == "Alias" {
			if aliasID, _ := item.Args["alias"].(*Expression); aliasID != nil {
				name = aliasID.Name()
			}
			innerSelects[i] = item
		} else {
			name = item.Name()
			if name == "" || taken[name] {
				name = uniqueSelectName(selects, orDefault(name, "_col"))
			}
			innerSelects[i] = New("Alias", Arg{"this", item},
				Arg{"alias", New("Identifier", Arg{"this", name}, Arg{"quoted", false})})
		}
		taken[name] = true
		outerSelects = append(outerSelects,
			New("Column", Arg{"this", New("Identifier", Arg{"this", name}, Arg{"quoted", false})}))
	}
	if star {
		outerSelects = []*Expression{New("Star")}
	}
	sel.Set("expressions", append(innerSelects, windowAlias))

	subquery := New("Subquery", Arg{"this", sel},
		Arg{"alias", New("TableAlias", Arg{"this",
			New("Identifier", Arg{"this", "_t"}, Arg{"quoted", false})})})

	return New("Select",
		Arg{"expressions", outerSelects},
		Arg{"from_", New("From", Arg{"this", subquery})},
		Arg{"where", New("Where", Arg{"this", New("EQ",
			Arg{"this", New("Column", Arg{"this", New("Identifier",
				Arg{"this", rowNumberAlias}, Arg{"quoted", false})})},
			Arg{"expression", New("Literal", Arg{"this", "1"}, Arg{"is_string", false})},
		)})},
	)
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// uniqueSelectName is the reference's `find_new_name`: the given name if
// nothing already in the select list is named that, else the name with an
// incrementing suffix.
func uniqueSelectName(selects []*Expression, want string) string {
	taken := map[string]bool{}
	for _, s := range selects {
		if s.Class == "Alias" {
			if aliasID, _ := s.Args["alias"].(*Expression); aliasID != nil {
				taken[aliasID.Name()] = true
			}
		} else {
			taken[s.Name()] = true
		}
	}
	if !taken[want] {
		return want
	}
	for i := 2; ; i++ {
		candidate := want + "_" + strconv.Itoa(i)
		if !taken[candidate] {
			return candidate
		}
	}
}

// selectOperationModifiers writes MySQL's select qualifiers. They stand
// after DISTINCT and before the columns, separated by spaces.
func (g *generator) selectOperationModifiers(e *Expression) string {
	mods, _ := e.Args["operation_modifiers"].([]*Expression)
	if len(mods) == 0 {
		return ""
	}
	names := make([]string, len(mods))
	for i, mod := range mods {
		names[i] = g.node(mod)
	}
	return strings.Join(names, " ")
}

func (g *generator) writeSelect(e *Expression) string {
	if g.tables.EliminatesDistinctOn {
		if rewritten := eliminateDistinctOn(e); rewritten != nil {
			return g.node(rewritten)
		}
	}
	parts := []string{"SELECT"}
	add := func(s string) {
		// A clause that brings its OWN leading separator is joined without a
		// second one. The reference's writers return `" FETCH ..."` with the
		// space attached, and the templates are recorded as the reference
		// returns them, so trimming here is what keeps the two models -- its
		// separator-carrying one and this one's join-with-a-space -- agreeing.
		s = strings.TrimLeft(s, " ")
		if s != "" {
			parts = append(parts, s)
		}
	}

	// What the engine is told about HOW to run the query, before anything
	// about what it selects.
	add(g.child(e, "hint"))
	add(g.child(e, "distinct"))

	// T-SQL says TOP here; every other dialect says LIMIT at the end. The
	// tree is the same either way, which is the point: the guard rewrites one
	// node and the dialect decides where it lands.
	limit, _ := e.Args["limit"].(*Expression)
	// A FETCH lands in the same slot as a LIMIT but is not one: T-SQL writes
	// a limit as TOP and a fetch where it stands, and writing the fetch as
	// TOP left the count behind -- `SELECT TOP  *`. A LIMIT written as TOP
	// is fully spent here -- the reference pops it off before anything
	// later even looks -- so the LIMIT/FETCH conversion below never sees it.
	if limit != nil && limit.Class == "Limit" && g.tables.LimitIsTop {
		add(g.writeLimitWord(limit, "TOP "))
		limit = nil
	}
	// Some dialects convert whichever of LIMIT/FETCH the tree holds into the
	// other at generation time -- Redshift always writes LIMIT even for a
	// statement it read as FETCH FIRST ... ROWS ONLY, and Oracle the other
	// way. "FETCH FIRST ROWS ONLY" with no count names one row by the SQL
	// standard, so a missing count becomes a literal 1, not a bare LIMIT.
	if limit != nil {
		switch {
		case g.tables.LimitFetch == "LIMIT" && limit.Class == "Fetch":
			count, _ := limit.Args["count"].(*Expression)
			if count == nil {
				count = New("Literal", Arg{"this", "1"}, Arg{"is_string", false})
			}
			limit = New("Limit", Arg{"expression", count})
		case g.tables.LimitFetch == "FETCH" && limit.Class == "Limit":
			count, _ := limit.Args["expression"].(*Expression)
			limit = New("Fetch", Arg{"direction", "FIRST"}, Arg{"count", count})
		}
	}

	add(g.selectOperationModifiers(e))
	add(g.list(e))
	// Redshift drops named columns from the select list with EXCLUDE. The
	// parentheses are always written, whether or not they were read.
	if cols, _ := e.Args["exclude"].([]*Expression); len(cols) > 0 {
		names := make([]string, len(cols))
		for i, col := range cols {
			names[i] = g.node(col)
		}
		add("EXCLUDE (" + strings.Join(names, ", ") + ")")
	}
	add(g.child(e, "into"))
	add(g.child(e, "from_"))

	// A comma join writes its own comma, so it is appended rather than spaced:
	// `FROM a, b`, not `FROM a , b`.
	joins, _ := e.Args["joins"].([]*Expression)
	for _, j := range joins {
		s := g.node(j)
		if strings.HasPrefix(s, ",") && len(parts) > 0 {
			parts[len(parts)-1] += s
			continue
		}
		add(s)
	}

	add(g.child(e, "match"))
	add(g.child(e, "where"))
	add(g.child(e, "connect"))
	add(g.child(e, "group"))
	add(g.child(e, "having"))
	// Hive's three reducer clauses sit between HAVING and ORDER BY, in the
	// reference's own order.
	add(g.child(e, "cluster"))
	add(g.child(e, "distribute"))
	add(g.child(e, "sort"))
	// The WINDOW clause comes BEFORE the QUALIFY that refers to its names,
	// and both before ORDER BY -- the reference's AFTER_HAVING modifiers.
	windows, _ := e.Args["windows"].([]*Expression)
	if len(windows) > 0 {
		names := make([]string, 0, len(windows))
		for _, w := range windows {
			names = append(names, g.node(w))
		}
		add("WINDOW " + strings.Join(names, ", "))
	}
	add(g.child(e, "qualify"))
	add(g.child(e, "order"))

	// A FETCH is written AFTER the offset where a LIMIT is written before it:
	// `OFFSET 5 FETCH NEXT 1 ROWS ONLY` but `LIMIT 1 OFFSET 2`. Both live in
	// the same slot, so it is the CLASS that decides, not the slot. Presto
	// writes the pair the other way around from everyone else here --
	// `OFFSET 1 LIMIT 1` -- its own offset_limit_modifiers override.
	limitBeforeOffset := limit != nil && !g.tables.LimitIsTop && limit.Class != "Fetch"
	if limitBeforeOffset && !isPrestoFamily(g.dialect) {
		add(g.node(limit))
	}
	add(g.child(e, "offset"))
	if limitBeforeOffset && isPrestoFamily(g.dialect) {
		add(g.node(limit))
	}
	// A FETCH is written here whatever the dialect does with a LIMIT: T-SQL
	// writes a limit as TOP and has no other place to put it, but it writes a
	// fetch at the end like everyone else.
	if limit != nil && limit.Class == "Fetch" {
		add(g.node(limit))
	}
	// A sample hanging off the QUERY rather than a table is the same node
	// under a different word: DuckDB says USING SAMPLE here and TABLESAMPLE
	// there. Both words are probed, and the template carries the other one.
	if sample := g.child(e, "sample"); sample != "" {
		if g.tables.SelectSampleWord != "" && g.tables.TableSampleWord != "" {
			sample = strings.Replace(sample,
				g.tables.TableSampleWord, g.tables.SelectSampleWord, 1)
		}
		add(sample)
	}
	// A LATERAL VIEW is a clause of the query, and there may be several.
	laterals, _ := e.Args["laterals"].([]*Expression)
	for _, lateral := range laterals {
		add(g.node(lateral))
	}
	// T-SQL's OPTION (...) sits after the query's own clauses and before
	// FOR XML / FOR JSON, which is the reference's own order.
	add(g.writeQueryHintOptions(e))
	// FOR XML / FOR JSON / FOR BROWSE comes after the query's own clauses.
	add(g.child(e, "for_"))
	// Row locking comes last, and there may be more than one of them.
	locks, _ := e.Args["locks"].([]*Expression)
	for _, lock := range locks {
		add(g.node(lock))
	}

	return g.withPrefix(e, strings.Join(parts, " "))
}

// withPrefix puts a WITH clause in front of whatever it qualifies -- a query,
// or a statement that CHANGES something: `WITH a AS (...) UPDATE a SET c = 1`
// reads through the CTE and writes through it too.
func (g *generator) withPrefix(e *Expression, body string) string {
	with := g.child(e, "with_")
	if with == "" {
		return body
	}
	return with + " " + body
}

func (g *generator) writeSetOperation(e *Expression) string {
	word := strings.ToUpper(e.Class)
	// The word the dialect assumes is left unsaid; the other is written.
	assumed := g.tables.SetOpDistinctByDefault[e.Class]
	distinct, given := e.Args["distinct"].(bool)
	switch said := map[bool]string{true: "DISTINCT", false: "ALL"}[distinct]; {
	case !given && assumed == "":
		return g.fail(e.Class + " that says neither DISTINCT nor ALL in a dialect that needs one")
	case given && said != assumed:
		word += " " + said
	}
	if e.Args["by_name"] == true {
		word += " BY NAME"
	}
	parts := []string{g.child(e, "this"), word, g.child(e, "expression")}
	for _, key := range []string{"order", "limit", "offset"} {
		if s := g.child(e, key); s != "" {
			parts = append(parts, s)
		}
	}
	return g.withPrefix(e, strings.Join(parts, " "))
}

func (g *generator) writeWith(e *Expression) string {
	// SEARCH and CYCLE stand AFTER the whole CTE list, not after the one
	// recursive CTE they describe -- the same way a UNION's own modifiers
	// stand after every side of it rather than beside the one they came
	// from reading.
	search := ""
	if s := g.child(e, "search"); s != "" {
		search = " " + s
	}
	udfs := ""
	if items, _ := e.Args["udfs"].([]*Expression); len(items) > 0 {
		parts := make([]string, 0, len(items))
		for _, item := range items {
			parts = append(parts, g.node(item))
		}
		udfs = "WITH " + strings.Join(parts, ", ")
	}
	ctes := ""
	if list := g.list(e); list != "" {
		ctes = "WITH " + list + search
		if recursive, _ := e.Args["recursive"].(bool); recursive {
			ctes = "WITH RECURSIVE " + list + search
		}
	}
	if udfs != "" && ctes != "" {
		return udfs + " " + ctes
	}
	return udfs + ctes
}

func (g *generator) writeCTE(e *Expression) string {
	alias := g.child(e, "alias")
	g.qualifyDerivedOutputs(e)
	// DuckDB names a RECURSIVE CTE's dedup key between the alias and AS:
	// `tbl(a, b) USING KEY (a) AS (...)`.
	if keys, _ := e.Args["key_expressions"].([]*Expression); len(keys) > 0 {
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, g.node(k))
		}
		alias += " USING KEY (" + strings.Join(parts, ", ") + ")"
	}
	materialized := ""
	switch m := e.Args["materialized"].(type) {
	case bool:
		if m {
			materialized = "MATERIALIZED "
		} else {
			materialized = "NOT MATERIALIZED "
		}
	}
	return alias + " AS " + materialized + "(" + g.child(e, "this") + ")"
}

func (g *generator) writeFrom(e *Expression) string { return "FROM " + g.child(e, "this") }

func (g *generator) writeTable(e *Expression) string {
	var out string
	if rows, _ := e.Args["rows_from"].([]*Expression); len(rows) > 0 {
		parts := make([]string, 0, len(rows))
		for _, row := range rows {
			parts = append(parts, g.node(row))
		}
		out = "ROWS FROM (" + strings.Join(parts, ", ") + ")"
	} else {
		parts := []string{}
		for _, key := range []string{"catalog", "db", "this"} {
			// T-SQL's `a..b` records db as the EMPTY STRING, not absent -- the
			// skipped part still needs its dot, or a name meant to be qualified
			// three ways reads back qualified only two.
			if s, isStr := e.Args[key].(string); isStr && key != "this" {
				parts = append(parts, s)
				continue
			}
			if s := g.child(e, key); s != "" {
				parts = append(parts, s)
			}
		}
		out = strings.Join(parts, ".")
		// PostgreSQL's ONLY says not to read the tables that inherit from this
		// one; it stands in front of the name.
		if e.Args["only"] == true {
			out = "ONLY " + out
		}
	}
	// WITH ORDINALITY numbers the rows a table function returns, and it takes
	// the ALIAS with it: the words go where the alias would, and the alias
	// follows them. `F(x) WITH ORDINALITY AS t(a, b)` names both the rows and
	// the number.
	ordinality := e.Args["ordinality"] == true
	alias := g.child(e, "alias")
	if alias != "" && !ordinality {
		out += " AS " + alias
	}
	// The temporal clause comes before the alias, as it does in the text.
	if version := g.child(e, "version"); version != "" {
		parts := strings.SplitN(out, " AS ", 2)
		if len(parts) == 2 {
			out = parts[0] + " " + version + " AS " + parts[1]
		} else {
			out += " " + version
		}
	}
	// And `AT (VERSION => 3)` says the same as a temporal clause the other
	// way round, AFTER the alias rather than before it.
	if when := g.child(e, "when"); when != "" {
		out += " " + when
	}
	// The partition names WHICH partition is written, and hangs off the table
	// because it is part of naming the target.
	if partition := g.child(e, "partition"); partition != "" {
		out += " " + partition
	}
	// The locking hints come after the alias too. Every dialect but T-SQL
	// DROPS them: a hint is advice about how to READ rather than part of what
	// is read, and losing one only ever makes the read stricter -- which is
	// why they are dropped here rather than refused.
	if hints, _ := e.Args["hints"].([]*Expression); len(hints) > 0 && g.tables.TableHintsWritten {
		for _, hint := range hints {
			out += " " + g.node(hint)
		}
	}
	// TABLESAMPLE hangs off the table, after the alias. Its own template
	// carries the space in front of it, the way the reference returns it.
	out += g.child(e, "sample")
	// Then the pivots, in the order they were written, each carrying its own
	// leading space too.
	pivots, _ := e.Args["pivots"].([]*Expression)
	for _, pivot := range pivots {
		out += g.node(pivot)
	}
	out += g.joins(e)
	// A LATERAL VIEW inside a parenthesised FROM item hangs off the TABLE
	// the joins hang off, the same as outside them it hangs off the SELECT.
	if laterals, _ := e.Args["laterals"].([]*Expression); len(laterals) > 0 {
		for _, lateral := range laterals {
			out += " " + g.node(lateral)
		}
	}
	if ordinality {
		out += " WITH ORDINALITY"
		if alias != "" {
			out += " AS " + alias
		}
	}
	return out
}

// joins writes the joins hanging off a FROM item. Inside a parenthesised item
// they belong to the table or subquery itself rather than to a Select, which
// is the one place a join does not live on the query. A comma join writes its
// own comma and is appended rather than spaced.
func (g *generator) joins(e *Expression) string {
	joins, _ := e.Args["joins"].([]*Expression)
	out := ""
	for _, j := range joins {
		s := g.node(j)
		if strings.HasPrefix(s, ",") {
			out += s
			continue
		}
		out += " " + s
	}
	return out
}

func (g *generator) writeJoin(e *Expression) string {
	this := g.child(e, "this")
	// An APPLY writes its own words and is the whole join. A plain LATERAL is
	// not: it goes where a table goes, so the comma or the JOIN and its ON
	// are still the enclosing join's to write.
	if inner, _ := e.Args["this"].(*Expression); inner != nil && inner.Class == "Lateral" {
		if _, apply := inner.Args["cross_apply"].(bool); apply {
			return this
		}
	}
	words := []string{}
	// The METHOD comes first: NATURAL says HOW the rows are matched, and the
	// side and kind say which of them are kept.
	for _, key := range []string{"method", "global_", "side", "kind"} {
		if s, ok := e.Args[key].(string); ok && s != "" {
			words = append(words, s)
		}
	}
	// A hint says how the engine should do the join. A dialect that names
	// none writes none: the reference drops the word rather than writing one
	// the target does not have.
	if hint, ok := e.Args["hint"].(string); ok && hint != "" && len(g.tables.JoinHints) > 0 {
		words = append(words, hint)
	}
	usingColumns, _ := e.Args["using"].([]*Expression)
	if len(words) == 0 && len(usingColumns) == 0 {
		if _, hasOn := e.Args["on"].(*Expression); !hasOn {
			// A comma join over an UNNEST is written as an explicit JOIN in
			// the dialects that need one: the comma form does not bind the
			// unnested rows to the row they came from, so `ON TRUE` says
			// what the comma left unsaid.
			if inner, _ := e.Args["this"].(*Expression); inner != nil && inner.Class == "Unnest" &&
				g.tables.CommaUnnestJoins {
				return "JOIN " + this + " ON TRUE"
			}
			return ", " + this
		}
	}
	// STRAIGHT_JOIN carries its own JOIN and takes no second one.
	if len(words) == 1 && words[0] == "STRAIGHT_JOIN" {
		words = append(words, this)
	} else {
		words = append(words, "JOIN", this)
	}
	// The ON operand is a condition, same as WHERE's, and a boolean literal
	// there picks its condition spelling rather than its value one. Unlike
	// WHERE and HAVING, the reference does not coerce a bare non-boolean
	// value at ON's own top level -- only nested under And/Or/Not, which
	// spell() already covers.
	if onExpr, _ := e.Args["on"].(*Expression); onExpr != nil {
		g.markCondition(onExpr)
	}
	if on := g.child(e, "on"); on != "" {
		words = append(words, "ON", on)
	}
	if len(usingColumns) > 0 {
		names := make([]string, 0, len(usingColumns))
		for _, column := range usingColumns {
			names = append(names, g.node(column))
		}
		words = append(words, "USING ("+strings.Join(names, ", ")+")")
	}
	return strings.Join(words, " ")
}

func (g *generator) writeLateral(e *Expression) string {
	// One node, three spellings, told apart by which of its arguments are
	// filled. APPLY sets cross_apply and leaves view off; LATERAL VIEW sets
	// view; a plain LATERAL sets neither.
	if _, apply := e.Args["cross_apply"].(bool); apply {
		word := "OUTER APPLY "
		if e.Args["cross_apply"] == true {
			word = "CROSS APPLY "
		}
		this := g.child(e, "this")
		if alias := g.child(e, "alias"); alias != "" {
			return word + this + " AS " + alias
		}
		return word + this
	}
	if view, _ := e.Args["view"].(bool); view {
		out := "LATERAL VIEW "
		if outer, _ := e.Args["outer"].(bool); outer {
			out += "OUTER "
		}
		out += g.child(e, "this")
		// The alias is always PRESENT on a view and empty when the statement
		// named nothing. It is spelled here rather than by the table-alias
		// writer: a view names its columns `t AS a, b`, where a table would
		// have written `t(a, b)`.
		if alias, _ := e.Args["alias"].(*Expression); alias != nil {
			if name, _ := alias.Args["this"].(*Expression); name != nil {
				out += " " + g.node(name)
			}
			columns, _ := alias.Args["columns"].([]*Expression)
			if len(columns) > 0 {
				names := make([]string, 0, len(columns))
				for _, column := range columns {
					names = append(names, g.node(column))
				}
				out += " AS " + strings.Join(names, ", ")
			}
		}
		return out
	}
	out := "LATERAL " + g.child(e, "this")
	// The ordinality goes between the relation and the alias, as it does on
	// a table: the words say the rows are numbered and the alias names both
	// the values and the number.
	if e.Args["ordinality"] == true {
		out += " WITH ORDINALITY"
	}
	if alias := g.child(e, "alias"); alias != "" {
		out += " AS " + alias
	}
	return out
}

func (g *generator) writeSubquery(e *Expression) string {
	g.qualifyDerivedOutputs(e)
	// The parentheses wrap what the subquery IS; a join hanging off it comes
	// after them, the same way it comes after a table.
	out := "(" + g.child(e, "this") + ")"
	// The ALIAS names the subquery and the joins come after it, exactly as
	// they do for a table. Writing the joins first produced
	// `((A), A AS A AS A)` from `((A) A, A A)` -- the alias pushed past the
	// comma onto the joined table, which already had one.
	if alias := g.child(e, "alias"); alias != "" {
		out += " AS " + alias
	}
	// And so does a SAMPLE, which says how much of it is read. Dropping it
	// would read all of the rows where the statement asked for some.
	if sample, _ := e.Args["sample"].(*Expression); sample != nil {
		// The sample carries its own leading space, as the pivots do.
		out += g.node(sample)
	}
	// A pivot hangs off a subquery the same way it hangs off a table, and
	// carries its own leading space.
	pivots, _ := e.Args["pivots"].([]*Expression)
	for _, pivot := range pivots {
		out += g.node(pivot)
	}
	out += g.joins(e)
	// A subquery takes the same modifiers a query does, and they go
	// OUTSIDE the parentheses: `(SELECT 1) ORDER BY x LIMIT 1` orders
	// the subquery, not the SELECT inside it, and the two are
	// different trees for what an engine runs the same way.
	for _, key := range []string{"order", "limit", "offset"} {
		if s := g.child(e, key); s != "" {
			out += " " + s
		}
	}
	return out
}

func (g *generator) writeWhere(e *Expression) string {
	// The WHERE operand is a condition: a boolean there picks its condition
	// spelling, and a dialect with no boolean type compares anything else
	// into one.
	g.requireCondition(e, "this")
	return "WHERE " + g.child(e, "this")
}
func (g *generator) writeHaving(e *Expression) string {
	// Same condition treatment as WHERE's operand.
	g.requireCondition(e, "this")
	return "HAVING " + g.child(e, "this")
}

// writeInto keeps the table KIND that sits before the name: `INTO UNLOGGED foo`.
func (g *generator) writeInto(e *Expression) string {
	out := "INTO "
	// The KIND of table written into, where the dialect names one. T-SQL says
	// it in the NAME instead, and the name writes it itself -- so the word is
	// written only where the name does not already carry the mark.
	target, _ := e.Args["this"].(*Expression)
	if temporary, _ := e.Args["temporary"].(bool); temporary &&
		!namesATemporaryTable(target) {
		out += "TEMPORARY "
	}
	if unlogged, _ := e.Args["unlogged"].(bool); unlogged && g.tables.WritesIntoUnlogged {
		out += "UNLOGGED "
	}
	return out + g.child(e, "this")
}

func (g *generator) writeGroup(e *Expression) string {
	// The leading space is the SEPARATOR, carried the way the reference
	// carries it -- `g.sql(group)` there is " GROUP BY b". A query's clause
	// joiner trims it back off; the statement-level PIVOT template does not,
	// and without it wrote `USING SUM(x)GROUP BY y`.
	//
	// The plain columns first, then each grouping in the order the reference
	// writes them, whatever order they were written in.
	parts := []string{}
	if plain := g.list(e); plain != "" {
		parts = append(parts, plain)
	}
	for _, key := range []string{"grouping_sets", "cube", "rollup"} {
		items, _ := e.Args[key].([]*Expression)
		for _, item := range items {
			parts = append(parts, g.node(item))
		}
	}
	// ALL and DISTINCT are a prefix. Either can stand alone, and either can
	// stand in front of CUBE / ROLLUP. An absent flag is neither word.
	all, flagged := e.Args["all"].(bool)
	switch {
	case flagged && all && len(parts) == 0:
		return " GROUP BY ALL"
	case flagged && all:
		return " GROUP BY ALL " + strings.Join(parts, ", ")
	case flagged && len(parts) == 0:
		return " GROUP BY DISTINCT"
	case flagged:
		return " GROUP BY DISTINCT " + strings.Join(parts, ", ")
	}
	if len(parts) == 0 {
		return g.fail("GROUP BY with nothing to group by")
	}
	return " GROUP BY " + strings.Join(parts, ", ")
}

// writeStar writes `*` and what may follow it: EXCEPT drops columns, REPLACE
// swaps them. Both are lists on the Star itself.
func (g *generator) writeStar(e *Expression) string {
	out := "*"
	for _, part := range []struct{ key, word string }{
		// DuckDB writes EXCLUDE where everyone else writes EXCEPT; both words
		// are read everywhere, so the writer has to be told which to use.
		{"except_", g.tables.StarExceptWord}, {"replace", "REPLACE"}, {"rename", "RENAME"},
	} {
		items, _ := e.Args[part.key].([]*Expression)
		if len(items) == 0 {
			continue
		}
		names := make([]string, 0, len(items))
		for _, item := range items {
			names = append(names, g.node(item))
		}
		out += " " + part.word + " (" + strings.Join(names, ", ") + ")"
	}
	return out
}

// writeVarMap is the Hive/Spark family's bare MAP(...) (see buildVarMap):
// the reference's var_map_sql zips the keys Array and the values Array back
// into one flat, interleaved argument list rather than writing either array
// out whole -- `MAP(1, 'a', 2, 'b')`, not `MAP(ARRAY(1, 2), ARRAY('a', 'b'))`.
// A VarMap whose keys or values is not an Array is not one this port builds,
// so that shape is refused rather than guessed at.
func (g *generator) writeVarMap(e *Expression) string {
	keys, _ := e.Args["keys"].(*Expression)
	values, _ := e.Args["values"].(*Expression)
	if keys == nil || keys.Class != "Array" || values == nil || values.Class != "Array" {
		return g.fail(e.Class + " over arguments that are not arrays")
	}
	keyItems, _ := keys.Args["expressions"].([]*Expression)
	valueItems, _ := values.Args["expressions"].([]*Expression)
	if len(keyItems) != len(valueItems) {
		return g.fail(e.Class + " with mismatched key and value counts")
	}
	parts := make([]string, len(keyItems))
	for i := range keyItems {
		parts[i] = g.node(keyItems[i]) + ", " + g.node(valueItems[i])
	}
	return "MAP(" + strings.Join(parts, ", ") + ")"
}

// writeToMap writes DuckDB's map literal: the word, then the struct it holds
// written with braces rather than as a struct.
func (g *generator) writeToMap(e *Expression) string {
	inner, _ := e.Args["this"].(*Expression)
	if inner == nil {
		return g.fail(e.Class)
	}
	// Materialize's own MAP(SELECT ...) wraps a whole query, unwrapped by
	// anything below -- it never reaches a Struct at all.
	if g.dialect == "materialize" && inner.Class == "Select" {
		return "MAP(" + g.node(inner) + ")"
	}
	if inner.Class != "Struct" {
		return g.fail(e.Class)
	}
	items, _ := inner.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		// The entries are spelled here rather than by the PropertyEQ writer,
		// which names a struct FIELD and would quote a numeric key into a
		// string and lose an array one entirely.
		key, _ := item.Args["this"].(*Expression)
		value, _ := item.Args["expression"].(*Expression)
		if key == nil || value == nil {
			return g.fail(e.Class + " with an entry that is not a pair")
		}
		if g.dialect == "materialize" {
			parts = append(parts, g.node(key)+" => "+g.node(value))
		} else {
			parts = append(parts, g.node(key)+": "+g.node(value))
		}
	}
	if g.dialect == "materialize" {
		return "MAP[" + strings.Join(parts, ", ") + "]"
	}
	return "MAP {" + strings.Join(parts, ", ") + "}"
}

// writeTuple writes a row. The template table has one for a tuple that HOLDS
// something, and the empty `()` -- the grouping that groups everything -- has
// no members for a template keyed on them to match.
func (g *generator) writeTuple(e *Expression) string {
	return "(" + g.list(e) + ")"
}

// A grouping writes its name and its members: `CUBE (a, b)`, and the empty
// `GROUPING SETS ()` writes its parentheses with nothing between them.
func (g *generator) writeGrouping(e *Expression) string {
	// Registered for these three classes and no others, so there is no fourth
	// case to fall through to.
	word := map[string]string{
		"GroupingSets": "GROUPING SETS", "Cube": "CUBE", "Rollup": "ROLLUP",
	}[e.Class]
	return word + " (" + g.list(e) + ")"
}

func (g *generator) writeOrder(e *Expression) string {
	// As a query clause the Order stands alone; inside a call it wraps the
	// argument it follows, and that argument is written before the keyword.
	if this := g.child(e, "this"); this != "" {
		return this + " ORDER BY " + g.list(e)
	}
	// An ordering that IS a call's argument keeps the leading space the
	// reference's own clause carries: `RANK( ORDER BY foo)`, one space after
	// the parenthesis. Nothing on the node says so -- it is the POSITION,
	// which the writer already knows.
	if g.inCallArgs {
		return " ORDER BY " + g.list(e)
	}
	return "ORDER BY " + g.list(e)
}

func (g *generator) writeOrdered(e *Expression) string {
	this := g.child(e, "this")
	// A direction that was written is written back; one that was not stays
	// unwritten, so `ORDER BY x` and `ORDER BY x ASC` stay distinct.
	desc := false
	switch e.Args["desc"] {
	case true:
		desc = true
		this += " DESC"
	case false:
		this += " ASC"
	}
	// NULLS FIRST/LAST is written only when it DIFFERS from where this dialect
	// puts nulls by default for that direction -- otherwise the clause says
	// nothing and the reference leaves it out. T-SQL has no clause at all.
	if !g.tables.WritesNullsOrdering {
		return this
	}
	nullsFirst, ok := e.Args["nulls_first"].(bool)
	if !ok || nullsFirst == g.defaultNullsFirst(desc) {
		return this
	}
	if nullsFirst {
		return this + " NULLS FIRST"
	}
	return this + " NULLS LAST"
}

// defaultNullsFirst is where this dialect puts nulls when the statement does
// not say -- probed per direction rather than derived, since deriving it a
// second time here got Databricks wrong.
func (g *generator) defaultNullsFirst(desc bool) bool {
	if desc {
		return g.tables.DefaultNullsFirstDesc
	}
	return g.tables.DefaultNullsFirstAsc
}

func (g *generator) writeLimit(e *Expression) string { return g.writeLimitWord(e, "LIMIT ") }

// writeLimitWord is the same node under either spelling: TOP in front of the
// projections, LIMIT after the query.
func (g *generator) writeLimitWord(e *Expression, word string) string {
	if g.tables.LimitOnlyLiterals {
		e = g.simplifyLimitOffsetArg(e, "expression")
	}
	count := g.child(e, "expression")
	// T-SQL requires parentheses around a TOP that is not a plain NUMBER, and
	// the reference writes them: `SELECT TOP (A) 0`, `SELECT TOP ('') 0`.
	// Without them the output is not valid T-SQL and neither the reference nor
	// this port can read it back -- a generator emitting SQL nobody can parse
	// is worse than one that declines. Both halves of this were found by
	// fuzzing the generator's output back through the parser: first a column
	// count, then a STRING one, which is a Literal like a number is and is not
	// a number.
	//
	// A NEGATIVE count is parenthesised here and is not by the reference,
	// which writes `SELECT TOP -1 x` and then cannot read it back. That is the
	// one place this writer does not follow it; see docs/upstream-issues.md.
	deleteTop := e.Parent != nil && e.Parent.Class == "Delete"
	if inner, _ := e.Args["expression"].(*Expression); inner != nil &&
		word == "TOP " && (deleteTop || !isPlainNumber(inner)) {
		count = "(" + count + ")"
	}
	out := word + count
	// What follows the count -- PERCENT, ROWS ONLY, WITH TIES -- is a node
	// with a spelling of its own, and it brings its own leading space.
	if opts, _ := e.Args["limit_options"].(*Expression); opts != nil {
		out += g.node(opts)
	}
	return out
}

func (g *generator) writeOffset(e *Expression) string {
	// ClickHouse's OFFSET before a FETCH needs its ROWS.
	if parent := e.Parent; g.dialect == "clickhouse" && parent != nil && parent.Class == "Select" {
		if limit, _ := parent.Args["limit"].(*Expression); limit != nil && limit.Class == "Fetch" {
			return "OFFSET " + g.child(e, "expression") + " ROWS"
		}
	}
	if g.tables.LimitOnlyLiterals {
		e = g.simplifyLimitOffsetArg(e, "expression")
	}
	out := "OFFSET " + g.child(e, "expression")
	// T-SQL says ROWS after the count; nobody else does, and the word is on
	// no node -- the two spellings are the same tree.
	if word := g.tables.OffsetRowsWord; word != "" {
		out += " " + word
	}
	return out
}

// simplifyLimitOffsetArg is the reference's own `_simplify_unless_literal`:
// a LIMIT or OFFSET count that is not already a bare Literal is folded down
// to one via the full simplifier -- `LIMIT 1 + 1` writes as `LIMIT 2`,
// because this dialect's engine will not accept an expression there at all.
func (g *generator) simplifyLimitOffsetArg(e *Expression, key string) *Expression {
	inner, _ := e.Args[key].(*Expression)
	if inner == nil || inner.Class == "Literal" {
		return e
	}
	e = e.shallowCopy()
	e.Set(key, Simplify(inner, g.dialect))
	return e
}

func (g *generator) writeNull(*Expression) string { return "NULL" }

// writeDistinct serves both `SELECT DISTINCT`, where the node is bare, and
// `COUNT(DISTINCT a)`, where it carries the arguments it distinguishes.
// writePositionalColumn writes a reference to an output column by its
// POSITION rather than its name: `#2` is the second one.
func (g *generator) writePositionalColumn(e *Expression) string {
	return "#" + g.child(e, "this")
}

// writeHint writes what the engine is told about running the query, back
// inside the comment it was written in.
func (g *generator) writeHint(e *Expression) string {
	// MySQL separates hint items with a space. Every other dialect uses a comma.
	sep := ", "
	if g.dialect == "mysql" {
		sep = " "
	}
	return "/*+ " + g.listSep(e, sep) + " */"
}

func (g *generator) writeDistinct(e *Expression) string {
	// `DISTINCT ON (x)` keeps the FIRST row of each group rather than one row
	// per distinct projection, so the columns it groups by are part of what
	// the statement means and are never dropped.
	if on, _ := e.Args["on"].(*Expression); on != nil {
		return "DISTINCT ON " + g.node(on)
	}
	if items := g.list(e); items != "" {
		exprs, _ := e.Args["expressions"].([]*Expression)
		if !g.tables.MultiArgDistinct && len(exprs) > 1 {
			// This dialect has no multi-column DISTINCT: the reference
			// rewrites it into a CASE that returns NULL the moment any one
			// argument does, and the original arguments as a row otherwise
			// -- `DISTINCT a, b` means "distinct (a, b) pairs", and a CASE
			// is the only way to say that with a single-argument DISTINCT.
			parts := []string{"CASE"}
			for _, item := range exprs {
				parts = append(parts, "WHEN "+g.node(item)+" IS NULL THEN NULL")
			}
			parts = append(parts, "ELSE ("+items+") END")
			return "DISTINCT " + strings.Join(parts, " ")
		}
		return "DISTINCT " + items
	}
	return "DISTINCT"
}

func (g *generator) writeColumn(e *Expression) string {
	parts := []string{}
	for _, key := range []string{"catalog", "db", "table", "this"} {
		if key == "table" && g.mergeTarget[e] {
			// This column is assigned by a MERGE branch in a dialect that
			// writes no qualifier there. The tree keeps it; the spelling
			// does not.
			continue
		}
		if s := g.child(e, key); s != "" {
			parts = append(parts, s)
		}
	}
	out := strings.Join(parts, ".")
	// Oracle-style `(+)` outer-join syntax, Redshift's own: the parser reads
	// it into join_mark on whatever _parse_column returned, and it is
	// written back only where the dialect actually reads it that way too --
	// elsewhere the reference drops the mark and reports it unsupported.
	if e.Args["join_mark"] == true {
		if !g.tables.SupportsColumnJoinMarks {
			return g.fail(e.Class + " (+) outer-join syntax, which this dialect does not support")
		}
		out += " (+)"
	}
	return out
}

func (g *generator) writeIdentifier(e *Expression) string {
	name, _ := e.Args["this"].(string)
	// A reserved word must be quoted even when the caller wrote it bare:
	// DuckDB reserves `all`, and `SELECT 1 AS all` is a syntax error unquoted.
	quoted := e.Args["quoted"] == true
	if !quoted && g.tables.ReservedKeywords[strings.ToUpper(name)] {
		quoted = true
	}
	if !quoted && (!readableAsABareName(name) || !g.lexesBackAsOneName(name)) {
		// A name the tokenizer would not give back. The port builds one only
		// from a token the tokenizer could not classify -- a stray backtick
		// among them -- and writing it bare produced SQL nothing can read.
		// The generator fuzzer found it.
		return g.fail(e.Class + " whose name is not a name")
	}
	// T-SQL's mark for a temporary table, which the parser took off the name
	// and recorded here. It goes INSIDE the quoting -- `[#foo]`, not `#[foo]`
	// -- because it is part of the name as the engine reads it.
	prefix := ""
	switch {
	case e.Args["global_"] == true:
		prefix = "##"
	case e.Args["temporary"] == true:
		prefix = "#"
	}
	if quoted {
		// The delimiters the dialect WRITES, which are not always the ones it
		// reads: T-SQL accepts "x" and writes [x]. A closing delimiter inside
		// the name is doubled, or the name would end early.
		open, close := g.tables.IdentifierStart, g.tables.IdentifierEnd
		return open + prefix + strings.ReplaceAll(name, close, close+close) + close
	}
	return prefix + name
}

func (g *generator) writeLiteral(e *Expression) string {
	text, _ := e.Args["this"].(string)
	if e.Args["is_string"] == true {
		// An EMPTY string after a dollar already written is not a string at
		// all to the tokenizer: `$1 = ''` reads the two quotes as the tag of
		// a dollar-quote that never closes, and the reference cannot read it
		// back either. The generator fuzzer found it.
		if text == "" && g.wroteDollar {
			return g.fail(e.Class + " of nothing after a dollar, which reads as a quote")
		}
		if g.supportsEscapedSequences() {
			preferred := g.cfg.StringEscapePreferred
			if preferred == "" {
				preferred = "'"
			}
			// The escape character itself is already written by the
			// sequence step (backslash -> two), so only the quote is left.
			return "'" + strings.ReplaceAll(g.escapeSequences(text), "'", preferred+"'") + "'"
		}
		return "'" + escapeStringBody(text, g.cfg.StringEscapePreferred) + "'"
	}
	return text
}

func (g *generator) supportsEscapedSequences() bool {
	_, ok := g.cfg.StringEscapes["\\"]
	return ok && len(g.cfg.UnescapedSequences) > 0
}

// escapeSequences is the reference's ESCAPED_SEQUENCES step: a dialect whose
// strings read a backslash as an escape writes a control character (and the
// backslash itself) back as the two characters that spell it.
func (g *generator) escapeSequences(text string) string {
	var out strings.Builder
	for _, r := range text {
		written := false
		for spelled, ch := range g.cfg.UnescapedSequences {
			if ch == string(r) {
				out.WriteString(spelled)
				written = true
				break
			}
		}
		if !written {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// writeQuotedString writes one of the string classes the tokenizer tells
// apart. The spelling is the dialect's -- `0x1F`, `x'1F'`, `UNHEX('1F')` --
// and so is whether the body takes a string's own escaping, because a
// template substitutes text VERBATIM and a body holding a quote would end
// the string early otherwise.
func (g *generator) writeQuotedString(e *Expression) string {
	spec, ok := g.tables.StringClassSQL[e.Class]
	if !ok {
		// This dialect writes the value in a way that loses it -- the neutral
		// one writes a byte string as `''` -- so it is refused instead.
		return g.fail(e.Class + ", which this dialect writes in a way that loses it")
	}
	template, escapes, _ := strings.Cut(spec, "\t")
	body, _ := e.Args["this"].(string)
	// A raw string written as a PLAIN one, in a dialect whose strings read a
	// backslash as an escape, doubles its backslashes first -- the
	// reference's rawstring_sql -- or `\$` would read back as `$`. Where the
	// backslash is the PREFERRED escape the escaping below doubles it anyway.
	if _, backslash := g.cfg.StringEscapes["\\"]; backslash && g.cfg.StringEscapePreferred != "\\" &&
		e.Class == "RawString" && template == "'{body}'" {
		body = strings.ReplaceAll(body, "\\", "\\\\")
	}
	switch escapes {
	case "byte":
		// A byte string goes further than a quoted one: a CONTROL character
		// is written back as the two characters that spell it, so the tab a
		// statement wrote as `\t` comes back as `\t` rather than as a tab.
		body = escapeControlCharacters(body)
		body = escapeStringBody(body, g.cfg.StringEscapePreferred)
	case "true":
		body = escapeStringBody(body, g.cfg.StringEscapePreferred)
	}
	out := strings.ReplaceAll(template, "{body}", body)
	// A unicode string may name the character its escapes start with.
	if escape := g.child(e, "escape"); escape != "" {
		out += " UESCAPE " + escape
	}
	return out
}

// writeNational writes a national string. It has a writer of its own
// rather than a template because a template substitutes text VERBATIM,
// and the body needs the same quote escaping any other string gets --
// without it a body containing quotes came out unterminated, which the
// generator fuzzer found 55 times in a single run.
func (g *generator) writeNational(e *Expression) string {
	text, _ := e.Args["this"].(string)
	return "N'" + escapeStringBody(text, g.cfg.StringEscapePreferred) + "'"
}

// writeLowerHex writes HEX(x) wrapped in LOWER: none of this port's dialects
// spell HEX lowercase on their own, so the reference's LOWER-unless-already-
// lowercase check always takes the LOWER branch here. Presto's own HEX_FUNC
// is TO_HEX rather than HEX.
func (g *generator) writeLowerHex(e *Expression) string {
	name := "HEX"
	if isPrestoFamily(g.dialect) {
		name = "TO_HEX"
	}
	return "LOWER(" + name + "(" + g.child(e, "this") + "))"
}

// writeConnect writes Oracle's hierarchical query clause: START WITH, if the
// walk has a root, then CONNECT BY and the condition that climbs it.
func (g *generator) writeConnect(e *Expression) string {
	out := ""
	if start := g.child(e, "start"); start != "" {
		out += " START WITH " + start
	}
	nocycle := ""
	if v, _ := e.Args["nocycle"].(bool); v {
		nocycle = " NOCYCLE"
	}
	return out + " CONNECT BY" + nocycle + " " + g.child(e, "connect")
}

// writeJSON writes the predicate's own right-hand side: `IS JSON`, and the
// kind, WITH/WITHOUT and UNIQUE KEYS the reference reads onto it -- each
// dropped where the word was never written rather than defaulted to one.
func (g *generator) writeJSON(e *Expression) string {
	out := "JSON"
	if kind, _ := e.Args["this"].(string); kind != "" {
		out += " " + kind
	}
	switch with_ := e.Args["with_"].(type) {
	case bool:
		if with_ {
			out += " WITH"
		} else {
			out += " WITHOUT"
		}
	}
	if unique, _ := e.Args["unique"].(bool); unique {
		out += " UNIQUE KEYS"
	}
	return out
}

// writeInputOutputFormat writes STORED AS's own pair, each half present only
// where it was read: `STORED AS INPUTFORMAT 'a' OUTPUTFORMAT 'b'` may carry
// either alone.
func (g *generator) writeInputOutputFormat(e *Expression) string {
	var parts []string
	if input := g.child(e, "input_format"); input != "" {
		parts = append(parts, "INPUTFORMAT "+input)
	}
	if output := g.child(e, "output_format"); output != "" {
		parts = append(parts, "OUTPUTFORMAT "+output)
	}
	return strings.Join(parts, " ")
}

// writeRecursiveWithSearch writes SEARCH BREADTH/DEPTH FIRST BY, or CYCLE --
// CYCLE spells only the word, everything else spells the full three.
func (g *generator) writeRecursiveWithSearch(e *Expression) string {
	kind, _ := e.Args["kind"].(string)
	verb := kind
	if kind != "CYCLE" {
		verb = "SEARCH " + kind + " FIRST BY"
	}
	using := ""
	if u := g.child(e, "using"); u != "" {
		using = " USING " + u
	}
	return verb + " " + g.child(e, "this") + " SET " + g.child(e, "expression") + using
}

// escapeStringBody escapes a quote the way THIS DIALECT escapes it.
//
// It used to double the quote for every dialect, which is right for T-SQL,
// PostgreSQL and DuckDB and wrong for Databricks, where the escape is a
// backslash. A string holding a single quote came out as four quotes, and
// Databricks reads that as two adjacent empty strings concatenated -- a
// different value, silently. The reference writes a backslash-escaped quote.
// Found by fuzzing what the generator writes back through the parser.
//
// preferred is STRING_ESCAPES[0], the TOKENIZER's own ordered list generated
// per dialect from the reference -- not merely "an escape this dialect
// reads": Redshift reads BOTH `\` and `'` as escapes but writes only `\`,
// and a plain set has no order left to prefer one over the other. The
// reference's own generator picks STRING_ESCAPES[0] for exactly this reason.
func escapeStringBody(text string, preferred string) string {
	if preferred == "" || preferred == "'" {
		return strings.ReplaceAll(text, "'", "''")
	}
	// The escape escapes itself, and must be done first, or the one written
	// for a quote below would be escaped in turn.
	text = strings.ReplaceAll(text, preferred, preferred+preferred)
	return strings.ReplaceAll(text, "'", preferred+"'")
}

// writeBoolean writes the spelling this dialect uses in this POSITION. T-SQL
// has no boolean literal: it writes 1 where a value is wanted and (1 = 1)
// where a condition is, so the answer depends on where the node sits rather
// than on the node.
func (g *generator) writeBoolean(e *Expression) string {
	isTrue := e.Args["this"] == true
	if g.conditions[e] {
		if isTrue {
			return g.tables.Boolean.TrueCondition
		}
		return g.tables.Boolean.FalseCondition
	}
	if isTrue {
		return g.tables.Boolean.TrueValue
	}
	return g.tables.Boolean.FalseValue
}

func (g *generator) writeAlias(e *Expression) string {
	return g.child(e, "this") + " AS " + g.child(e, "alias")
}

func (g *generator) writeParen(e *Expression) string { return "(" + g.child(e, "this") + ")" }

func (g *generator) writeCase(e *Expression) string {
	out := "CASE"
	if subject := g.child(e, "this"); subject != "" {
		out += " " + subject
	}
	// The branches are rendered HERE rather than through the node dispatch:
	// exp.If is both a CASE branch and the standalone IF(a, b, c) function,
	// and the two are written nothing alike.
	branches, _ := e.Args["ifs"].([]*Expression)
	parts := make([]string, 0, len(branches))
	for _, b := range branches {
		if b == nil || b.Class != "If" {
			return g.fail("CASE branch")
		}
		if cond, _ := b.Args["this"].(*Expression); cond != nil {
			g.markCondition(cond)
		}
		parts = append(parts, "WHEN "+g.child(b, "this")+" THEN "+g.child(b, "true"))
	}
	if len(parts) > 0 {
		out += " " + strings.Join(parts, " ")
	}
	if deflt := g.child(e, "default"); deflt != "" {
		out += " ELSE " + deflt
	}
	return out + " END"
}

// writeIf is reached only for a STANDALONE If -- CASE renders its own
// branches. The reference writes this one three different ways: T-SQL as
// IIF with the condition coerced to a comparison, Databricks as IF, and
// PostgreSQL and DuckDB as a CASE expression. None of that is ported, and
// writing the branch form here produced `SELECT WHEN x > 0 THEN 'positive'`,
// which is not SQL. Refused until the dialect rules are ported.
// writeIf writes a conditional. Most dialects spell it `CASE WHEN … END` and
// Databricks `IF(…)`; T-SQL spells it `IIF(cond <> 0, …)`, comparing the
// condition against zero because it has no boolean type.
//
// That `<> 0` is the catch: the reference appends it only where the condition
// is NOT already a comparison, and a template cannot tell. Applying it anyway
// wrote `IIF(cond <> 0 <> 0, …)`. So where the template carries it and the
// condition is already a condition, this refuses rather than doubling it.
func (g *generator) writeIf(e *Expression) string {
	if childOf(e, "true") == nil {
		return g.fail("IF without a true branch")
	}
	for _, candidate := range g.tables.SyntaxSQL[e.Class] {
		if !strings.Contains(candidate.Template, "<> 0") {
			continue
		}
		if cond, _ := e.Args["this"].(*Expression); isKnownBoolean(cond) {
			return g.fail("If over a condition, where the dialect compares against zero")
		}
	}
	out, ok := g.syntaxTemplate(e)
	if ok {
		return out
	}
	// A dialect with no IF of its own writes the one-branch CASE the
	// reference writes. The ELSE is the IF's own false arm.
	return g.writeCase(New("Case",
		Arg{"ifs", []*Expression{e}},
		Arg{"default", childOf(e, "false")}))
}

func (g *generator) writeCast(e *Expression) string {
	word := "CAST"
	if e.Class == "TryCast" {
		word = "TRY_CAST"
	}
	// Dremio's own CURRENT_DATE_UTC() parses into this exact shape (see
	// buildDremioCurrentDateUTC) and writes back out as the bare word,
	// never the cast that built it.
	if g.dialect == "dremio" && e.Class == "Cast" {
		if to, _ := e.Args["to"].(*Expression); to != nil && to.Args["this"] == DataTypeKind("DATE") {
			if atz, _ := e.Args["this"].(*Expression); atz != nil && atz.Class == "AtTimeZone" {
				inner, _ := atz.Args["this"].(*Expression)
				zone, _ := atz.Args["zone"].(*Expression)
				if inner != nil && inner.Class == "CurrentTimestamp" && zone != nil && zone.Class == "Literal" {
					text, _ := zone.Args["this"].(string)
					if strings.EqualFold(text, "UTC") {
						return "CURRENT_DATE_UTC"
					}
				}
			}
		}
	}
	// Fabric has no TIMESTAMPTZ of its own -- everywhere else it is written
	// as DATETIME2, but inside an AT TIME ZONE expression, which needs an
	// offset-aware value to convert FROM, it is written as DATETIMEOFFSET
	// instead. The outer AtTimeZone writer supplies the DATETIME2 wrapper
	// this cast no longer does.
	if g.dialect == "fabric" {
		if to, _ := e.Args["to"].(*Expression); to != nil && to.Args["this"] == DataTypeKind("TIMESTAMPTZ") {
			if nearestAncestor(e, "AtTimeZone", "Select") == "AtTimeZone" {
				return "CAST(" + g.child(e, "this") + " AS DATETIMEOFFSET(" + cappedPrecisionText(to, 6) + "))"
			}
		}
	}
	// MySQL's CAST() only accepts a small fixed vocabulary of target types
	// (https://dev.mysql.com/doc/refman/8.0/en/cast-functions.html#function_cast).
	// TIMESTAMPTZ/TIMESTAMPLTZ have no CAST spelling at all -- MySQL's own
	// TIMESTAMP() function is used instead -- and everything else in
	// mysqlCastMapping collapses to one of CHAR/SIGNED/UNSIGNED.
	if g.dialect == "mysql" {
		if to, _ := e.Args["to"].(*Expression); to != nil {
			kind, _ := to.Args["this"].(DataTypeKind)
			if kind == "TIMESTAMPTZ" || kind == "TIMESTAMPLTZ" {
				return "TIMESTAMP(" + g.child(e, "this") + ")"
			}
			if mapped, ok := mysqlCastMapping[string(kind)]; ok {
				// The mapping renames the type and keeps what it carries:
				// VARCHAR(3) casts as CHAR(3).
				if params := g.list(to); params != "" {
					mapped += "(" + params + ")"
				}
				return word + "(" + g.child(e, "this") + " AS " + mapped + ")"
			}
		}
	}
	return word + "(" + g.child(e, "this") + " AS " + g.child(e, "to") + ")"
}

// mysqlCastMapping is the reference's CAST_MAPPING: DataType kinds CAST()
// cannot name directly, collapsed to the nearest word MySQL's restricted
// CAST vocabulary does support.
var mysqlCastMapping = map[string]string{
	"LONGTEXT":   "CHAR",
	"LONGBLOB":   "CHAR",
	"MEDIUMBLOB": "CHAR",
	"MEDIUMTEXT": "CHAR",
	"TEXT":       "CHAR",
	"TINYBLOB":   "CHAR",
	"TINYTEXT":   "CHAR",
	"VARCHAR":    "CHAR",
	"BIGINT":     "SIGNED",
	"BOOLEAN":    "SIGNED",
	"INT":        "SIGNED",
	"SMALLINT":   "SIGNED",
	"TINYINT":    "SIGNED",
	"MEDIUMINT":  "SIGNED",
	"UBIGINT":    "UNSIGNED",
}

// nearestAncestor is the reference's `find_ancestor`: the class of the
// nearest node above `e` that is one of `classes`, stopping at the first
// match regardless of which one it is -- so a Select in between an
// AtTimeZone and this node means "no", not "keep looking".
func nearestAncestor(e *Expression, classes ...string) string {
	for p := e.Parent; p != nil; p = p.Parent {
		for _, c := range classes {
			if p.Class == c {
				return c
			}
		}
	}
	return ""
}

// cappedPrecisionText is capDataTypePrecision, read back as the digit string
// alone -- what a caller writing its own template around the cast, rather
// than through writeDataType, actually needs.
func cappedPrecisionText(dt *Expression, max int) string {
	capped := capDataTypePrecision(dt, max)
	items, _ := capped.Args["expressions"].([]*Expression)
	if len(items) == 1 {
		if inner, _ := items[0].Args["this"].(*Expression); inner != nil {
			return inner.Name()
		}
	}
	return strconv.Itoa(max)
}

// writePlaceholder writes a bound parameter. The spelling is the dialect's:
// `$name` in DuckDB, `%(name)s` in PostgreSQL, `:name` elsewhere.
func (g *generator) writePlaceholder(e *Expression) string {
	// A notebook WIDGET writes `{name}` and nothing else the ordinary
	// spellings below carry -- no dollar sign, no colon, and the raw NAME
	// rather than however an Identifier would otherwise be quoted.
	if widget, _ := e.Args["widget"].(bool); widget {
		this, _ := e.Args["this"].(*Expression)
		return "{" + this.Name() + "}"
	}
	// The name is a bare string in most dialects and an IDENTIFIER in
	// PostgreSQL, whose `%(name)s` form the reference reads that way. Handling
	// only the string dropped every PostgreSQL name and wrote `%s`.
	var name string
	switch v := e.Args["this"].(type) {
	case string:
		name = v
	case *Expression:
		name = g.node(v)
	}
	if name == "" {
		if jdbc, _ := e.Args["jdbc"].(bool); jdbc {
			return g.tables.Placeholder.AnonymousJDBCSQL
		}
		return g.tables.Placeholder.Anonymous
	}
	// A name holding a DOLLAR is refused. `$` opens dollar-quoting on the way
	// back in, so `Placeholder(¹$)` writes `$¹$`, which the port then cannot
	// read: it is looking for a closing `$¹$` that is not there. The
	// reference writes the same `$¹$` and gets away with it only because it
	// keeps the trailing comment that follows in the statement it came from.
	//
	// Found by the generator fuzzer on `$¹$---- `, where both build the very
	// same node and only the writing differs.
	if strings.Contains(name, "$") {
		return g.fail(e.Class + " whose name holds a dollar")
	}
	// And a name that is not a NAME is refused for the same reason: the
	// spelling puts it back bare, and `:"//"` wrote `$//`, which the port
	// then could not read. Only the plain-string form is checked -- the
	// PostgreSQL spelling wraps the name and needs no rule.
	if _, plain := e.Args["this"].(string); plain && !readableAsABareName(name) {
		return g.fail(e.Class + " whose name is not a name")
	}
	out := strings.ReplaceAll(g.tables.Placeholder.Named, "{name}", name)
	// A placeholder written with a dollar leaves one behind that a later
	// dollar can pair with, exactly as a parameter does; see
	// lexesBackAsOneName.
	if strings.Contains(out, "$") {
		g.wroteDollar = true
	}
	return out
}

// writeParameter writes `@x` -- a different node from a bound parameter, and
// spelled differently again: `$x` in DuckDB and PostgreSQL, `${x}` in
// Databricks.
func (g *generator) writeParameter(e *Expression) string {
	this, _ := e.Args["this"].(*Expression)
	if this == nil {
		return g.fail("Parameter without a name")
	}
	name := g.node(this)
	// The spelling puts the name back BARE, so a name that is not a name
	// makes SQL nothing can read -- `SET @<nul> = 0` written for PostgreSQL
	// is `SET $<nul> = 0`, where the dollar opens a quote that never closes.
	// The same rule turns a Placeholder away. The generator fuzzer found it.
	// A name written in QUOTES is readable whatever is in it -- the quotes
	// are what make it so. Only a bare one has to look like a name, and a
	// name written as a STRING carries its own quotes just as an identifier
	// does.
	quoted, _ := this.Args["quoted"].(bool)
	if this.Class == "Literal" && this.Args["is_string"] == true {
		quoted = true
	}
	if !quoted && !readableAsABareName(name) {
		return g.fail(e.Class + " whose name is not a name")
	}
	out := strings.ReplaceAll(g.tables.Placeholder.Parameter, "{name}", name)
	// The dollar a spelling puts in FRONT of the name can pair with one
	// inside it, and the two together open a dollar-quote: `@A$` written for
	// PostgreSQL is `$A$`, a quote tag rather than a parameter, and what
	// follows it is swallowed until a matching tag that never comes. A quoted
	// name is safe -- the quotes keep the dollars apart. The generator fuzzer
	// found it.
	if !quoted && strings.Contains(g.tables.Placeholder.Parameter, "$") &&
		strings.Contains(name, "$") {
		return g.fail(e.Class + " whose name would close the quote its dollar opens")
	}
	// A parameter written with a dollar leaves one behind that a later dollar
	// can pair with; see lexesBackAsOneName.
	if strings.Contains(out, "$") {
		g.wroteDollar = true
	}
	return out
}

// writeEscape writes the escape character a LIKE was given. Every dialect
// this port configures spells it the same way.
func (g *generator) writeEscape(e *Expression) string {
	return g.child(e, "this") + " ESCAPE " + g.child(e, "expression")
}

// writeNamedTypeWord writes a PseudoType or ObjectIdentifier -- neither
// carries a DataType.Type member, only the word it was read from.
func (g *generator) writeNamedTypeWord(e *Expression) string {
	s, _ := e.Args["this"].(string)
	return s
}

// writeAliases writes `AS (a, b)` -- an expression naming MULTIPLE columns
// at once, the way a table-generating call like POSEXPLODE returns more
// than one. Written directly rather than through the per-dialect template
// table: the reference spells it the same way in every dialect, and the
// probe that fills that table happens to have recorded it only once, under
// the neutral entry.
func (g *generator) writeAliases(e *Expression) string {
	return g.child(e, "this") + " AS (" + g.list(e) + ")"
}

// writeUserDefinedTypeName writes a USER-DEFINED type's name where the
// dialect keeps it as a single joined string rather than a chain of
// Identifier nodes (see UserDefinedTypeIsIdentifier). A DOT here is a
// schema qualifier -- `a.b.c` -- and each part between the dots is quoted
// only where it would not read back bare, the same rule writeIdentifier
// applies to an ordinary name. Without this, a part holding a character a
// bare name cannot carry (a NUL byte, say) was written unquoted, and a DOT
// next to it made the result fail to reparse: `CAST(x AS \x00.0)` is read
// back as an unclosed CAST. Found by `make fuzz` against the Python
// reference.
//
// A name with NO dot at all is left exactly as read, whatever characters it
// holds -- including ones no bare name could otherwise carry, like a space.
// It came from a single quoted identifier's own text, not a chain this
// generator built, and the reference writes it back the same way.
func (g *generator) writeUserDefinedTypeName(name string) string {
	if !strings.Contains(name, ".") {
		return name
	}
	parts := strings.Split(name, ".")
	for i, part := range parts {
		if !g.lexesBackAsABareVar(part) {
			open, close := g.tables.IdentifierStart, g.tables.IdentifierEnd
			parts[i] = open + strings.ReplaceAll(part, close, close+close) + close
		}
	}
	return strings.Join(parts, ".")
}

// lexesBackAsABareVar reports whether writing this part of a USER-DEFINED
// type's dotted name without quotes gives back the same NAME token the
// parser requires there. readableAsABareName and lexesBackAsOneName are not
// enough on their own: "0" satisfies both (it tokenizes back to itself in one
// token) yet lexes as a NUMBER, which the dotted-name parser does not accept
// as a continuation -- only TokVAR or a quoted TokIDENTIFIER are. Reserved
// keywords fail the same way, tokenizing as their own keyword rather than a
// name.
func (g *generator) lexesBackAsABareVar(part string) bool {
	if !readableAsABareName(part) || g.tables.ReservedKeywords[strings.ToUpper(part)] {
		return false
	}
	tk, err := NewTokenizer(g.dialect)
	if err != nil {
		return true
	}
	toks, err := tk.Tokenize(part)
	if err != nil || len(toks) != 1 || toks[0].Type != TokVAR || !strings.EqualFold(toks[0].Text, part) {
		return false
	}
	return !g.wroteDollar || !strings.Contains(part, "$")
}

// temporalTypes is the reference's own `DataType.TEMPORAL_TYPES` -- a fixed
// reference-level constant, not a per-dialect fact, so it is written out
// once here rather than generated.
var temporalTypes = map[DataTypeKind]bool{
	"DATE": true, "DATE32": true, "DATETIME": true, "DATETIME2": true,
	"DATETIME64": true, "SMALLDATETIME": true, "TIME": true, "TIMESTAMP": true,
	"TIMESTAMPNTZ": true, "TIMESTAMPLTZ": true, "TIMESTAMPTZ": true,
	"TIMESTAMP_MS": true, "TIMESTAMP_NS": true, "TIMESTAMP_S": true, "TIMETZ": true,
}

// capDataTypePrecision rebuilds a DataType with its single size parameter
// capped at `max` -- the reference's own `_cap_data_type_precision`, used
// only by Fabric. An unparameterised type gets `max` outright.
func capDataTypePrecision(e *Expression, max int) *Expression {
	target := max
	if items, _ := e.Args["expressions"].([]*Expression); len(items) == 1 {
		lit := items[0]
		if lit.Class == "DataTypeParam" {
			if inner, _ := lit.Args["this"].(*Expression); inner != nil {
				lit = inner
			}
		}
		if lit.Class == "Literal" {
			if n, err := strconv.Atoi(lit.Name()); err == nil && n < target {
				target = n
			}
		}
	}
	return New("DataType",
		Arg{"this", e.Args["this"]},
		Arg{"expressions", []*Expression{New("DataTypeParam",
			Arg{"this", New("Literal", Arg{"this", strconv.Itoa(target)}, Arg{"is_string", false})})}},
		Arg{"nested", false},
	)
}

func (g *generator) writeDataType(e *Expression) string {
	// An INTERVAL type's `this` is an Interval NODE carrying the unit, not a
	// type name: `CAST(x AS INTERVAL DAY)`.
	if inner, ok := e.Args["this"].(*Expression); ok && inner != nil {
		if inner.Class != "Interval" {
			return g.fail("DataType over " + inner.Class)
		}
		unit, _ := inner.Args["unit"].(*Expression)
		if unit == nil {
			return "INTERVAL"
		}
		return "INTERVAL " + g.node(unit)
	}
	kind, _ := e.Args["this"].(DataTypeKind)
	// MySQL's CONVERT(x USING charset) is a cast to this pseudo-type.
	if kind == "CHARACTER_SET" {
		name := g.child(e, "kind")
		if name == "" {
			return g.fail("a CHARACTER SET type with no name")
		}
		return "CHAR CHARACTER SET " + name
	}
	// Fabric limits every temporal type but DATE to 6 digits of precision --
	// TIME(7) writes as TIME(6), and an unparameterised one gets 6 by
	// default. Capped here, once, rather than recursing back through this
	// same function: the capped value is already within bounds, so a
	// second pass through the cap would be a no-op, but there is no reason
	// to pay for one.
	if g.dialect == "fabric" && temporalTypes[kind] && kind != "DATE" {
		e = capDataTypePrecision(e, 6)
	}
	// A USER-DEFINED type is named by the word it was written with, which the
	// node carries beside the kind. No dialect has a spelling for the kind
	// itself, because the name IS the spelling.
	if kind == "USER-DEFINED" {
		switch named := e.Args["kind"].(type) {
		case *Expression:
			if named != nil {
				return g.node(named)
			}
		case string:
			if named != "" {
				return g.writeUserDefinedTypeName(named)
			}
		}
		return g.fail("DataType.USER-DEFINED naming nothing")
	}
	out, ok := g.tables.TypeSQL[string(kind)]
	if name, native := e.Meta["tsql_type"].(string); native && g.dialect == "tsql" && g.preserveTSQLTypes {
		out, ok = name, true
	}
	// MySQL's SET('a', 'b') is a type whose name is its spelling. The probe
	// never recorded it: the members are strings, and a sized type's probe
	// sends numbers.
	if !ok && kind == "SET" {
		out, ok = "SET", true
	}
	if !ok {
		return g.fail("DataType." + string(kind))
	}
	bareOut := out
	// The collation a type's values are compared under, where one was named.
	// It hangs off the TYPE and is written after everything else it carries.
	collate := ""
	if c, _ := e.Args["collate"].(*Expression); c != nil {
		collate = " COLLATE " + g.node(c)
	}
	if collate != "" {
		bare := New("DataType")
		for _, k := range e.Keys {
			if k != "collate" {
				bare.Set(k, e.Args[k])
			}
		}
		return g.node(bare) + collate
	}
	params := g.list(e)
	// An ENUM's members are its VALUES rather than its parameters, and
	// PostgreSQL spells them apart from every other parameterised type: a
	// space in front of the list, and the parentheses even when it is empty
	// -- `CREATE TYPE x AS ENUM ()` needs them to still be a CREATE TYPE.
	// Every other dialect drops them along with the list, the same as any
	// other type with nothing between its parentheses: a bare `ENUM`, not
	// `ENUM()`. The generator fuzzer found this port always keeping them.
	if kind == "ENUM" && g.tables.EnumTypeSQL != "" && (params != "" || g.dialect == "postgres") {
		return strings.ReplaceAll(g.tables.EnumTypeSQL, "{members}", params)
	}
	if params == "" {
		// A nested type with no members is written bare: PostgreSQL's ARRAY.
		return out
	}
	nested, _ := e.Args["nested"].(bool)
	if !nested {
		// A type carrying PARAMETERS may take a different name from the bare
		// one: Databricks writes VARCHAR as STRING and VARCHAR(255) as itself.
		if sized, ok := g.tables.SizedTypeSQL[string(kind)]; ok {
			out := sized + "(" + params + ")"
			// Redshift writes TIMETZ/TIMESTAMPTZ as their bare name plus a
			// trailing suffix, whatever size the type carries -- the size
			// stands BETWEEN the name and the words that name the zone.
			if g.tables.TzToWithTimeZone && (kind == "TIMETZ" || kind == "TIMESTAMPTZ") {
				out += " WITH TIME ZONE"
			}
			// MySQL's own UNSIGNED numeric kinds are spelled with the suffix
			// on the BARE name (`BIGINT UNSIGNED`, from TypeSQL) but the
			// suffix belongs after the parameters on a sized one --
			// `DOUBLE(10, 2) UNSIGNED`, not `DOUBLE UNSIGNED(10, 2)`.
			if strings.HasSuffix(bareOut, " UNSIGNED") {
				out += " UNSIGNED"
			}
			return out
		}
		return out + "(" + params + ")"
	}
	// Materialize writes a list of T after its member, `INT LIST`.
	if kind == "LIST" && g.dialect == "materialize" {
		return params + " LIST"
	}
	// A dialect whose composite spellings were never probed has none to
	// write, and writing the parts run together is not one.
	if g.tables.CompositeType.StructOpen == "" || g.tables.CompositeType.ArrayTemplate == "" {
		return g.fail("a nested " + string(kind) + " type in a dialect with no spelling for one")
	}
	// An ARRAY is the one nested type that does not wrap its name around its
	// member -- DuckDB suffixes brackets to the member itself -- so it takes a
	// template rather than the delimiters the others share.
	if kind == "ARRAY" {
		ct := g.tables.CompositeType
		tmpl := ct.ArrayTemplate
		if values, _ := e.Args["values"].([]*Expression); len(values) > 0 {
			if len(values) != 1 {
				return g.fail("array type with several sizes")
			}
			tmpl = strings.ReplaceAll(ct.ArraySizedTemplate, "{size}", g.node(values[0]))
		}
		return strings.ReplaceAll(tmpl, "{inner}", params)
	}
	// MAP reuses the struct delimiters everywhere but this: Materialize
	// spells it `MAP[key => value]`, its own bracket-and-arrow shape rather
	// than STRUCT's parens. A template is only recorded where it actually
	// differs; everywhere else this stays empty and MAP falls through to
	// the shared struct delimiters below, unchanged from before.
	if kind == "MAP" && g.tables.CompositeType.MapTemplate != "" {
		items, _ := e.Args["expressions"].([]*Expression)
		if len(items) != 2 {
			return g.fail("MAP type with other than two type parameters")
		}
		tmpl := strings.ReplaceAll(g.tables.CompositeType.MapTemplate, "{key}", g.node(items[0]))
		return strings.ReplaceAll(tmpl, "{value}", g.node(items[1]))
	}
	return out + g.tables.CompositeType.StructOpen + params + g.tables.CompositeType.StructClose
}

// rewriteSerialToIdentity expands a SERIAL/SMALLSERIAL/BIGSERIAL column into
// its base int type plus GENERATED AS IDENTITY and NOT NULL, matching the
// reference's own `_serial_to_generated` write-time transform. Any other
// column is returned unchanged.
func rewriteSerialToIdentity(colDef *Expression) *Expression {
	kind, _ := colDef.Args["kind"].(*Expression)
	if kind == nil {
		return colDef
	}
	kindStr, _ := kind.Args["this"].(DataTypeKind)
	constraints, _ := colDef.Args["constraints"].([]*Expression)

	// _auto_increment_to_serial: an explicit AUTO_INCREMENT over a plain
	// int-family type reads the same as that type's own SERIAL spelling,
	// so it is normalised to one before the SERIAL expansion below ever
	// looks at it -- the two transforms run in this fixed order in the
	// reference too, each seeing what the other already did.
	autoIdx := -1
	for i, c := range constraints {
		if k, _ := c.Args["kind"].(*Expression); k != nil && k.Class == "AutoIncrementColumnConstraint" {
			autoIdx = i
			break
		}
	}
	if autoIdx >= 0 {
		var serial DataTypeKind
		switch kindStr {
		case "INT":
			serial = "SERIAL"
		case "SMALLINT":
			serial = "SMALLSERIAL"
		case "BIGINT":
			serial = "BIGSERIAL"
		}
		if serial != "" {
			kindStr = serial
			constraints = append(append([]*Expression{}, constraints[:autoIdx]...), constraints[autoIdx+1:]...)
		}
	}

	var base DataTypeKind
	switch kindStr {
	case "SERIAL":
		base = "INT"
	case "SMALLSERIAL":
		base = "SMALLINT"
	case "BIGSERIAL":
		base = "BIGINT"
	default:
		return colDef
	}
	out := colDef.shallowCopy()
	out.Set("kind", New("DataType", Arg{"this", base}))
	out.Set("constraints", append(append([]*Expression{}, constraints...),
		New("ColumnConstraint", Arg{"kind",
			New("GeneratedAsIdentityColumnConstraint", Arg{"this", false})}),
		New("ColumnConstraint", Arg{"kind", New("NotNullColumnConstraint")}),
	))
	return out
}

// writeColumnDef writes one named field of a STRUCT-like type. The separator
// is the dialect's: Databricks writes `a: INT` where the others write `a INT`.
func (g *generator) writeColumnDef(e *Expression) string {
	if g.tables.RewritesSerialToIdentity {
		e = rewriteSerialToIdentity(e)
	}
	// A COLUMN of a table is `a STRING`; a FIELD of a struct is `a: STRING` in
	// Databricks. Same node, and the parent says which.
	sep := g.tables.CompositeType.StructFieldSep
	if g.inColumnList {
		sep = " "
	}
	leading, trailing := "", ""
	if items, _ := e.Args["constraints"].([]*Expression); len(items) > 0 {
		for _, item := range items {
			// A parameter's MODE is written in front of it in PostgreSQL and
			// after its type everywhere else. It is the only constraint that
			// moves, and it is the only one the list holds unwrapped.
			if item.Class == "InOutColumnConstraint" && g.tables.ParameterModePrefix {
				leading = g.node(item) + " "
				continue
			}
			// A constraint the dialect writes NOWHERE takes its separator
			// with it, or the column is left with a space it did not earn.
			if text := g.node(item); text != "" {
				trailing += " " + text
			}
		}
	}
	// `= <value>` after the type is the column's DEFAULT, written where it
	// was read. Only one dialect has it, and it is how a procedure parameter
	// is given one.
	if value := g.child(e, "default"); value != "" {
		trailing += " = " + value
	}
	// And a T-SQL parameter's mode after it: OUTPUT, OUT or READONLY.
	if output, _ := e.Args["output"].(string); output != "" {
		trailing += " " + output
	}
	// The column's TYPE is not a column list, however deep the struct in it
	// goes: `a STRUCT<c: MAP<...>>` keeps the field separator inside.
	was := g.inColumnList
	g.inColumnList = false
	kind := g.child(e, "kind")
	g.inColumnList = was
	// Two constraints change the TYPE beside them. A computed column has no
	// declared type in T-SQL, and an identity column is widened to BIGINT in
	// Databricks, which supports no narrower one.
	switch {
	case !g.tables.ComputedKeepsType && hasConstraint(e, "ComputedColumnConstraint"):
		kind = ""
	case g.tables.IdentityWidensType &&
		hasConstraint(e, "GeneratedAsIdentityColumnConstraint") &&
		integerTypes[typeKind(kindOf(e))]:
		kind = "BIGINT"
	}
	// Where a newly added column goes comes after everything else it says.
	if position := g.child(e, "position"); position != "" {
		trailing += " " + position
	}
	if kind == "" {
		// A VIEW's column has no type -- it names a result the query already
		// produced -- so there is nothing for the separator to separate.
		return leading + g.child(e, "this") + trailing
	}
	return leading + g.child(e, "this") + sep + kind + trailing
}

func (g *generator) writeAnonymous(e *Expression) string {
	return g.anonymous(e, !g.tables.KeepsFunctionCase)
}

func (g *generator) anonymous(e *Expression, upper bool) string {
	name, quoted := anonymousName(e)
	if upper {
		name = strings.ToUpper(name)
	}
	if quoted {
		// The reference uppercases the name and THEN quotes it, brackets in
		// T-SQL and double quotes elsewhere: `"myfunc"()` comes back as
		// `[MYFUNC]()`. Dropping the quotes wrote a different identifier.
		open, close := g.tables.IdentifierStart, g.tables.IdentifierEnd
		name = open + strings.ReplaceAll(name, close, close+close) + close
	}
	return name + "(" + g.callList(e) + ")"
}

func (g *generator) writeIn(e *Expression) string {
	// A subquery brings its own parentheses; a list is given them here.
	if q, ok := e.Args["query"].(*Expression); ok && q != nil {
		return g.childOperand(e) + " IN " + g.node(q)
	}
	// A FIELD rather than a list: `'red' IN flags` asks whether the value is
	// in the list that column holds, and takes no parentheses of its own.
	if field, _ := e.Args["field"].(*Expression); field != nil {
		return g.childOperand(e) + " IN " + g.node(field)
	}
	return g.childOperand(e) + " IN (" + g.list(e) + ")"
}

func (g *generator) writeBetween(e *Expression) string {
	this, low, high := g.child(e, "this"), g.child(e, "low"), g.child(e, "high")
	symmetric, isBool := e.Args["symmetric"].(bool)
	// A dialect that cannot WRITE the word needs a TRUE SYMMETRIC expanded
	// into two BETWEENs joined by OR -- not yet ported, so it is refused
	// rather than half-written. An ASYMMETRIC there means the same thing
	// either way, and is simply dropped.
	if isBool && symmetric && !g.tables.SupportsBetweenFlags {
		return g.fail(e.Class + " that needs expanding into an OR")
	}
	flag := ""
	if isBool {
		if symmetric {
			flag = " SYMMETRIC"
		} else if g.tables.SupportsBetweenFlags {
			flag = " ASYMMETRIC"
		}
	}
	return this + " BETWEEN" + flag + " " + low + " AND " + high
}

// writeDot joins a qualifier to what it qualifies. A call written after a dot
// keeps the case it was written in, where a bare one is upper-cased -- the
// reference writes `dbo.f(1)` but `F(1)`, and the two executors have to agree
// on which.
func (g *generator) writeDot(e *Expression) string {
	left := g.child(e, "this")
	if fn, _ := e.Args["expression"].(*Expression); fn != nil && fn.Class == "Anonymous" {
		return left + "." + g.anonymous(fn, false)
	}
	return left + "." + g.child(e, "expression")
}

// writeLike carries the negation on the node, as the reference does: NOT LIKE
// is one operator, not a Not wrapping a Like.
func (g *generator) writeLike(e *Expression) string {
	op := g.tables.BinarySQL[e.Class]
	if e.Args["negate"] == true {
		op = "NOT " + op
	}
	return g.binary(e, op)
}

// writeIs does the same for IS NOT NULL.
func (g *generator) writeIs(e *Expression) string {
	// `a IS TRUE` is not `a IS 1`: a dialect with no boolean compares against
	// the number it writes one as, so the whole thing becomes `a = 1` -- and
	// `a IS NOT FALSE` becomes `NOT a = 0`, the negation moving outside the
	// comparison rather than into the operator.
	if !g.tables.WritesBooleanLiteral {
		for _, key := range []string{"this", "expression"} {
			child, _ := e.Args[key].(*Expression)
			if child == nil || child.Class != "Boolean" {
				continue
			}
			other := "expression"
			if key == "expression" {
				other = "this"
			}
			out := g.child(e, other) + " = " + g.node(child)
			if e.Args["negate"] == true {
				out = "NOT " + out
			}
			return out
		}
	}
	op := "IS"
	if e.Args["negate"] == true {
		op = "IS NOT"
	}
	// ClickHouse parenthesises an IS under NOT: `NOT (x IS NULL)`.
	if g.dialect == "clickhouse" && e.Parent != nil && e.Parent.Class == "Not" {
		return "(" + g.binary(e, op) + ")"
	}
	return g.binary(e, op)
}

// qualifyDerivedOutputs names the unnamed columns of a CTE or derived table,
// where the dialect insists on it. T-SQL does; nothing else here does.
//
// It mutates the tree, as the reference does -- and it matters that both
// executors do it, because a Python executor emitting `SELECT a AS a` and a Go
// one emitting `SELECT a` would be sending the engine different statements for
// the same question.
func (g *generator) qualifyDerivedOutputs(e *Expression) {
	if !g.tables.QualifiesDerivedOutputs {
		return
	}
	alias, _ := e.Args["alias"].(*Expression)
	if alias == nil || alias.Args["columns"] != nil {
		return
	}
	query, _ := e.Args["this"].(*Expression)
	if query == nil || query.Class != "Select" {
		return
	}
	projections, _ := query.Args["expressions"].([]*Expression)
	for i, projection := range projections {
		// Already named, or a star expansion, which names nothing.
		if projection == nil || projection.Class == "Alias" || isStarProjection(projection) {
			continue
		}
		name, quoted := outputName(projection)
		if name == "" {
			// A positional name is a name, so it needs no quoting whatever
			// the projection it replaced would have wanted.
			name, quoted = "_col_"+strconv.Itoa(i), false
		}
		projections[i] = New("Alias",
			Arg{"this", projection},
			Arg{"alias", New("Identifier", Arg{"this", name}, Arg{"quoted", quoted})})
	}
	query.Set("expressions", projections)
}

// outputName is the name a projection already carries: a column's own name, a
// literal's text. Anything else has none, and gets a positional one. A column
// keeps the quoting it was written with; a synthesised name is quoted only if
// it would not otherwise be a name.
func outputName(e *Expression) (string, bool) {
	switch e.Class {
	case "Column":
		id, _ := e.Args["this"].(*Expression)
		return id.Name(), id != nil && id.Args["quoted"] == true
	case "Literal":
		name, _ := e.Args["this"].(string)
		return name, !isPlainName(name)
	}
	return "", false
}

// isStarProjection reports whether a projection is `*` or `t.*`, neither of
// which names a column to alias.
func isStarProjection(e *Expression) bool {
	if e.Class == "Star" {
		return true
	}
	if e.Class == "Column" {
		if this, _ := e.Args["this"].(*Expression); this != nil && this.Class == "Star" {
			return true
		}
	}
	return false
}

// isPlainName is the reference's SAFE_IDENTIFIER_RE: a name that needs no
// quoting is a letter or underscore followed by word characters.
func isPlainName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		letter := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		digit := i > 0 && r >= '0' && r <= '9'
		if !letter && !digit {
			return false
		}
	}
	return true
}

// writeArray uses the dialect's own delimiters: `[1, 2]` in DuckDB,
// `ARRAY[1, 2]` in PostgreSQL, `ARRAY(1, 2)` elsewhere.
func (g *generator) writeArray(e *Expression) string {
	// The delimiters are for a literal LIST. An array built from a QUERY is
	// a different thing and is written the same way everywhere -- `ARRAY(...)`
	// -- whatever the dialect brackets a list with. DuckDB writes `[1, 2]`
	// for the list and `ARRAY(SELECT 1)` for the query.
	items, _ := e.Args["expressions"].([]*Expression)
	for _, item := range items {
		if holdsAQuery(item) {
			return "ARRAY(" + g.list(e) + ")"
		}
	}
	// Redshift is the one dialect that writes `ARRAY[...]` and `ARRAY(...)`
	// as genuinely different things rather than two spellings of the same
	// call; which one is written back is read off the node itself, not off
	// the dialect's usual (single) choice of bracket.
	if bracket, _ := e.Args["bracket_notation"].(bool); bracket {
		return "ARRAY[" + g.list(e) + "]"
	}
	return g.tables.ArrayOpen + g.list(e) + g.tables.ArrayClose
}

func holdsAQuery(e *Expression) bool {
	if e == nil {
		return false
	}
	switch e.Class {
	case "Select", "Subquery", "Union", "Except", "Intersect":
		return true
	case "Paren":
		inner, _ := e.Args["this"].(*Expression)
		return holdsAQuery(inner)
	}
	return false
}

// writeBracket is reached only where the dialect does NOT rewrite a subscript;
// the parser refuses it where it does, so nothing here has to shift an index.
func (g *generator) writeBracket(e *Expression) string {
	// A dialect may write a subscript as a CALL: Databricks renders a Bracket
	// as ELEMENT_AT(x, i). Its own spelling wins where it has one, or the port
	// would emit `x[i]` for a statement the reference writes as a function.
	if spec, ok := g.functionSpelling(e); ok {
		return g.namedFunction(e, spec)
	}
	// Written back in the dialect's own numbering: the parser subtracted the
	// offset, so writing adds it again. Without this the port read `a[1]`
	// correctly and then wrote `a[0]`, which is a different element.
	this, _ := e.Args["this"].(*Expression)
	items, _ := e.Args["expressions"].([]*Expression)
	shifted, ok := ApplyIndexOffset(this, items, g.tables.IndexOffset, g.dialect)
	if !ok {
		return g.fail("subscript the port cannot type")
	}
	parts := make([]string, 0, len(shifted))
	for _, item := range shifted {
		parts = append(parts, g.node(item))
	}
	// The base is written as an OPERAND: a DuckDB arrow extraction under a
	// subscript takes parentheses, or `(c -> '$.a')[1]` comes back as
	// `c -> '$.a'[1]`, which subscripts the path instead of the result.
	return g.childOperand(e) + "[" + strings.Join(parts, ", ") + "]"
}

func (g *generator) writeSlice(e *Expression) string {
	out := g.child(e, "this") + ":" + g.child(e, "expression")
	// A third bound is the step: `[:-1:-1]` walks backward. Absent, the
	// slice stays the two-bound form it already wrote.
	if step := g.child(e, "step"); step != "" {
		out += ":" + step
	}
	return out
}

// writeQuantifier writes ALL or ANY before its operand. The two are spaced
// differently -- `ALL (x)` and `ANY(x)` -- and that is a property of the class,
// not of the operator above it. Comparing an ALL against an ANY suggested
// otherwise, and this used to refuse on the strength of that.
func (g *generator) writeQuantifier(e *Expression) string {
	this, _ := e.Args["this"].(*Expression)
	if this == nil {
		return g.fail("quantifier without an operand")
	}
	// Over a query the spacing and the parentheses both differ from the array
	// form, so it takes its own template. The template supplies the
	// parentheses, which is why a Subquery operand is unwrapped first rather
	// than rendered -- otherwise the query arrives already parenthesised and
	// comes out with two pairs.
	inner, key := this, e.Class+"Unwrapped"
	if inner.Class == "Subquery" {
		// A subquery arrives with its own parentheses; a bare query does not,
		// and the reference spaces the two differently -- `ANY (SELECT 1)`
		// against `ANY(SELECT 1)`. Both spellings are probed.
		inner, _ = inner.Args["this"].(*Expression)
		key = e.Class
	}
	if inner != nil && isQuery(inner) {
		tmpl, ok := g.tables.QuantifierQuerySQL[key]
		if !ok {
			return g.fail("quantifier over a query")
		}
		return strings.ReplaceAll(tmpl, "{query}", g.node(inner))
	}
	// An operand that brings its own parentheses is written tight against the
	// word and one that does not is spaced: `ANY(x)` but `ANY ('a', 'b')`.
	// Both spellings are probed; the condition is the reference's own.
	spelling := e.Class
	if inner != nil && inner.Class != "Paren" {
		spelling = e.Class + "Value"
	}
	prefix, found := g.tables.QuantifierSQL[spelling]
	if !found {
		if prefix, found = g.tables.QuantifierSQL[e.Class]; !found {
			return g.fail("quantifier")
		}
	}
	return prefix + g.child(e, "this")
}

// isQuery reports whether a node is a query rather than a value.
func isQuery(e *Expression) bool {
	switch e.Class {
	case "Select", "Union", "Intersect", "Except":
		return true
	}
	return false
}

// writeWindow writes the OVER clause. A named window (`OVER w`) carries an
// alias instead of a body.
func (g *generator) writeWindow(e *Expression) string {
	// A NAMED window -- one entry of a WINDOW clause -- is the same node with
	// the name where the call would be and no OVER. `over` says which.
	out := g.child(e, "this") + " OVER "
	if _, over := e.Args["over"].(string); !over {
		out = g.child(e, "this") + " AS "
	}
	alias := g.child(e, "alias")
	partitionItems, _ := e.Args["partition_by"].([]*Expression)
	order := g.child(e, "order")
	spec := g.child(e, "spec")
	// `OVER w` names a window defined elsewhere and adds nothing of its
	// own -- bare, with no parentheses at all. `OVER (w ORDER BY y)` names
	// one and EXTENDS it, and needs both: the base window is the first
	// thing inside the parens, ahead of whatever this instance adds.
	if alias != "" && len(partitionItems) == 0 && order == "" && spec == "" {
		return out + alias
	}
	parts := []string{}
	if alias != "" {
		parts = append(parts, alias)
	}
	if len(partitionItems) > 0 {
		rendered := make([]string, 0, len(partitionItems))
		for _, item := range partitionItems {
			rendered = append(rendered, g.node(item))
		}
		parts = append(parts, "PARTITION BY "+strings.Join(rendered, ", "))
	}
	if order != "" {
		parts = append(parts, order)
	}
	if spec != "" {
		parts = append(parts, spec)
	}
	return out + "(" + strings.Join(parts, " ") + ")"
}

// writeWindowSpec writes the frame. A single bound is written back in the
// BETWEEN form with CURRENT ROW supplied, which is what the reference does:
// `ROWS 3 PRECEDING` comes back as `ROWS BETWEEN 3 PRECEDING AND CURRENT ROW`.
func (g *generator) writeWindowSpec(e *Expression) string {
	kind, _ := e.Args["kind"].(string)
	start := g.frameBound(e, "start", "start_side")
	end := g.frameBound(e, "end", "end_side")
	if end == "" {
		end = "CURRENT ROW"
	}
	if start == "" {
		return g.fail("WindowSpec without a start")
	}
	out := kind + " BETWEEN " + start + " AND " + end
	// Which rows near the current one are left OUT of the frame. Dropping
	// the words puts them back in, which is a different answer.
	if exclude := g.child(e, "exclude"); exclude != "" {
		out += " EXCLUDE " + exclude
	}
	return out
}

func (g *generator) frameBound(e *Expression, key, sideKey string) string {
	var text string
	switch v := e.Args[key].(type) {
	case string:
		text = v
	case *Expression:
		text = g.node(v)
	}
	if text == "" {
		return ""
	}
	if side, _ := e.Args[sideKey].(string); side != "" {
		return text + " " + side
	}
	return text
}

func (g *generator) writeVar(e *Expression) string {
	name, _ := e.Args["this"].(string)
	return name
}

// writeInterval puts the unit where the dialect puts it: PostgreSQL writes
// `INTERVAL '1 DAY'`, everyone else `INTERVAL '1' DAY`. A span (HOUR TO
// SECOND) is never folded into the string.
// timePartSingulars is the reference's own `TIME_PART_SINGULARS` -- a fixed
// reference-level constant no dialect overrides, so it is written out once
// here rather than generated.
var timePartSingulars = map[string]string{
	"MICROSECONDS": "MICROSECOND", "SECONDS": "SECOND", "MINUTES": "MINUTE",
	"HOURS": "HOUR", "DAYS": "DAY", "WEEKS": "WEEK", "MONTHS": "MONTH",
	"QUARTERS": "QUARTER", "YEARS": "YEAR",
}

func (g *generator) writeInterval(e *Expression) string {
	// Two dialects rewrite a unit they have no spelling for -- QUARTER as
	// three months, WEEK as seven days -- which this port does not do, so
	// the interval is refused there rather than written as it stood.
	if unit, _ := e.Args["unit"].(*Expression); unit != nil {
		name, _ := unit.Args["this"].(string)
		switch strings.ToUpper(name) {
		case "QUARTER":
			switch g.dialect {
			case "postgres", "redshift", "materialize", "risingwave":
				return g.fail("an INTERVAL in QUARTERs, which this dialect writes as months")
			}
		case "WEEK":
			if isPrestoFamily(g.dialect) {
				return g.fail("an INTERVAL in WEEKs, which this dialect writes as days")
			}
		}
	}
	this, _ := e.Args["this"].(*Expression)
	unit, _ := e.Args["unit"].(*Expression)
	if unit == nil {
		return "INTERVAL " + g.node(this)
	}
	unitSQL := g.node(unit)
	if !g.tables.IntervalAllowsPluralForm {
		if singular, ok := timePartSingulars[unitSQL]; ok {
			unitSQL = singular
		}
	}
	if g.tables.IntervalUnitInsideString && unit.Class == "Var" &&
		this != nil && this.Class == "Literal" && this.Args["is_string"] == true {
		text, _ := this.Args["this"].(string)
		return "INTERVAL '" + escapeStringBody(text, g.cfg.StringEscapePreferred) +
			" " + unitSQL + "'"
	}
	// The reference's own UNWRAPPED_INTERVAL_VALUES: a plain column, a
	// literal, a negation or an already-parenthesised expression writes as
	// itself, and anything else -- `2 * 2` -- is wrapped in parens, since
	// nothing about INTERVAL's own grammar otherwise says where the
	// quantity ends and the unit begins.
	quantitySQL := g.node(this)
	if this != nil {
		switch this.Class {
		case "Column", "Literal", "Neg", "Paren":
		default:
			quantitySQL = "(" + quantitySQL + ")"
		}
	}
	return "INTERVAL " + quantitySQL + " " + unitSQL
}

func (g *generator) writeIntervalSpan(e *Expression) string {
	return g.child(e, "this") + " TO " + g.child(e, "expression")
}

// writeLambda: one parameter is written bare, more than one parenthesised --
// `x -> x > 1` and `(x, y) -> x > y`.
func (g *generator) writeLambda(e *Expression) string {
	params, _ := e.Args["expressions"].([]*Expression)
	rendered := make([]string, 0, len(params))
	for _, prm := range params {
		rendered = append(rendered, g.node(prm))
	}
	head := strings.Join(rendered, ", ")
	// A lambda written with the keyword and a colon is written back that way,
	// unwrapped however many parameters it has. The template is the dialect's
	// own, read off a rendered node; a dialect that has no spelling of its own
	// drops the distinction and writes the arrow, which is what the empty
	// template means.
	if colon, _ := e.Args["colon"].(bool); colon && g.tables.ColonLambdaWrite != "" {
		out := strings.ReplaceAll(g.tables.ColonLambdaWrite, "{expressions}", head)
		return strings.ReplaceAll(out, "{this}", g.child(e, "this"))
	}
	if len(params) != 1 {
		head = "(" + head + ")"
	}
	return head + " -> " + g.child(e, "this")
}

// writeSyntaxFunction fills the template the reference itself produced for
// this class, this dialect and this set of present arguments. None of these is
// written `NAME(a, b, c)` and no two dialects agree -- DuckDB writes STRPOS,
// T-SQL CHARINDEX, PostgreSQL POSITION(a IN b) -- so nothing here is spelled
// out, only substituted.
func (g *generator) writeSyntaxFunction(e *Expression) string {
	if out, ok := g.syntaxTemplate(e); ok {
		return out
	}
	return g.fail(e.Class)
}

// syntaxTemplate fills the template recorded for this class and this set of
// present arguments, or reports that there is none.
func (g *generator) syntaxTemplate(e *Expression) (string, bool) {
	if g.refuseSensitive(e) {
		return "", true
	}
	present := map[string]bool{}
	for key, value := range e.Args {
		switch v := value.(type) {
		case *Expression:
			if v != nil {
				present[key] = true
			}
		case []*Expression:
			if len(v) > 0 {
				present[key] = true
			}
		case string:
			if v != "" {
				present[key] = true
			}
		case bool:
			// A flag counts. `WITH UNIQUE KEYS` is carried as one, and with
			// bools invisible here the template that writes only the pairs
			// matched a node that also carried the flag -- and DROPPED it,
			// writing a statement that says something else.
			if v {
				present[key] = true
			}
		}
	}
	for _, candidate := range g.tables.SyntaxSQL[e.Class] {
		if len(candidate.Keys) != len(present) {
			continue
		}
		// Never write a call the PARSER would refuse to read. T-SQL spells a
		// Sha as `HASHBYTES('SHA1', x)`, and HASHBYTES is a builder that
		// inspects its first argument to decide the class -- which the port
		// refuses rather than half-implement. Writing it anyway produced SQL
		// the port could not read back: the generator fuzzer found it, and
		// the adjudicator called it the port's own.
		if g.parserWouldRefuse(templateName(candidate.Template)) {
			continue
		}
		// A template recorded for an argument that already carries the
		// dialect's own coercion writes it as it stands. An argument WITHOUT
		// that cast gets it here: DuckDB writes `BOOL_OR(CAST(x AS BOOLEAN))`
		// whatever it is given, so adding the cast and writing the plain
		// template says exactly what the dialect says.
		e = g.withCoercions(e)
		// A template that starts with an argument writes it with nothing in
		// front, so an operand that would need brackets is refused rather than
		// written flat -- the template knows no precedence.
		if strings.HasPrefix(candidate.Template, "{") {
			key := candidate.Template[1:strings.Index(candidate.Template, "}")]
			child, _ := e.Args[key].(*Expression)
			if child != nil && !isSafeLeadingOperand(g, child) {
				continue
			}
		}
		matches := true
		for _, key := range candidate.Keys {
			if !present[key] {
				matches = false
				break
			}
		}
		// A value the template does not SHOW is a condition on it: LTRIM and
		// RTRIM are the same class and the same argument keys, and only the
		// position tells them apart.
		for _, req := range candidate.Required {
			// Not a string comparison: a requirement can be a FLAG now, and
			// a bool compared as a string never matched -- which refused
			// every JSON_OBJECT, whose node always carries two of them.
			if !g.sameConst(e.Args[req.Key], req.Value) {
				matches = false
				break
			}
		}
		if !matches {
			continue
		}
		out := candidate.Template
		// Left to right, the order the text is READ in. Some of what a writer
		// records while rendering is positional -- a dollar already written
		// pairs with the next one and opens a quote -- so filling the markers
		// in the order they were measured rather than the order they appear
		// let a later operand be written before an earlier one.
		marked := append([]string(nil), candidate.Marked...)
		sort.SliceStable(marked, func(i, j int) bool {
			return strings.Index(candidate.Template, "{"+marked[i]+"}") <
				strings.Index(candidate.Template, "{"+marked[j]+"}")
		})
		for _, key := range marked {
			marker := "{" + key + "}"
			// A marker the template QUOTES wants the argument's name, not its
			// rendering: `DATE_TRUNC('{unit}', x)` around a string literal
			// would otherwise write ''ISOWEEK''.
			if quoted := strings.Contains(out, "'"+marker+"'"); quoted {
				if child, _ := e.Args[key].(*Expression); child != nil {
					out = strings.ReplaceAll(out, marker,
						escapeStringBody(child.Name(), g.cfg.StringEscapePreferred))
					continue
				}
			}
			var text string
			switch v := e.Args[key].(type) {
			case *Expression:
				text = g.coerceArgument(e, key, g.node(v))
				// An operand the dialect brackets by PRECEDENCE: DuckDB
				// writes `d + INTERVAL 1 DAY` for a literal and
				// `d + INTERVAL (x) DAY` for anything else. Which keys
				// those are was measured beside the template; whether THIS
				// operand needs them is the same question every operator
				// asks of its right-hand side.
				if bracketsByPrecedence(candidate.Bracketed, key) && !isAtomForOperator(v) &&
					!writesAsACall(text) {
					text = "(" + text + ")"
				}
			case []*Expression:
				parts := make([]string, 0, len(v))
				for _, item := range v {
					parts = append(parts, g.node(item))
				}
				text = strings.Join(parts, g.exprListSep(e, key))
			case string:
				text = v
			}
			// A marker that follows another marker with nothing between them
			// takes its separator FROM the child: the reference writes a
			// clause with a leading space, and the probe recorded the
			// template from a placeholder that had none. Without this,
			// `JSON_ARRAYAGG({this}{order})` wrote `JSON_ARRAYAGG(cORDER BY
			// c)` -- one token where there were two.
			if text != "" && strings.Contains(candidate.Template, "}"+marker) &&
				!strings.HasPrefix(text, " ") {
				text = " " + text
			}
			// And a marker that renders to NOTHING takes its separator with
			// it. That is the reference's own idiom -- `self.seg(x) if x else
			// ""` -- and without it an empty Credentials left `COPY x FROM
			// 'f'  WITH (...)` with two spaces in the middle.
			if text == "" && strings.Contains(out, " "+marker) {
				out = strings.ReplaceAll(out, " "+marker, "")
				continue
			}
			out = strings.ReplaceAll(out, marker, text)
		}
		return out, true
	}
	return "", false
}

// bracketsByPrecedence reports whether a template wraps this key's operand in
// parentheses where it is not an atom.
func bracketsByPrecedence(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// withCoercions is this node with the casts the dialect applies to it already
// in place, so the spelling recorded for that shape writes it exactly.
//
// The dialect adds them whatever it is given -- DuckDB writes
// `BOOL_OR(CAST(x AS BOOLEAN))` for any argument at all -- so an argument that
// already carries one is left alone and one that does not is given it. A copy,
// so the tree the caller holds keeps the arguments it was built with.
func (g *generator) withCoercions(e *Expression) *Expression {
	coerced := e
	for key, types := range g.tables.CastIdempotentTypes[e.Class] {
		child, _ := e.Args[key].(*Expression)
		if child == nil || len(types) == 0 || castsToOneOf(child, types) {
			continue
		}
		if coerced == e {
			coerced = e.shallowCopy()
		}
		coerced.Set(key, New("Cast", Arg{"this", child},
			Arg{"to", New("DataType", Arg{"this", DataTypeKind(types[0])})}))
	}
	return coerced
}

// coerceArgument wraps an argument the way this dialect wraps one cast to that
// type, where the wrapper is more than a cast: DuckDB rounds a float into a
// BIT_OR and casts a decimal without rounding, so which of the two applies is
// the argument's own type.
func (g *generator) coerceArgument(e *Expression, key string, text string) string {
	child, _ := e.Args[key].(*Expression)
	wrapper, known := g.tables.CastCoercions[e.Class][argCount(e)][key][castTargetOf(child)]
	if !known {
		return text
	}
	return strings.ReplaceAll(wrapper, "{arg}", text)
}

// writeCreateAsSelectInto writes `CREATE TABLE t AS <query>` the way a dialect
// that has no such statement says it: `SELECT * INTO t FROM (<query>) AS temp`.
//
// The query is wrapped so the columns it names are the ones the new table
// gets, and the wrapper is called `temp` -- a name the reference supplies, not
// one the statement carried.
func (g *generator) writeCreateAsSelectInto(e *Expression) string {
	query, _ := e.Args["expression"].(*Expression)
	this, _ := e.Args["this"].(*Expression)
	target := createdTable(this)
	if query == nil || target == nil {
		return g.fail(e.Class + " as a query with nothing to name")
	}
	if g.tables.TruncatesCatalog && namesACatalog(target) {
		target = withoutCatalog(target)
	}
	// A query that is not already wrapped becomes a subquery; one that is
	// stays as it stands.
	wrapped := query
	if query.Class != "Subquery" {
		wrapped = New("Subquery", Arg{"this", query})
	}
	wrapped = wrapped.shallowCopy()
	wrapped.Set("alias", New("TableAlias", Arg{"this",
		New("Identifier", Arg{"this", "temp"}, Arg{"quoted", false})}))
	into := New("Into", Arg{"this", target},
		Arg{"temporary", g.hasTemporaryProperty(e)})
	return g.node(New("Select",
		Arg{"expressions", []*Expression{New("Star")}},
		Arg{"into", into},
		Arg{"from_", New("From", Arg{"this", wrapped})}))
}

// writeTableAlias writes the alias and, when it has one, the column list that
// names what it aliases: `x AS y(a, b)`.
func (g *generator) writeTableAlias(e *Expression) string {
	out := g.child(e, "this")
	columns, _ := e.Args["columns"].([]*Expression)
	if len(columns) == 0 {
		return out
	}
	rendered := make([]string, 0, len(columns))
	for _, c := range columns {
		rendered = append(rendered, g.node(c))
	}
	return out + "(" + strings.Join(rendered, ", ") + ")"
}

// writeStruct writes a struct literal. Its fields are FIELDS however deep
// inside a call the struct sits, so the named-argument spelling is put down
// here rather than carried in from above.
func (g *generator) writeStruct(e *Expression) string {
	was := g.inCallArgs
	g.inCallArgs = false
	// Every field needs a KEY only where the dialect spells the whole thing
	// `{'k': v}` -- DuckDB's own field template quotes the name, which is
	// how it is told apart from `STRUCT({value} AS {key})` elsewhere, where
	// a field with no name of its own is written bare, positionally.
	quotesKeys := strings.Contains(g.tables.StructFieldTemplate, "{name}")
	items, _ := e.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(items))
	for i, item := range items {
		if quotesKeys && item != nil && item.Class != "PropertyEQ" {
			// A field with no name of its own takes the key from its OWN
			// `this`, when that is an Identifier -- a bare column names
			// itself, `x` and `a.b` alike. Anything else -- a literal, a
			// call like `*COLUMNS(...)` -- has none, and gets a positional
			// one instead: `_0`, `_1` and so on, the same as the reference.
			name := "_" + strconv.Itoa(i)
			if this, _ := item.Args["this"].(*Expression); this != nil && this.Class == "Identifier" {
				name = this.Name()
			}
			item = New("PropertyEQ",
				Arg{"this", New("Identifier", Arg{"this", name}, Arg{"quoted", false})},
				Arg{"expression", item})
		}
		parts = append(parts, g.node(item))
	}
	out := strings.ReplaceAll(g.tables.StructTemplate, "{fields}", strings.Join(parts, ", "))
	g.inCallArgs = was
	return out
}

// writePropertyEQ writes a struct entry. The key is an Identifier in the tree
// and a quoted string on the page.
func (g *generator) writePropertyEQ(e *Expression) string {
	key, _ := e.Args["this"].(*Expression)
	name := ""
	if key != nil {
		name, _ = key.Args["this"].(string)
	}
	// The same node has two spellings, and the PARENT decides which. As a
	// field of a struct it is `'k': v`; as a named ARGUMENT of a call it is
	// `k := v`, the way it was written.
	if g.inCallArgs {
		return g.node(key) + " := " + g.child(e, "expression")
	}
	// Only a Struct rewrites its PropertyEQ children (struct_sql); anywhere
	// else the node is a plain assignment -- `SELECT @v := 1`.
	if e == g.root || (e.Parent != nil && e.Parent.Class != "Struct") {
		// Materialize spells the assignment `=>`, which this port does not.
		if g.dialect == "materialize" {
			return g.fail(e.Class + " assignment, which this dialect writes as =>")
		}
		return g.node(key) + " := " + g.child(e, "expression")
	}
	// Presto and Trino write a struct with named fields as a CAST to a typed
	// ROW, which needs the field types this port does not infer.
	if isPrestoFamily(g.dialect) {
		return g.fail(e.Class + " named struct field, which this dialect writes as a typed ROW")
	}
	// As a FIELD it takes the dialect's own spelling, and the two dialects
	// disagree about more than punctuation: one writes the value first and
	// names it after, the other writes the key first and quotes it as a
	// string. Both templates are the reference's, read off a rendered node.
	out := strings.ReplaceAll(g.tables.StructFieldTemplate, "{value}", g.child(e, "expression"))
	out = strings.ReplaceAll(out, "{name}", escapeStringBody(name, g.cfg.StringEscapePreferred))
	return strings.ReplaceAll(out, "{key}", g.node(key))
}

func (g *generator) writeFilter(e *Expression) string {
	return g.child(e, "this") + " FILTER(" + g.child(e, "expression") + ")"
}

// keyDelimiter reports the quote a JSON path form wraps its key in, or "" if
// it wraps it in nothing. Databricks writes a key as bare text and has none.
func keyDelimiter(form string) string {
	at := strings.Index(form, "{key}")
	if at <= 0 {
		return ""
	}
	switch form[at-1] {
	case '"', '\'':
		return form[at-1 : at]
	}
	return ""
}

// writeJSONPath assembles a path from the pieces the dialect uses. DuckDB
// quotes the whole thing and keeps the $ root; Databricks does neither, and
// the two spell a key needing quotes differently.
func (g *generator) writeJSONPath(e *Expression) string {
	parts, _ := e.Args["expressions"].([]*Expression)
	// A path does not render the same wherever it appears: Databricks writes
	// the same one as `c1:item[1].price` under a JSONExtract and as
	// `'$.item[1].price'` under a JSONExtractScalar. The owner is what says
	// which, and only the separators change.
	pieces := g.tables.JSONPath
	// A quote in a key is doubled only where the path is written INSIDE a
	// string. Databricks' colon form is bare SQL, so `col:["fr'uit"]` keeps
	// its quote; an empty escape set is not the same thing, since that still
	// means "double it".
	escapeQuote := true
	if over, ok := g.tables.JSONPathByClass[g.pathOwner]; ok {
		pieces.Key, pieces.Subscript, pieces.QuotedKey = over.Key, over.Subscript, over.QuotedKey
		pieces.KeyAfter = over.KeyAfter
		escapeQuote = over.EscapesQuote
	}
	keys := 0
	out := pieces.Open
	for _, part := range parts {
		switch part.Class {
		case "JSONPathRoot":
			// The root is already in Open.
		case "JSONPathKey", "JSONPathSubscript":
			// A WILDCARD stands where a name or an index would: `$.y.*` and
			// `$.y[*]`. It carries no text of its own, so it is written by
			// putting the star in the slot rather than by escaping anything.
			if inner, ok := part.Args["this"].(*Expression); ok && inner != nil {
				if inner.Class != "JSONPathWildcard" {
					return g.fail(inner.Class + " in a JSON path")
				}
				form := pieces.Key
				if part.Class == "JSONPathSubscript" {
					form = pieces.Subscript
				}
				form = strings.ReplaceAll(form, "{key}", "*")
				out += strings.ReplaceAll(form, "{index}", "*")
				continue
			}
			if part.Class == "JSONPathSubscript" {
				n, _ := part.Args["this"].(int)
				out += strings.ReplaceAll(pieces.Subscript,
					"{index}", strconv.Itoa(n))
				continue
			}
			// The whole path is written INSIDE a string literal, so a quote
			// in a key has to be escaped for that literal or the statement
			// ends early. `j -> '"a''b"'` came out with an unterminated
			// string, which the generator fuzzer found by feeding a path made
			// of quote characters.
			name, _ := part.Args["this"].(string)
			// The separator before the FIRST key is not always the one before
			// the rest: Databricks writes `c1:item.price`, a colon and then a
			// dot. Probed from one key alone, every later separator was
			// missing and `c1:item[1].price` came out `c1:item[1]price`.
			form := pieces.Key
			if keys > 0 && pieces.KeyAfter != "" {
				form = pieces.KeyAfter
			}
			keys++
			// A key the SOURCE quoted stays quoted, whatever it looks like:
			// `raw:store['bicycle']` is written `raw:store["bicycle"]`, not
			// `raw:store.bicycle`. The colon form records that on the segment
			// where the arrow form does not, so a bare-looking name is only
			// bare when nothing says otherwise.
			quoted, hasFlag := part.Args["quoted"].(bool)
			if (hasFlag && quoted) || !isBareIdentifier(name) {
				form = pieces.QuotedKey
			}
			body := name
			// A key written INSIDE quotes has those quotes escaped in it,
			// with a backslash: the reference writes `["x \"y\""]`. Which
			// character to escape is read off the form itself rather than
			// recorded again -- whatever the form puts against the key is
			// what would end the key early. Found by the generator fuzzer,
			// which wrote a path key holding the quote that delimits it.
			if delimiter := keyDelimiter(form); delimiter != "" {
				body = strings.ReplaceAll(body, delimiter, "\\"+delimiter)
			}
			if escapeQuote {
				body = escapeStringBody(body, g.cfg.StringEscapePreferred)
			}
			segment := strings.ReplaceAll(form, "{key}", body)
			// A segment that renders to NOTHING cannot be read back.
			// Databricks spells a key as bare text with no delimiter, so a key
			// with no name leaves `0:` -- which the reference accepts and this
			// port does not. The test is on what was WRITTEN, not on the name:
			// where the form carries a separator, an empty key survives it.
			//
			// Found by the generator fuzzer on `0->''`.
			if segment == "" {
				return g.fail("a JSON path key that writes nothing")
			}
			out += segment
		case "JSONPathUnion":
			out += g.jsonPathUnion(part)
		default:
			return g.fail(part.Class)
		}
	}
	// A path that writes NOTHING cannot be read back. Databricks spells the
	// root as the empty string and a key as bare text, so `0 -> ''` -- whose
	// path is a bare root -- comes out `0:`, which the reference accepts and
	// this port does not. Dialects that spell the root `$` are unaffected,
	// which is why the test is on what was written rather than on the parts.
	//
	// Found by the generator fuzzer.
	if out+pieces.Close == "" {
		return g.fail("a JSON path that writes nothing")
	}
	return out + pieces.Close
}

// jsonPathUnion writes a bracket of several indexes or keys with no
// space after the comma: $[1,0] and $["a",""]. A string keeps its quotes,
// and a quote inside one is escaped. Anything else is not one of those.
func (g *generator) jsonPathUnion(part *Expression) string {
	items, ok := part.Args["expressions"].([]any)
	if !ok || len(items) == 0 {
		return g.fail("a JSON path union with no members")
	}
	bits := make([]string, len(items))
	for i, item := range items {
		switch v := item.(type) {
		case int:
			bits[i] = strconv.Itoa(v)
		case string:
			bits[i] = `"` + strings.ReplaceAll(v, `"`, `\"`) + `"`
		default:
			return g.fail("a JSON path union member")
		}
	}
	return "[" + strings.Join(bits, ",") + "]"
}

// writeJSONExtractOp writes `->` and `->>` the way the dialect writes them,
// where it writes them as an operator at all. PostgreSQL explodes the path
// into one argument per part and T-SQL duplicates the whole expression into
// ISNULL(JSON_QUERY, JSON_VALUE); neither has a template, so both refuse.
//
// The left side must be an ATOM. The reference parenthesises by precedence and
// a template substitutes text knowing none, so anything that could need
// brackets is refused rather than written flat.
func (g *generator) writeJSONExtractOp(e *Expression) string {
	// Trino's JSON_QUERY: the same node as an extraction, flagged, with the
	// wrapper, quote and error clauses written inside the call.
	if q, _ := e.Args["json_query"].(bool); q {
		if g.dialect != "trino" {
			return g.fail("JSON_QUERY, which this dialect does not write")
		}
		path, _ := e.Args["expression"].(*Expression)
		if path == nil {
			return g.fail("JSON_QUERY without a path")
		}
		text := g.node(path)
		if option := g.child(e, "option"); option != "" {
			text += " " + option
		}
		if quote := g.child(e, "quote"); quote != "" {
			text += " " + quote
		}
		if on := g.child(e, "on_condition"); on != "" {
			text += " " + on
		}
		return "JSON_QUERY(" + g.child(e, "this") + ", " + text + ")"
	}
	// A dialect with no ONE call that reads both an object and a scalar out
	// of JSON asks both and takes whichever is not null, writing the value
	// and the path twice. One node, two calls: a spelling rather than a
	// rewrite, so the template carries the operand in both places.
	if twice, ok := g.tables.JSONExtractTwiceSQL[e.Class]; ok && twice != "" {
		return g.writeJSONExtractTwice(e, twice)
	}
	// A dialect with no single path literal writes one operator -- or one
	// argument -- PER PART, so the node has to be folded rather than spelled.
	if per, ok := g.tables.JSONPerPartSQL[e.Class]; ok {
		// A path that is not a PATH has no parts to spread, so the per-part
		// form has nothing to do with it: the reference writes the ordinary
		// operator there instead, and only reaches for the call when there
		// are parts -- or further keys beside the first.
		path, _ := e.Args["expression"].(*Expression)
		extras, _ := e.Args["expressions"].([]*Expression)
		if len(extras) == 0 && (path == nil ||
			(path.Class != "JSONPath" && path.Class != "Variadic")) {
			// The chain template spells one key; with the quotes off it is
			// the operator itself, which is what stands between the value
			// and whatever was written where a path would go.
			return g.writeJSONOperand(e,
				strings.ReplaceAll(per.Chain, "'{part}'", "{path}"))
		}
		return g.writeJSONPerPart(e, per)
	}
	form, ok := g.tables.JSONExtractSQL[e.Class]
	if !ok {
		return g.fail(e.Class)
	}
	// A class whose path is written with its own separators brings its own
	// call too: the two were measured from one rendering, and mixing a form
	// probed against the standalone pieces with corrected pieces writes the
	// dot after the root twice.
	if over, ok := g.tables.JSONPathByClass[e.Class]; ok && over.Form != "" {
		form = over.Form
	}
	this, _ := e.Args["this"].(*Expression)
	if !isAtomForOperator(this) && !writesAsACall(g.node(this)) {
		return g.fail(e.Class + " over a compound expression")
	}
	path, _ := e.Args["expression"].(*Expression)
	// Anything that is not a PATH is written where the path would go, exactly
	// as it was read. A path the reference could not read stays the string it
	// was written as -- `0 -> '[""@""]'` -- and so does an operand that was
	// never a path to begin with: `'{"x": 1}' -> c` keeps the column. The
	// operand has to be an atom, because the form around it is an operator
	// and a template substitutes text knowing no precedence.
	if path != nil && path.Class != "JSONPath" {
		// A call whose path form QUOTES its argument needs the other form
		// here, or a column comes out as the string `'$path_col'`.
		if over, ok := g.tables.JSONPathByClass[e.Class]; ok {
			if over.PlainForm == "" {
				return g.fail(e.Class + " over a path it cannot write plainly")
			}
			form = over.PlainForm
		}
		out := g.writeJSONOperand(e, form)
		// Further paths beyond the first ride along as extra call arguments.
		if extras, _ := e.Args["expressions"].([]*Expression); len(extras) > 0 && strings.HasSuffix(out, ")") {
			parts := make([]string, 0, len(extras))
			for _, x := range extras {
				parts = append(parts, g.node(x))
			}
			out = out[:len(out)-1] + ", " + strings.Join(parts, ", ") + ")"
		}
		return out
	}
	if path == nil || path.Class != "JSONPath" {
		return g.fail(e.Class + " without a path")
	}
	out := strings.ReplaceAll(form, "{this}", g.node(this))
	// The path's separators depend on the call it lands in, so the owner is
	// set while it renders and restored after -- a chain writes one extraction
	// inside another and the inner one must not keep the outer one's spelling.
	saved := g.pathOwner
	g.pathOwner = e.Class
	text := g.node(path)
	// Further paths beyond the first ride along as extra call arguments.
	if extras, _ := e.Args["expressions"].([]*Expression); len(extras) > 0 && strings.HasSuffix(form, "{path})") {
		for _, x := range extras {
			text += ", " + g.node(x)
		}
	}
	g.pathOwner = saved
	return strings.ReplaceAll(out, "{path}", text)
}

// writeJSONOperand writes an extraction whose right-hand side is an ORDINARY
// expression rather than a path -- `'{"x": 1}' -> c` keeps the column, and a
// path the reference could not read stays the string it was written as.
//
// The operand has to be an atom, because the form around it is an operator and
// a template substitutes text knowing no precedence.
func (g *generator) writeJSONOperand(e *Expression, form string) string {
	this, _ := e.Args["this"].(*Expression)
	path, _ := e.Args["expression"].(*Expression)
	if !isAtomForOperator(this) && !writesAsACall(g.node(this)) {
		return g.fail(e.Class + " over a compound expression")
	}
	if path == nil {
		return g.fail(e.Class + " without a path")
	}
	// The path may be a CALL or an array LITERAL rather than a leaf --
	// `CONCAT('$.', field_name)` builds one and `['$.a', '$.b']` names
	// several -- and both carry their own delimiters, so neither needs
	// brackets beside an operator.
	text := g.node(path)
	if !isAtomForOperator(path) && !writesAsACall(text) && !writesAsAList(text) &&
		path.Class != "Not" {
		return g.fail(e.Class + " over a compound path")
	}
	// The RIGHT operand is parenthesised where the left is not: the reference
	// writes `a -> (b * c)` but `POWER(0, 0) -> '$'`. That is what
	// left-associativity looks like written down -- the left side cannot
	// re-associate and the right side can.
	if isA("Binary", path) || path.Class == "Not" {
		// A NOT binds looser than the arrow too, so it takes the same
		// brackets on the right that an operator does.
		text = "(" + text + ")"
	}
	out := strings.ReplaceAll(form, "{this}", g.node(this))
	return strings.ReplaceAll(out, "{path}", text)
}

// writeJSONExtractTwice writes the extraction as the pair of calls a dialect
// needs when neither alone will do.
//
// Both calls take the same value and the same path, so the operand is written
// once and substituted twice -- and it must be one a CALL can hold, which
// anything can, so nothing is refused here for its shape.
func (g *generator) writeJSONExtractTwice(e *Expression, form string) string {
	path, _ := e.Args["expression"].(*Expression)
	if path == nil {
		return g.fail(e.Class + " without a path")
	}
	this, _ := e.Args["this"].(*Expression)
	// The value is written TWICE, so an operand that is itself written twice
	// doubles again: a chain of twenty extractions would be written a million
	// times over. The reference does that too and the fuzzer ran out of
	// memory on it; the port declines rather than emitting SQL whose size
	// grows like that.
	if holdsAnExtraction(this) {
		return g.fail(e.Class + " over another, which this dialect would write twice over")
	}
	saved := g.pathOwner
	g.pathOwner = e.Class
	text := g.node(path)
	g.pathOwner = saved
	out := strings.ReplaceAll(form, "{this}", g.child(e, "this"))
	return strings.ReplaceAll(out, "{path}", text)
}

// holdsAnExtraction reports whether a node is, or contains, a JSON extraction.
func holdsAnExtraction(e *Expression) bool {
	if e == nil {
		return false
	}
	if e.Class == "JSONExtract" || e.Class == "JSONExtractScalar" {
		return true
	}
	for _, key := range e.Keys {
		switch v := e.Args[key].(type) {
		case *Expression:
			if holdsAnExtraction(v) {
				return true
			}
		case []*Expression:
			for _, item := range v {
				if holdsAnExtraction(item) {
					return true
				}
			}
		}
	}
	return false
}

// writesAsAList reports whether a rendering is one bracketed group -- an array
// literal -- and so needs no brackets beside an operator.
func writesAsAList(text string) bool {
	if !strings.HasPrefix(text, "[") || !strings.HasSuffix(text, "]") {
		return false
	}
	depth := 0
	for i, r := range text {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i == len(text)-1
			}
		}
	}
	return false
}

// isAtomForOperator reports whether a node needs no parentheses beside an
// operator, whatever the precedence table says.
//
// A JSON extract counts: `j -> 'a' -> 'b'` nests to the left and the reference
// writes it flat, so refusing a chain because its left side is not a leaf
// turned away the very form this writer exists to produce.
func isAtomForOperator(e *Expression) bool {
	if e == nil {
		return false
	}
	switch e.Class {
	case "Column", "Literal", "Identifier", "Paren", "Star", "Null", "Boolean",
		"JSONExtract", "JSONExtractScalar":
		return true
	}
	// Anything that binds TIGHTER than the arrow needs no parentheses in front
	// of it: `POWER(0, 0) -> '$'` is what the reference writes for `0^0->''`.
	// This list used to be the safe one for the arrow at the tightest level of
	// all; now that it sits where the reference puts it -- looser than
	// arithmetic, a cast or a unary minus -- those operands are atoms too.
	//
	// What is still refused is an operand that binds LOOSER: a comparison, an
	// IS, a connector. Those can only get here already parenthesised, and a
	// Paren is an atom above.
	if isA("Binary", e) && !isA("Connector", e) && !isA("Predicate", e) {
		return true
	}
	switch e.Class {
	case "Cast", "TryCast", "Neg", "BitwiseNot", "Anonymous", "Bracket":
		return true
	}
	return isA("Unary", e) && e.Class != "Not"
}

// writesAsACall reports whether a rendering is a name and one parenthesised
// group -- `JSON('{"a": 1}')` -- and so needs no brackets beside an operator.
//
// Asked of the TEXT rather than of the class because what makes a call
// self-delimiting is its own parentheses, and every dialect spells its calls
// under names of its own. Enumerating the classes meant a JSON extraction over
// `JSON(...)` or `PARSE_JSON(...)` was refused for being compound when the
// parentheses around it already said it was not.
func writesAsACall(text string) bool {
	open := strings.Index(text, "(")
	if open <= 0 || !strings.HasSuffix(text, ")") || !isBareIdentifier(text[:open]) {
		return false
	}
	// The first parenthesis must be the one the last closes, or the text is
	// two things side by side rather than one call.
	depth := 0
	for i, r := range text {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i == len(text)-1
			}
		}
	}
	return false
}

// writeUnnest writes the call and then its alias. The function spelling comes
// from the dialect's own table -- Databricks says EXPLODE -- but the alias sits
// OUTSIDE the call there and inside it in Databricks, so a dialect that puts it
// inside is refused rather than written with it in the wrong place.
func (g *generator) writeUnnest(e *Expression) string {
	// Redshift never writes the call at all: an UNNEST built from its own
	// `t, t.arr_col AS x` sugar (always exactly one bare column, no
	// ordinality) is written straight back as that same sugar --
	// `t.arr_col AS x` -- not as a function call this dialect's FROM/JOIN
	// grammar does not actually accept.
	if g.dialect == "redshift" && e.Args["offset"] != true {
		if _, named := e.Args["offset"].(*Expression); !named {
			return g.writeRedshiftUnnestSugar(e)
		}
	}
	// The ordinality is a plain true, or the NAME the column was given. Both
	// mean the same words are written; a name goes back into the alias's
	// column list, which is where it was read from.
	named, isNamed := e.Args["offset"].(*Expression)
	ordinality := isNamed || e.Args["offset"] == true
	alias, _ := e.Args["alias"].(*Expression)
	if !ordinality {
		return g.unnestCall(e, alias)
	}
	if isNamed {
		if alias == nil {
			return g.fail("Unnest whose ordinality is named but which has no alias")
		}
		alias = alias.Copy()
		columns, _ := alias.Args["columns"].([]*Expression)
		alias.Set("columns", append(append([]*Expression{}, columns...), named))
	}
	// The words go between the call and the alias, so the call is spelled
	// WITHOUT either: a dialect's spelling for an Unnest is chosen by which
	// arguments are set, and the two that this writer places itself would
	// leave it with no spelling at all.
	items, _ := e.Args["expressions"].([]*Expression)
	bare := New("Unnest",
		Arg{"expressions", items},
		Arg{"alias", nil},
		Arg{"offset", false},
		Arg{"explode_array", nil})
	out := g.unnestCall(bare, nil)
	if g.err != nil {
		return ""
	}
	out += " WITH ORDINALITY"
	if alias != nil {
		out += " AS " + g.node(alias)
	}
	return out
}

// writeRedshiftUnnestSugar writes Redshift's own reading of `UNNEST(x) AS y`
// back as the bare-column sugar it always means there: `x AS y`.
func (g *generator) writeRedshiftUnnestSugar(e *Expression) string {
	items, _ := e.Args["expressions"].([]*Expression)
	if len(items) != 1 {
		return g.fail("UNNEST with this many arguments")
	}
	out := g.node(items[0])
	alias, _ := e.Args["alias"].(*Expression)
	if alias == nil {
		return out
	}
	columns, _ := alias.Args["columns"].([]*Expression)
	if len(columns) == 0 {
		return out
	}
	names := make([]string, 0, len(columns))
	for _, c := range columns {
		names = append(names, g.node(c))
	}
	return out + " AS " + strings.Join(names, ", ")
}

// unnestCall spells an UNNEST and the alias its own spelling carries, by
// whichever route this dialect has for it: a function spelling, or a template.
func (g *generator) unnestCall(e, alias *Expression) string {
	spec, ok := g.functionSpelling(e)
	if !ok {
		// A writer registered by class SHADOWS the template fallback, so a
		// dialect whose Unnest spelling only exists as a template was refused
		// by this function before the template was ever consulted.
		if out, ok := g.syntaxTemplate(e); ok {
			return out
		}
		return g.fail("Unnest")
	}
	call := g.namedFunction(e, spec)
	if alias == nil {
		return call
	}
	if spec.Name != "UNNEST" {
		// Databricks writes the whole thing as EXPLODE with the alias among
		// the arguments, which is a shape this port does not build.
		return g.fail("Unnest with an alias in " + g.dialect)
	}
	return call + " AS " + g.node(alias)
}

func (g *generator) writeAtTimeZone(e *Expression) string {
	// A dialect with a CALL for this writes the call: Databricks spells the
	// same node FROM_UTC_TIMESTAMP(x, zone). The operator is the fallback,
	// not the rule -- writing it everywhere put an `AT TIME ZONE` where
	// Databricks wanted a function name.
	if len(g.tables.FunctionSQL[e.Class]) > 0 {
		return g.spell(e)
	}
	// Presto spells this AT_TIMEZONE(this, zone), a plain call rather than
	// an infix operator -- recorded as a SYNTAX template rather than a
	// function spelling because the call form parses back into a different
	// node (WITH_TIMEZONE-style), which is exactly what a function spelling
	// requires and a one-way syntax template does not. Checked here by
	// dialect, not by trying the template for everyone: Fabric's own entry
	// is the same literal infix text the fallback below writes, but trying
	// it FIRST would return that text before Fabric's own DATETIMEOFFSET
	// rewrite below ever ran.
	if isPrestoFamily(g.dialect) {
		if out, ok := g.syntaxTemplate(e); ok {
			return out
		}
	}
	// MySQL has no AT TIME ZONE at all -- the reference's own override drops
	// it and writes the bare inner expression.
	if g.dialect == "mysql" {
		return g.child(e, "this")
	}
	inner := g.child(e, "this") + " AT TIME ZONE " + g.child(e, "zone")
	// Fabric's own AT TIME ZONE converts a DATETIMEOFFSET back to DATETIME2
	// (its own TIMESTAMPTZ writes as neither on its own) -- found by a
	// Cast to TIMESTAMPTZ anywhere in this same scope, matching the writeCast
	// override that turned that inner cast into DATETIMEOFFSET in the first
	// place.
	if g.dialect == "fabric" {
		if cast := findCastToInScope(e, "TIMESTAMPTZ"); cast != nil {
			to, _ := cast.Args["to"].(*Expression)
			return "CAST(" + inner + " AS DATETIME2(" + cappedPrecisionText(to, 6) + "))"
		}
	}
	return inner
}

// findCastToInScope is the reference's `find_in_scope`: a Cast to `kind`
// anywhere under `e`, not crossing into a nested SELECT or subquery -- a
// different scope has its own casts, unrelated to this one.
func findCastToInScope(e *Expression, kind DataTypeKind) *Expression {
	var found *Expression
	e.Walk(func(n *Expression) bool {
		if found != nil {
			return false
		}
		if n != e && (n.Class == "Select" || n.Class == "Subquery") {
			return false
		}
		if n.Class == "Cast" || n.Class == "TryCast" {
			if to, _ := n.Args["to"].(*Expression); to != nil && to.Args["this"] == kind {
				found = n
				return false
			}
		}
		return true
	})
	return found
}

// writeUnixToTime writes Fabric's own reading of UNIX_TO_TIME: there is no
// native UNIX-epoch conversion, so it is built from a DATEADD of whole
// microseconds onto the epoch itself.
func (g *generator) writeUnixToTime(e *Expression) string {
	if g.dialect != "fabric" {
		return g.spell(e)
	}
	if scale, _ := e.Args["scale"].(*Expression); scale != nil &&
		(scale.Class != "Literal" || scale.Name() != "0") {
		return g.fail(e.Class + " scale this dialect does not support")
	}
	timestamp, _ := e.Args["this"].(*Expression)
	microseconds := New("Mul", Arg{"this", timestamp},
		Arg{"expression", New("Literal", Arg{"this", "1e6"}, Arg{"is_string", false})})
	rounded := New("Round", Arg{"this", microseconds},
		Arg{"decimals", New("Literal", Arg{"this", "0"}, Arg{"is_string", false})})
	roundedBigint := New("Cast", Arg{"this", rounded},
		Arg{"to", New("DataType", Arg{"this", DataTypeKind("BIGINT")})})
	epochStart := New("Cast",
		Arg{"this", New("Literal", Arg{"this", "1970-01-01"}, Arg{"is_string", true})},
		Arg{"to", New("DataType", Arg{"this", DataTypeKind("DATETIME2")},
			Arg{"expressions", []*Expression{New("DataTypeParam",
				Arg{"this", New("Literal", Arg{"this", "6"}, Arg{"is_string", false})})}})})
	return "DATEADD(MICROSECONDS, " + g.node(roundedBigint) + ", " + g.node(epochStart) + ")"
}

// isSafeLeadingOperand reports whether a node can be written at the start of a
// template with nothing in front of it. An operator node cannot: the reference
// brackets it by precedence and a template cannot.
func isSafeLeadingOperand(g *generator, e *Expression) bool {
	if _, isBinary := g.tables.BinarySQL[e.Class]; isBinary {
		return false
	}
	if _, isUnary := g.tables.UnarySQL[e.Class]; isUnary {
		return false
	}
	return true
}

// writeJSONPerPart folds a path into one operator per part -- `j -> 'a' -> 'b'`
// -- or into one argument per part when the node is not restricted to JSON
// types: `JSON_EXTRACT_PATH(j, 'a', 'b')`. Which of the two is decided by the
// same flag the parser read off the reference.
func (g *generator) writeJSONPerPart(e *Expression, per JSONPerPart) string {
	this, _ := e.Args["this"].(*Expression)
	if !isAtomForOperator(this) && !writesAsACall(g.node(this)) {
		return g.fail(e.Class + " over a compound expression")
	}
	path, _ := e.Args["expression"].(*Expression)
	if path == nil || path.Class != "JSONPath" {
		// No PARTS to spread, but arguments all the same: the reference
		// writes the call over whatever the node carries -- a key that is a
		// column, a VARIADIC array, and any further keys beside them.
		return g.writeJSONPlainCall(e, per)
	}
	parts, _ := path.Args["expressions"].([]*Expression)
	// A path that names only the ROOT has no parts to spread, and the call
	// takes an empty array in their place: `JSON_EXTRACT_PATH_TEXT(a,
	// VARIADIC '{}')` is how the reference asks for the whole value.
	if len(parts) == 1 && parts[0].Class == "JSONPathRoot" {
		e = e.shallowCopy()
		e.Set("expression", New("Variadic",
			Arg{"this", New("Literal", Arg{"this", "{}"}, Arg{"is_string", true})}))
		return g.writeJSONPlainCall(e, per)
	}
	onlyJSON, _ := e.Args["only_json_types"].(bool)
	names := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part.Class {
		case "JSONPathRoot":
			// The root is not a part here: it names the value being indexed,
			// which is already `this`.
		case "JSONPathKey":
			name, _ := part.Args["this"].(string)
			// The key is written VERBATIM, quote and all. A key holding a
			// quote comes out as `JSON_EXTRACT_PATH(col, 'fr'uit')`, which
			// neither this port nor the reference can read back -- upstream
			// sqlglot bug (8). It is written anyway, because the contract
			// here is to say what the reference says: escaping the quote
			// would be a silent, invisible divergence in the one place the
			// differential could not warn anyone about it.
			names = append(names, "'"+name+"'")
		case "JSONPathSubscript":
			// A number naming a position in an array. The CALL form quotes it
			// like any other part; the operator chain writes it bare, which
			// is the difference between `JSON_EXTRACT_PATH(x, '0')` and
			// `x -> 0` -- and is what the reference means by not quoting an
			// index in the form that keeps the arrow.
			index, ok := jsonSubscriptIndex(part)
			if !ok {
				return g.fail(e.Class + " over a " + part.Class + " that names no position")
			}
			if onlyJSON {
				names = append(names, index)
			} else {
				names = append(names, "'"+index+"'")
			}
		default:
			return g.fail(e.Class + " over a " + part.Class)
		}
	}
	if len(names) == 0 {
		return g.fail(e.Class + " with an empty path")
	}
	if !onlyJSON {
		// The function form takes every part as an argument.
		out := strings.ReplaceAll(per.Call, "{this}", g.node(this))
		head, tail, found := strings.Cut(out, "'{part}'")
		if !found {
			return g.fail(e.Class)
		}
		return head + strings.Join(names, ", ") + tail
	}
	out := g.node(this)
	for _, name := range names {
		// An empty key VANISHES in the chain form, which spells a key as bare
		// text: Databricks writes `0:` for a key with no name, and this port
		// cannot read that back. The function form above quotes each key, so
		// an empty one survives there and only the chain needs the guard.
		//
		// The reference writes `0:` too and does read it back. This is the
		// port being narrower, not the reference being wrong -- so it refuses
		// rather than emitting what it cannot re-read. Found by the generator
		// fuzzer on `0->''`.
		if name == "''" {
			return g.fail(e.Class + " over a key with no name")
		}
		head, tail, found := strings.Cut(per.Chain, "'{part}'")
		if !found {
			return g.fail(e.Class)
		}
		out = strings.ReplaceAll(head, "{this}", out) + name + tail
	}
	return out
}

// jsonSubscriptIndex is the position a path subscript names, as text.
func jsonSubscriptIndex(part *Expression) (string, bool) {
	// A whole number, held as one rather than as a node: the path reader
	// stores what it counted rather than a literal it would have to read
	// back out.
	if v, ok := part.Args["this"].(int); ok {
		return strconv.Itoa(v), true
	}
	return "", false
}

// writeJSONPlainCall writes the extraction as an ordinary call over the
// arguments the node carries, for the dialects that spell it as one.
//
// It is what the reference falls back to where the path is not a path it can
// take apart: `JSON_EXTRACT_PATH(x, k1, 'k2')` names its first key with a
// column, and `JSON_EXTRACT_PATH(a, VARIADIC '{}')` names the whole root with
// an empty array.
func (g *generator) writeJSONPlainCall(e *Expression, per JSONPerPart) string {
	name := templateName(per.Call)
	if name == "" {
		return g.fail(e.Class)
	}
	args := []string{g.child(e, "this")}
	if path, _ := e.Args["expression"].(*Expression); path != nil {
		args = append(args, g.node(path))
	}
	extras, _ := e.Args["expressions"].([]*Expression)
	for _, extra := range extras {
		args = append(args, g.node(extra))
	}
	return name + "(" + strings.Join(args, ", ") + ")"
}

// templateName is the function name a syntax template writes, or "" where the
// template does not begin with one.
func templateName(template string) string {
	open := strings.Index(template, "(")
	if open <= 0 {
		return ""
	}
	name := template[:open]
	if !isBareIdentifier(name) {
		return ""
	}
	return strings.ToUpper(name)
}

// writeJSONKeyValue writes one pair inside JSON_OBJECT. The separator is per
// dialect -- DuckDB uses the comma that also separates the pairs, the others a
// colon -- and it cannot live in the template table, which rejects a
// marker-operator-marker form as an infix operator whose precedence a template
// cannot know. A pair is only ever written inside its own parentheses, so
// there is no precedence for it to get wrong.
func (g *generator) writeJSONKeyValue(e *Expression) string {
	form := g.tables.JSONKeyValueSQL
	if form == "" {
		return g.fail(e.Class)
	}
	out := strings.ReplaceAll(form, "{this}", g.child(e, "this"))
	return strings.ReplaceAll(out, "{expression}", g.child(e, "expression"))
}

// writePivot writes the postfix `PIVOT(<aggregates> FOR <field> IN (<values>))`
// that hangs off a table, and the UNPIVOT that mirrors it.
//
// Written here rather than as a template because the template machinery
// records one spelling per SET of present arguments, and a pivot carries four
// dialect conventions that are on the node without ever being written -- so
// every combination of them would be a separate template of the same shape.
//
// The space in front is the separator, the way the reference returns it.
func (g *generator) writePivot(e *Expression) string {
	// The STATEMENT form is a different shape -- `PIVOT t ON x USING SUM(y)`,
	// with the source under `this` -- and the template table already spells
	// it. Only the postfix form, which hangs off a table and has no source of
	// its own, is written here.
	if source, _ := e.Args["this"].(*Expression); source != nil {
		if out, ok := g.syntaxTemplate(e); ok {
			return out
		}
		return g.fail(e.Class + " as a statement")
	}
	word := "PIVOT"
	if unpivot, _ := e.Args["unpivot"].(bool); unpivot {
		word = "UNPIVOT"
	}
	aggregates, _ := e.Args["expressions"].([]*Expression)
	fields, _ := e.Args["fields"].([]*Expression)
	if len(aggregates) == 0 || len(fields) != 1 {
		return g.fail(e.Class + " without an aggregate and one field")
	}
	parts := make([]string, 0, len(aggregates))
	for _, agg := range aggregates {
		parts = append(parts, g.node(agg))
	}
	// The NULLS clause brings a space before the parenthesis with it, where a
	// bare PIVOT has none: `UNPIVOT INCLUDE NULLS (...)` but `UNPIVOT(...)`.
	if include, ok := e.Args["include_nulls"].(bool); ok {
		if include {
			word += " INCLUDE NULLS "
		} else {
			word += " EXCLUDE NULLS "
		}
	}
	out := " " + word + "(" + strings.Join(parts, ", ") + " FOR " + g.node(fields[0])
	// DuckDB's own PIVOT may GROUP BY inside its own parentheses, the values
	// it groups rather than anything the SELECT around it groups.
	if group, _ := e.Args["group"].(*Expression); group != nil {
		out += " GROUP BY " + g.list(group)
	}
	out += ")"
	if alias := g.child(e, "alias"); alias != "" {
		out += " AS " + alias
	}
	return out
}

// writeSpace writes the call T-SQL has for a run of blanks. A dialect without
// one spells it by its own template, or refuses it.
func (g *generator) writeSpace(e *Expression) string {
	if g.dialect == "tsql" {
		return "SPACE(" + g.node(e.This()) + ")"
	}
	return g.spell(e)
}

// writeHistoricalData writes `AT (VERSION => 3)`, which names the state of a
// table at some point rather than its state now.
func (g *generator) writeHistoricalData(e *Expression) string {
	word, _ := e.Args["this"].(string)
	kind, _ := e.Args["kind"].(string)
	if word == "" || kind == "" {
		return g.fail(e.Class + " naming no point in time")
	}
	return word + " (" + kind + " => " + g.child(e, "expression") + ")"
}

// baseVersionWriter lists the dialects whose generators do not override the
// time-travel clause (T-SQL, Fabric, Hive, BigQuery and Dremio do).
var baseVersionWriter = map[string]bool{
	"": true, "postgres": true, "duckdb": true, "redshift": true,
	"materialize": true, "risingwave": true, "mysql": true,
}

// writeVersion writes FOR SYSTEM_TIME. The template table holds the shape, but
// a RANGE cannot go through it: the two bounds are held as a Tuple, which
// would render `(c, d)`, and the dialect writes `c TO d` or `c AND d`
// depending on the kind. The separating word is probed per kind.
func (g *generator) writeVersion(e *Expression) string {
	kind, _ := e.Args["kind"].(string)
	if g.dialect == "dremio" {
		// Dremio writes a point in time as `AT SNAPSHOT x` or `AT TIMESTAMP x`
		// and has no spelling for a range.
		if kind != "AS OF" {
			return g.fail("a range of time travel in Dremio")
		}
		this, _ := e.Args["this"].(string)
		if this == "VERSION" {
			this = "SNAPSHOT"
		}
		return "AT " + this + " " + g.child(e, "expression")
	}
	rendered := ""
	if expr, _ := e.Args["expression"].(*Expression); expr != nil {
		sep := g.tables.VersionRangeSep[kind]
		items, _ := expr.Args["expressions"].([]*Expression)
		if sep != "" && expr.Class == "Tuple" && len(items) == 2 {
			rendered = g.node(items[0]) + " " + sep + " " + g.node(items[1])
		} else {
			rendered = g.node(expr)
		}
	}
	for _, candidate := range g.tables.SyntaxSQL[e.Class] {
		wantsExpression := strings.Contains(candidate.Template, "{expression}")
		if wantsExpression != (rendered != "") {
			continue
		}
		// A template that fixes the word (T-SQL's FOR SYSTEM_TIME) cannot
		// stand for a version.
		if this, _ := e.Args["this"].(string); this == "VERSION" && !strings.Contains(candidate.Template, "{this}") {
			return g.fail("a version pin in a dialect that names only system time")
		}
		out := strings.ReplaceAll(candidate.Template, "{kind}", kind)
		// The WORD the clause opens with, where the dialect names one:
		// Databricks writes `TIMESTAMP AS OF x` and T-SQL puts FOR
		// SYSTEM_TIME in the template itself.
		if this, _ := e.Args["this"].(string); this != "" {
			out = strings.ReplaceAll(out, "{this}", this)
		}
		return strings.ReplaceAll(out, "{expression}", rendered)
	}
	// A dialect that does not override the writer -- most of them, so none was
	// probed -- writes the base `FOR {this} {kind} {expression}`. A clause
	// with no bound (VERSION ALL) leaves that base a trailing space the port
	// does not model, so it is declined.
	if rendered != "" && len(g.tables.SyntaxSQL[e.Class]) == 0 && baseVersionWriter[g.dialect] {
		this, _ := e.Args["this"].(string)
		return "FOR " + this + " " + kind + " " + rendered
	}
	return g.fail(e.Class)
}

// writeForClause writes `FOR XML ...`, `FOR JSON ...` and the bare FOR BROWSE.
func (g *generator) writeForClause(e *Expression) string {
	kind, _ := e.Args["kind"].(string)
	options, _ := e.Args["expressions"].([]*Expression)
	if len(options) == 0 {
		return "FOR " + kind
	}
	parts := make([]string, 0, len(options))
	for _, option := range options {
		parts = append(parts, g.node(option))
	}
	return "FOR " + kind + " " + strings.Join(parts, ", ")
}

// A QueryOption is a wrapper. FOR XML writes only what it holds; T-SQL's
// OPTION writes the value too, with `=` on the names that require it.
func (g *generator) writeQueryOption(e *Expression) string {
	this := g.child(e, "this")
	value := g.child(e, "expression")
	if value == "" {
		return this
	}
	if _, need := g.tables.QueryHintOptionsNeedEqual[this]; need {
		return this + " = " + value
	}
	return this + " " + value
}

// writeQueryHintOptions writes T-SQL's `OPTION(...)`. A dialect that has
// none refuses rather than drop the clause.
func (g *generator) writeQueryHintOptions(e *Expression) string {
	options, _ := e.Args["options"].([]*Expression)
	if len(options) == 0 {
		return ""
	}
	if len(g.tables.QueryHintOptions) == 0 {
		return g.fail("query OPTION")
	}
	parts := make([]string, 0, len(options))
	for _, option := range options {
		parts = append(parts, g.node(option))
	}
	return "OPTION(" + strings.Join(parts, ", ") + ")"
}

// An option written as a WORD, or a word with a parenthesised string after it.
func (g *generator) writeXMLKeyValueOption(e *Expression) string {
	out := g.child(e, "this")
	if expression := g.child(e, "expression"); expression != "" {
		out += "(" + expression + ")"
	}
	return out
}

// writeGroupConcat writes the node that `... WITHIN GROUP (ORDER BY ...)`
// FOLDS into: a GroupConcat whose first argument is an ordering of what was
// there before.
//
// Where the ordering goes on the way back out is per dialect and probed --
// inside the first argument, or unfolded into a WITHIN GROUP again. A dialect
// that does neither puts it somewhere this port cannot spell (DuckDB and
// PostgreSQL attach it to the SEPARATOR), and is refused rather than written
// in the wrong place.
func (g *generator) writeGroupConcat(e *Expression) string {
	// Trino writes the overflow behaviour inside the call, after the
	// separator; nobody else writes it at all.
	if overflow := g.child(e, "on_overflow"); overflow != "" {
		if g.dialect != "trino" {
			return g.fail(e.Class + " with an overflow behaviour, which this dialect writes away")
		}
		plain := e.shallowCopy()
		plain.Set("on_overflow", nil)
		out := g.writeGroupConcat(plain)
		// The call closes where the WITHIN GROUP begins, or at the end.
		close := strings.Index(out, ") WITHIN GROUP")
		if close < 0 {
			close = strings.LastIndex(out, ")")
		}
		if close < 0 {
			return g.fail(e.Class + " whose spelling is not a call")
		}
		return out[:close] + " ON OVERFLOW " + overflow + out[close:]
	}
	order, _ := e.Args["this"].(*Expression)
	// Nothing folded in, or a dialect that writes the ordering where it
	// already is: the ordinary spelling serves.
	if order == nil || order.Class != "Order" || g.tables.GroupConcatOrder == "inline" {
		return g.spell(e)
	}
	switch g.tables.GroupConcatOrder {
	case "after_separator":
		// PostgreSQL and DuckDB write the ordering INSIDE the call, after the
		// separator: `STRING_AGG(x, ',' ORDER BY y DESC)`. The reference
		// reaches the same place by rebuilding the argument text with the
		// ordering appended, so the surgery here is its surgery.
		out := g.spell(g.withoutFoldedOrder(e, order))
		if !strings.HasSuffix(out, ")") {
			return g.fail(e.Class + " whose spelling is not a call")
		}
		ordering := New("Order", Arg{"expressions", order.Args["expressions"]})
		return out[:len(out)-1] + " " + strings.TrimSpace(g.node(ordering)) + ")"
	case "within_group":
		// Written as it arrived: the call over the ordered argument alone,
		// and the ordering after it.
		out := g.spell(g.withoutFoldedOrder(e, order))
		ordering := New("Order", Arg{"expressions", order.Args["expressions"]})
		return out + " WITHIN GROUP (" + strings.TrimSpace(g.node(ordering)) + ")"
	}
	return g.fail(e.Class + " over an ordering this dialect writes elsewhere")
}

// writeCreate writes the statements that make things. The kind is a WORD on
// the node and the name is wrapped in a Schema when there are columns, so the
// shape of `this` is what says which spelling this is.
func (g *generator) writeCreate(e *Expression) string {
	if e.Args["tsql_trigger"] == true {
		return g.writeTSQLTrigger(e)
	}
	if g.dialect == "sqlite" {
		moved, err := sqliteTransformCreate(e)
		if err != nil {
			return g.fail(err.Error())
		}
		e = moved
	}
	kind := g.writtenKind(e)
	// Presto drops a VIEW's own column list entirely: `CREATE VIEW x (cola)
	// AS SELECT 1 AS cola` writes as `CREATE VIEW x AS SELECT 1 AS cola`,
	// the column names carried by the SELECT's own aliases instead. The
	// reference does this by mutating the schema in place before writing it,
	// which is why the schema's OWN written form -- named tables, casts,
	// everything else the parser records there -- is untouched here.
	if isPrestoFamily(g.dialect) && kind == "VIEW" {
		if this, _ := e.Args["this"].(*Expression); this != nil && this.Class == "Schema" {
			if cols, _ := this.Args["expressions"].([]*Expression); len(cols) > 0 {
				this = this.shallowCopy()
				this.Set("expressions", nil)
				e = e.shallowCopy()
				e.Set("this", this)
			}
		}
	}
	// A CONSTRAINT TRIGGER checks its condition at the end of the
	// transaction; the word is carried on the TriggerProperties the
	// statement's own body holds, not on the CREATE itself, and is folded
	// into the kind here, where it is written.
	if kind == "TRIGGER" {
		if properties, _ := e.Args["properties"].(*Expression); properties != nil {
			if items, _ := properties.Args["expressions"].([]*Expression); len(items) > 0 &&
				items[0].Class == "TriggerProperties" {
				if constraint, _ := items[0].Args["constraint"].(bool); constraint {
					kind = "CONSTRAINT " + kind
				}
			}
		}
	}
	verb := "CREATE"
	if alter, _ := e.Args["alter"].(bool); alter {
		if g.dialect != "tsql" || (kind != "FUNCTION" && kind != "PROCEDURE") {
			return g.fail("ALTER routine for a kind this dialect does not write")
		}
		verb = "ALTER"
	}
	out := g.withPrefix(e, verb) + " "
	// A COLUMNSTORE index is CLUSTERED unless the flag says otherwise, and
	// the words for which come right after CREATE -- before OR REPLACE,
	// UNIQUE, or the kind itself. Unset (nil) means the index was never a
	// COLUMNSTORE one, and nothing is written.
	if clustered, ok := e.Args["clustered"].(bool); ok {
		if clustered {
			out += "CLUSTERED COLUMNSTORE "
		} else {
			out += "NONCLUSTERED COLUMNSTORE "
		}
	}
	// What the dialect adds to a TEMPORARY object of this kind, written at the
	// very end because that is where it measured.
	temporarySuffix := ""
	// The words a dialect writes for these are not the words it reads them
	// from: T-SQL reads OR REPLACE and OR ALTER alike and writes OR ALTER.
	for _, flag := range []string{"replace", "refresh"} {
		if on, _ := e.Args[flag].(bool); !on {
			continue
		}
		words, ok := g.tables.CreateFlagWords[flag]
		if !ok {
			return g.fail(e.Class + " " + flag + ", which this dialect does not write")
		}
		out += words + " "
	}
	if unique, _ := e.Args["unique"].(bool); unique {
		out += "UNIQUE "
	}
	if g.hasTemporaryProperty(e) {
		this, _ := e.Args["this"].(*Expression)
		switch {
		// T-SQL says it in the NAME rather than with the word, and where the
		// name already carries the mark there is nothing more to write: the
		// property and the mark are two records of one fact, and the writer
		// of the name has put it back already.
		case namesATemporaryTable(createdTable(this)):
		case !g.tables.TemporaryWritten[kind]:
			// Not every dialect has the modifier, and the ones that do not
			// say it some other way. Writing the object under a DIFFERENT
			// NAME is not a spelling difference; giving it a storage format
			// it was never given is, and that difference was measured.
			if suffix, ok := g.tables.TemporarySuffix[kind]; ok {
				out += "TEMPORARY "
				temporarySuffix = suffix
				break
			}
			return g.fail(e.Class + " TEMPORARY " + kind + ", which this dialect writes another way")
		default:
			out += "TEMPORARY "
		}
	}
	// What the statement says ABOUT the thing it makes, in the three places
	// the reference puts it: before the kind, on its own after the columns,
	// and gathered into one wrapped list after those.
	beforeKind, afterSchema, failed := g.writeProperties(e)
	afterSchema, afterQuery := g.sinkPropertiesFollowQuery(e, afterSchema)
	if failed != "" {
		return failed
	}
	out += beforeKind + kind + " "
	if concurrently, _ := e.Args["concurrently"].(bool); concurrently {
		// Only an index takes this, and it goes after the kind rather than
		// before it.
		out += "CONCURRENTLY "
	}
	if exists, _ := e.Args["exists"].(bool); exists {
		// T-SQL drops these words from a VIEW and turns a TABLE into a
		// conditional EXEC. Writing the statement without them makes it do
		// something it was told not to.
		if !g.tables.CreateExistsWritten[kind] {
			return g.fail(e.Class + " IF NOT EXISTS, which this dialect writes another way")
		}
		out += "IF NOT EXISTS "
	}
	// A MACRO is a function under DuckDB's word for one, and everything
	// written after the name is written the same way.
	if kind == "FUNCTION" || kind == "MACRO" {
		return g.writeFunctionRest(e, out)
	}
	if kind == "VIEW" && !g.tables.ViewColumnCommentWritten && g.viewColumnHasComment(e) {
		// The comment says what the column is FOR, and this dialect writes
		// the name alone.
		return g.fail(e.Class + " VIEW whose column comments this dialect drops")
	}
	// A TABLE only: the rewrite is of CREATE TABLE AS SELECT, and a
	// PROCEDURE whose body is a query is a different statement that this
	// dialect writes exactly as it was written.
	if expr, _ := e.Args["expression"].(*Expression); expr != nil && kind == "TABLE" &&
		g.tables.RewritesCreateAsSelect {
		// This dialect has no such statement and says the same thing another
		// way: `SELECT * INTO x FROM (<query>) AS temp`. The query becomes a
		// subquery so the columns it names are the ones written.
		return g.writeCreateAsSelectInto(e)
	}
	// T-SQL writes only two parts of a three-part name, dropping the catalog.
	// It is the dialect's naming rule rather than either statement's, and it
	// applies to a CREATE the same way it applies to a DROP.
	if g.tables.TruncatesCatalog && namesACatalog(e.Args["this"]) {
		this, _ := e.Args["this"].(*Expression)
		out += g.node(withoutCatalog(this))
	} else {
		out += g.child(e, "this")
	}
	// A procedure's body may be wrapped in BEGIN and END. The BEGIN is
	// recorded on the statement rather than on the block, so it is written
	// here; the END is a statement of the block's own. A procedure with an
	// EMPTY block has no body to write and no AS either.
	if kind == "PROCEDURE" || kind == "PROC" {
		body := g.child(e, "expression")
		if body == "" {
			return out + afterSchema
		}
		if begin, _ := e.Args["begin"].(bool); begin {
			body = "BEGIN " + body
		}
		return out + afterSchema + " AS " + body
	}
	out += afterSchema
	if expression := g.child(e, "expression"); expression != "" {
		out += " AS "
		// A T-SQL table type; another dialect's type of fields is not one.
		if e.Args["tsql_table_type"] == true {
			if g.dialect != "tsql" {
				return g.fail(e.Class + " of a table type, which this dialect does not have")
			}
			out += "TABLE "
		}
		// Teradata's own LOCKING stands where the query does, before it
		// rather than after: it says how the query behind the view takes
		// its lock, not anything about the view itself.
		if properties, _ := e.Args["properties"].(*Expression); properties != nil {
			items, _ := properties.Args["expressions"].([]*Expression)
			for _, item := range items {
				if item.Class == "LockingProperty" {
					out += g.node(item) + " "
				}
			}
		}
		out += expression
	}
	out += afterQuery
	// The properties written AFTER the query, which is where the words that
	// say whether it filled the table go.
	if properties, _ := e.Args["properties"].(*Expression); properties != nil {
		items, _ := properties.Args["expressions"].([]*Expression)
		for _, item := range items {
			switch item.Class {
			case "WithDataProperty", "SequenceProperties", "TriggerProperties",
				"OnCommitProperty", "NoPrimaryIndexProperty":
				// An empty spelling is the property omitted, as DuckDB omits
				// everything a trigger says about itself and writes the name.
				if text := g.node(item); text != "" {
					out += " " + text
				}
			}
		}
	}
	if noSchemaBinding, _ := e.Args["no_schema_binding"].(bool); noSchemaBinding {
		out += " WITH NO SCHEMA BINDING"
	}
	// Teradata's own trailing indexes -- `PRIMARY AMP INDEX i (a) UNIQUE
	// INDEX j (b)` -- come after everything the query and its own
	// properties said, one after another with nothing between them.
	if indexes, _ := e.Args["indexes"].([]*Expression); len(indexes) > 0 {
		for _, index := range indexes {
			out += " " + g.node(index)
		}
	}
	if clone := g.child(e, "clone"); clone != "" {
		out += " " + clone
	}
	return out + temporarySuffix
}

// writeClone writes `[SHALLOW] CLONE <table>` -- the table this one is made
// from.
func (g *generator) writeClone(e *Expression) string {
	out := ""
	if shallow, _ := e.Args["shallow"].(bool); shallow {
		out = "SHALLOW "
	}
	return out + "CLONE " + g.child(e, "this")
}

// writeBlock writes what a procedure DOES: its statements, one after another,
// separated the way they were written.
func (g *generator) writeBlock(e *Expression) string {
	items, _ := e.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, g.node(item))
	}
	out := strings.Join(parts, "; ")
	if begin, _ := e.Args["begin"].(bool); begin && out != "" {
		return "BEGIN " + out
	}
	return out
}

// writeEndStatement writes the END that closed a block. The reference keeps it
// as a statement of the block rather than as a flag on it.
func (g *generator) writeEndStatement(_ *Expression) string { return "END" }

// writeStoredProcedure writes a procedure's name and its parameters. Only the
// dialect that BUILDS one has a spelling for it; the reference's own writer
// declines everywhere else, so a tree carrying one is refused there.
func (g *generator) writeStoredProcedure(e *Expression) string {
	if g.tables.BareProcedureWrapper == "" {
		return g.fail("a stored procedure, which this dialect does not write")
	}
	this := g.child(e, "this")
	params, _ := e.Args["expressions"].([]*Expression)
	if len(params) == 0 {
		return this
	}
	parts := make([]string, 0, len(params))
	for _, param := range params {
		parts = append(parts, g.node(param))
	}
	written := strings.Join(parts, ", ")
	if wrapped, _ := e.Args["wrapped"].(bool); wrapped {
		return this + "(" + written + ")"
	}
	return this + " " + written
}

// writePropertyList writes a Properties node standing on its own, which is how
// an ALTER TABLE SET holds what it sets. The statement writes its own
// parentheses round them, so the properties are written one after another with
// nothing added here.
func (g *generator) writePropertyList(e *Expression) string {
	items, _ := e.Args["expressions"].([]*Expression)
	// Like the reference's properties_sql: what sits after the schema is
	// written bare, what sits after WITH goes inside a `WITH (...)`, and
	// anywhere else is written elsewhere.
	var root, with []string
	for _, item := range items {
		switch g.tables.PropertyLocation[item.Class] {
		case "POST_WITH":
			with = append(with, g.node(item))
		case "POST_SCHEMA":
			root = append(root, g.node(item))
		}
	}
	out := strings.Join(root, " ")
	if len(with) > 0 {
		// The reference puts a space between the prefix and the list only when
		// the prefix says something.
		prefix := g.tables.WithPropertiesPrefix
		sep := " "
		if strings.TrimSpace(prefix) == "" {
			sep = ""
		}
		clause := prefix + sep + "(" + strings.Join(with, ", ") + ")"
		if out != "" {
			out += " "
		}
		out += clause
	}
	return out
}

func (g *generator) writeTextImageOnProperty(e *Expression) string {
	if g.dialect != "tsql" || e.Args["this"] == nil {
		return g.fail("TEXTIMAGE_ON without a T-SQL filegroup")
	}
	return "TEXTIMAGE_ON " + g.child(e, "this")
}

// writeProperty writes a plain key and value -- the property with no word of
// its own. The key is written by NAME rather than as the node it is, so a
// string key loses its quotes and a bare one keeps none; the dialect that
// quotes keys puts them back on both.
func (g *generator) writeProperty(e *Expression) string {
	key, _ := e.Args["this"].(*Expression)
	// A DOTTED key writes as the dots it is, never quoted or bare-named.
	if key != nil && key.Class == "Dot" {
		return g.node(key) + "=" + g.child(e, "value")
	}
	name := ""
	if key != nil {
		name, _ = key.Args["this"].(string)
	}
	if g.tables.PropertyNameQuoted {
		name = "'" + escapeStringBody(name, g.cfg.StringEscapePreferred) + "'"
	}
	return name + "=" + g.child(e, "value")
}

// writeStorageHandlerProperty writes STORED BY, which only the Hive family
// can say at all: the reference itself has no spelling for it anywhere else,
// so a dialect this port has no record of standing it in front of refuses
// rather than writing a name at nothing.
func (g *generator) writeStorageHandlerProperty(e *Expression) string {
	if g.tables.PropertyLocation["FileFormatProperty"] != "POST_SCHEMA" {
		return g.fail(e.Class)
	}
	return "STORED BY " + g.child(e, "this")
}

// writeLockingProperty writes Teradata's own LOCKING clause, every piece of
// it optional and each written only where the one before it was: a NAME
// stands only after a DATABASE, TABLE or VIEW kind, never after ROW.
func (g *generator) writeLockingProperty(e *Expression) string {
	out := "LOCKING"
	if kind, _ := e.Args["kind"].(string); kind != "" {
		out += " " + kind
	}
	if this := g.child(e, "this"); this != "" {
		out += " " + this
	}
	if forOrIn, _ := e.Args["for_or_in"].(string); forOrIn != "" {
		out += " " + forOrIn
	}
	if lockType, _ := e.Args["lock_type"].(string); lockType != "" {
		out += " " + lockType
	}
	if override, _ := e.Args["override"].(bool); override {
		out += " OVERRIDE"
	}
	return out
}

// writeLock writes `FOR UPDATE` / `FOR SHARE`, the tables after OF, and
// NOWAIT, WAIT n, or SKIP LOCKED. A dialect with no Lock spelling refuses:
// DuckDB drops the clause and still writes the query, which is a different
// statement. The templates cannot do this either — an absent wait flag
// compares equal to false, so they would write SKIP LOCKED for a lock that
// never said it.
func (g *generator) writeLock(e *Expression) string {
	if len(g.tables.SyntaxSQL["Lock"]) == 0 {
		return g.fail("locking reads")
	}
	update, _ := e.Args["update"].(bool)
	out := "FOR SHARE"
	if update {
		out = "FOR UPDATE"
	}
	if tables, _ := e.Args["expressions"].([]*Expression); len(tables) > 0 {
		names := make([]string, len(tables))
		for i, table := range tables {
			names[i] = g.node(table)
		}
		out += " OF " + strings.Join(names, ", ")
	}
	switch wait := e.Args["wait"].(type) {
	case nil:
	case bool:
		if wait {
			out += " NOWAIT"
		} else {
			out += " SKIP LOCKED"
		}
	case *Expression:
		if wait != nil {
			out += " WAIT " + g.node(wait)
		}
	default:
		return g.fail("Lock wait")
	}
	return out
}

// writeProperties writes what a CREATE says about the thing it makes. Two
// groups, and the reference decides which by the class alone: POST_SCHEMA
// properties stand on their own, one after another, and POST_WITH ones go
// together inside a single wrapped list opened by a word of the dialect's
// own -- WITH everywhere but Databricks, which writes TBLPROPERTIES.
//
// A property whose place this port has no record of leaves the statement
// refused, rather than written somewhere plausible.
func (g *generator) writeProperties(e *Expression) (before string, out string, failed string) {
	properties, _ := e.Args["properties"].(*Expression)
	if properties == nil {
		return "", "", ""
	}
	items, _ := properties.Args["expressions"].([]*Expression)
	var root, with []string
	var beforeKind []string
	movedSecurity, security := false, ""
	for _, item := range items {
		if item.Class == "TextImageOnProperty" && g.dialect == "tsql" {
			root = append(root, g.node(item))
			continue
		}
		switch g.tables.PropertyLocation[item.Class] {
		case "POST_SCHEMA":
			// MySQL writes a VIEW's SQL SECURITY (the first one) after the
			// other words in front of the kind, not after its name.
			if g.dialect == "mysql" && item.Class == "SqlSecurityProperty" && !movedSecurity {
				if kind, _ := e.Args["kind"].(string); kind == "VIEW" {
					movedSecurity = true
					security = g.node(item)
					continue
				}
			}
			root = append(root, g.node(item))
		case "POST_WITH":
			with = append(with, g.node(item))
		case "POST_CREATE":
			// Between CREATE and the kind: `CREATE EXTERNAL TABLE t`. The
			// caller writes these, because they are already behind it by the
			// time the properties are reached.
			if item.Class != "TemporaryProperty" {
				beforeKind = append(beforeKind, g.node(item))
			}
		case "POST_NAME":
			// ClickHouse writes these straight after the created name, a
			// place no writer here fills; refused rather than dropped.
			if g.dialect == "clickhouse" {
				return "", "", g.fail("a " + item.Class + " written after the name")
			}
		case "POST_EXPRESSION", "POST_ALIAS":
			// Written elsewhere in the statement, by the code that owns that
			// place -- TEMPORARY before the kind, WITH DATA after the query.
		case "UNSUPPORTED":
			// The dialect has nowhere to say this, and says nothing: DuckDB
			// writes no storage format at all. Dropping it is the reference's
			// answer, so it is the port's.
		default:
			return "", "", g.fail("a " + item.Class + " this port cannot place")
		}
	}
	if len(root) > 0 {
		out += " " + strings.Join(root, " ")
	}
	if len(with) > 0 {
		out += " " + g.tables.WithPropertiesPrefix + " (" + strings.Join(with, ", ") + ")"
	}
	if security != "" {
		beforeKind = append(beforeKind, security)
	}
	if len(beforeKind) > 0 {
		before = strings.Join(beforeKind, " ") + " "
	}
	return before, g.withSourceFormats(e, out), ""
}

// withSourceFormats writes FORMAT and ENCODE after a source's other
// properties. A sink's query owns that place, so this leaves a sink alone.
func (g *generator) withSourceFormats(e *Expression, out string) string {
	kind, _ := e.Args["kind"].(string)
	if kind != "SOURCE" {
		return out
	}
	return out + g.sinkFormatProperties(e)
}

// namesACatalog reports whether a CREATE's target carries all three parts of
// a name. The target may be the table itself or a Schema wrapping it.
// withoutCatalog is a table name with its first part taken off, which is how
// a dialect that writes only two parts of a three-part name writes one.
//
// A copy, so the tree the caller holds keeps the name it was written with:
// only the SPELLING drops the part.
func withoutCatalog(node *Expression) *Expression {
	out := node.shallowCopy()
	// A Schema wraps the name it gives columns to, so the part comes off the
	// table inside it. namesACatalog looked through the same wrapper to find
	// the part, so there is one there to take off.
	if node.Class == "Schema" {
		inner, _ := node.Args["this"].(*Expression)
		out.Set("this", withoutCatalog(inner))
		return out
	}
	out.Set("catalog", nil)
	return out
}

func namesACatalog(target any) bool {
	node, _ := target.(*Expression)
	if node == nil {
		return false
	}
	if node.Class == "Schema" {
		node, _ = node.Args["this"].(*Expression)
		if node == nil {
			return false
		}
	}
	catalog, _ := node.Args["catalog"].(*Expression)
	return catalog != nil
}

// hasTemporaryProperty reports whether this CREATE was written TEMPORARY. The
// reference keeps it as one of a LIST of properties rather than as a flag,
// so it is looked for rather than read.
func (g *generator) hasTemporaryProperty(e *Expression) bool {
	properties, _ := e.Args["properties"].(*Expression)
	if properties == nil {
		return false
	}
	items, _ := properties.Args["expressions"].([]*Expression)
	for _, item := range items {
		if item.Class == "TemporaryProperty" {
			return true
		}
	}
	return false
}

// viewColumnHasComment reports whether any of a view's named columns carries
// a comment.
func (g *generator) viewColumnHasComment(e *Expression) bool {
	schema, _ := e.Args["this"].(*Expression)
	if schema == nil || schema.Class != "Schema" {
		return false
	}
	columns, _ := schema.Args["expressions"].([]*Expression)
	for _, column := range columns {
		if items, _ := column.Args["constraints"].([]*Expression); len(items) > 0 {
			return true
		}
	}
	return false
}

// writeSchema writes a name with its column list: `t (a INT, b TEXT)`.
func (g *generator) writeSchema(e *Expression) string {
	items, _ := e.Args["expressions"].([]*Expression)
	if len(items) == 0 {
		return g.child(e, "this")
	}
	// Presto writes a PARTITIONED BY column list as ARRAY['col', ...], never
	// as a plain schema's parenthesised names -- known by the SCHEMA's own
	// parent, since the node is the same one the ordinary column-list branch
	// below writes for every other property and for a table's own columns.
	if isPrestoFamily(g.dialect) && e.Parent != nil && e.Parent.Class == "PartitionedByProperty" {
		return g.writePartitionedBySchema(items)
	}
	was := g.inColumnList
	g.inColumnList = true
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, g.node(item))
	}
	g.inColumnList = was
	columns := "(" + strings.Join(parts, ", ") + ")"
	// A Schema with no name is a bare column list -- the shape a table-level
	// UNIQUE keeps its columns in -- and there is nothing for the space to
	// separate.
	if name := g.child(e, "this"); name != "" {
		return name + " " + columns
	}
	return columns
}

// writePartitionedBySchema writes Presto's own PARTITIONED_BY column list:
// ARRAY['col', ...]. A plain column writes as its bare NAME, unquoted; a
// call or a property (`MONTHS(y)`) writes as its own full rendering --
// the reference tells the two apart by class, then wraps whichever text
// came out in a fresh string literal.
func (g *generator) writePartitionedBySchema(items []*Expression) string {
	lits := make([]*Expression, 0, len(items))
	for _, item := range items {
		var text string
		if isA("Func", item) || item.Class == "Property" {
			text = g.node(item)
		} else {
			// A plain column is an Identifier here (PARTITIONED BY names a
			// bare column list, not a typed schema), so its NAME is the
			// text -- there is no nested `this` node to render.
			text = item.Name()
		}
		lits = append(lits, New("Literal", Arg{"this", text}, Arg{"is_string", true}))
	}
	return g.node(New("Array", Arg{"expressions", lits}))
}

// writeInsert writes `INSERT [OVERWRITE] INTO <target> <values-or-query>`.
func (g *generator) writeInsert(e *Expression) string {
	insertWord := "INSERT"
	if ignore, _ := e.Args["ignore"].(bool); ignore {
		insertWord += " IGNORE"
	}
	out := g.withPrefix(e, insertWord) + " "
	// What is written may not be a table at all: a DIRECTORY names the files
	// and says so itself, so neither word belongs in front of it.
	into, _ := e.Args["this"].(*Expression)
	writesFiles := into != nil && into.Class == "Directory"
	switch {
	case writesFiles:
		if overwrite, _ := e.Args["overwrite"].(bool); overwrite {
			out += "OVERWRITE "
		}
	default:
		if overwrite, _ := e.Args["overwrite"].(bool); overwrite {
			out += "OVERWRITE TABLE "
		} else {
			out += "INTO "
		}
	}
	exists := ""
	if yes, _ := e.Args["exists"].(bool); yes {
		exists = " IF EXISTS"
	}
	was := g.inColumnList
	g.inColumnList = true
	target := g.child(e, "this")
	g.inColumnList = was
	body := g.child(e, "expression")
	// A WITH inside the query is written in FRONT of the whole statement:
	// `WITH cte AS (...) INSERT INTO t SELECT ...`. The tree has it where it
	// was written; only the spelling moves it.
	if expr, _ := e.Args["expression"].(*Expression); expr != nil && g.tables.HoistsInsertWith {
		if with, _ := expr.Args["with_"].(*Expression); with != nil {
			prefix := g.node(with)
			if rest, found := strings.CutPrefix(body, prefix+" "); found {
				body = rest
				out = prefix + " " + out
			}
		}
	}
	if yes, _ := e.Args["by_name"].(bool); yes {
		target += " BY NAME"
	}
	target += exists
	// Databricks writes the slice it overwrites between the target and the
	// body, in whichever of the two spellings the statement used.
	if where := g.child(e, "where"); where != "" {
		target += " REPLACE WHERE " + where
	}
	if using, _ := e.Args["using"].([]*Expression); len(using) > 0 {
		parts := make([]string, 0, len(using))
		for _, id := range using {
			parts = append(parts, g.node(id))
		}
		target += " REPLACE USING (" + strings.Join(parts, ", ") + ")"
	}
	conflict := g.child(e, "conflict")
	returning := g.child(e, "returning")
	// `DEFAULT VALUES` stands where the body would be -- but the reference
	// only WRITES it where RETURNING comes last, and drops it silently
	// everywhere else. The port keeps that, quirk and all.
	if yes, _ := e.Args["default"].(bool); yes && g.tables.ReturningEnd {
		body = clauses(body, "DEFAULT VALUES")
	}
	if g.tables.ReturningEnd {
		return clauses(out+target, body, conflict, returning)
	}
	return clauses(out+target, returning, body, conflict)
}

// writeValues writes the rows of a VALUES clause.
// writeValues writes the rows of a VALUES clause -- as the body of an INSERT,
// where it stands bare, or as a TABLE, where all but Databricks wrap it and
// it carries an alias of its own.
func (g *generator) writeValues(e *Expression) string {
	out := "VALUES " + g.list(e)
	if !standsWhereATableGoes(e) {
		// An INSERT's rows may still be named: `VALUES (1) AS new`.
		if alias := g.child(e, "alias"); alias != "" {
			if g.tables.ValuesTableWrapped {
				out = "(" + out + ")"
			}
			out += " AS " + alias
		}
		return out
	}
	if g.tables.ValuesTableWrapped {
		out = "(" + out + ")"
	}
	if alias := g.child(e, "alias"); alias != "" {
		out += " AS " + alias
	}
	return out
}

// writeDrop writes `DROP <kind> [IF EXISTS] <name>`.
// writtenKind is the kind a CREATE or DROP is written with: the word the
// dialect reads AS that kind -- ClickHouse records DATABASE as SCHEMA and
// writes it back as DATABASE.
func (g *generator) writtenKind(e *Expression) string {
	kind, _ := e.Args["kind"].(string)
	for word, recorded := range g.tables.CreatableKindNames {
		if recorded == kind {
			return word
		}
	}
	return kind
}

func (g *generator) writeDrop(e *Expression) string {
	kind := g.writtenKind(e)
	out := "DROP"
	// The words in front of the kind, then the kind, then the words after it,
	// each in the order the reference writes them.
	for _, flag := range []struct{ key, word string }{
		{"temporary", "TEMPORARY"}, {"materialized", "MATERIALIZED"},
	} {
		if set, _ := e.Args[flag.key].(bool); set {
			out += " " + flag.word
		}
	}
	out += " " + kind
	if set, _ := e.Args["concurrently"].(bool); set {
		out += " CONCURRENTLY"
	}
	out += " "
	if exists, _ := e.Args["exists"].(bool); exists {
		out += "IF EXISTS "
	}
	tables, _ := e.Args["tables"].([]*Expression)
	names := make([]string, 0, len(tables))
	for _, t := range tables {
		// T-SQL writes only the last two parts of a three-part name here,
		// dropping the catalog. That LOSES a part of the name, so the port
		// refuses rather than writing something that names another object.
		if catalog, _ := t.Args["catalog"].(*Expression); catalog != nil &&
			g.tables.TruncatesCatalog {
			t = withoutCatalog(t)
		}
		names = append(names, g.node(t))
	}
	out += strings.Join(names, ", ")
	// A FUNCTION or a PROCEDURE may be named with its SIGNATURE, because a
	// name alone need not say which of them is meant.
	if signature, _ := e.Args["expressions"].([]*Expression); len(signature) > 0 {
		parts := make([]string, 0, len(signature))
		for _, t := range signature {
			parts = append(parts, g.node(t))
		}
		out += " (" + strings.Join(parts, ", ") + ")"
	}
	for _, flag := range []struct{ key, word string }{
		{"cascade", "CASCADE"}, {"restrict", "RESTRICT"},
		{"constraints", "CONSTRAINTS"}, {"purge", "PURGE"},
		{"sync", "SYNC"}, {"force", "FORCE"},
	} {
		if set, _ := e.Args[flag.key].(bool); set {
			out += " " + flag.word
		}
	}
	return out
}

// writeColumnConstraint writes one thing said about a column. The wrapper is
// uniform and the KIND carries the meaning, so this only unwraps.
func (g *generator) writeColumnConstraint(e *Expression) string {
	if name := g.child(e, "this"); name != "" {
		return "CONSTRAINT " + name + " " + g.child(e, "kind")
	}
	return g.child(e, "kind")
}

// writeReference writes what a column points AT: the table, the columns of it
// when they were named, and what happens to this row when that one changes.
func (g *generator) writeReference(e *Expression) string {
	out := "REFERENCES " + g.child(e, "this")
	options, _ := e.Args["options"].([]string)
	for _, option := range options {
		out += " " + option
	}
	return out
}

// The constraint kinds, each a fixed phrase or a phrase with one operand.
func (g *generator) writeNotNullConstraint(e *Expression) string {
	if allow, _ := e.Args["allow_null"].(bool); allow {
		return "NULL"
	}
	return "NOT NULL"
}

func (g *generator) writeDefaultConstraint(e *Expression) string {
	return "DEFAULT " + g.child(e, "this")
}

func (g *generator) writePrimaryKeyConstraint(e *Expression) string {
	out := "PRIMARY KEY"
	// The direction is written only when the statement said one; the argument
	// is absent otherwise, which is not the same as false.
	if desc, ok := e.Args["desc"].(bool); ok {
		if desc {
			return out + " DESC"
		}
		return out + " ASC"
	}
	return out
}

// writeUniqueConstraint writes UNIQUE, over a column list when it has one.
// writeAutoIncrementConstraint writes an auto-numbering column. The spelling
// is the dialect's whole answer -- `AUTO_INCREMENT`, `IDENTITY`, or the long
// GENERATED form -- and DuckDB writes nothing at all, which drops the
// numbering, so the port refuses there instead.
func (g *generator) writeAutoIncrementConstraint(e *Expression) string {
	if spelling := g.tables.AutoIncrementSQL; spelling != "" {
		return spelling
	}
	return g.fail(e.Class + ", which this dialect writes nowhere")
}

func (g *generator) writeUniqueConstraint(e *Expression) string {
	if !g.tables.UniqueConstraintWritten {
		// This dialect has no such constraint and the reference DROPS it,
		// which silently gives up the guarantee the statement was making.
		return g.fail(e.Class + ", which this dialect writes nowhere")
	}
	out := "UNIQUE"
	// Two NULLs count as equal here, so a second row holding one breaks the
	// constraint. Dropping the words says the opposite. They stand between
	// the word and the columns, where there are any.
	if nulls, _ := e.Args["nulls"].(bool); nulls {
		out += " NULLS NOT DISTINCT"
	}
	if columns, _ := e.Args["this"].(*Expression); columns != nil {
		out += " " + g.node(columns)
	}
	// MySQL's `UNIQUE (b) USING BTREE` names the index after the columns.
	if indexType, ok := e.Args["index_type"].(string); ok && indexType != "" {
		out += " USING " + indexType
	}
	return out
}

// writePrimaryKey writes a key over the columns of the whole table.
func (g *generator) writePrimaryKey(e *Expression) string {
	out := "PRIMARY KEY"
	// MySQL's own index name, where the statement gave the key one:
	// `PRIMARY KEY pk_name (id)`.
	if name := g.child(e, "this"); name != "" {
		out += " " + name
	}
	out += " (" + g.list(e) + ")"
	// An index's own vocabulary may follow the columns: `PRIMARY KEY (i)
	// INCLUDE (a)` carries a column alongside the key rather than in it, and
	// `PRIMARY KEY (i) USING BTREE` carries the index method -- the one part
	// writeIndexParameters writes with no leading space of its own, because
	// its other callers (Index, EXCLUDE) supply theirs differently.
	if params, _ := e.Args["include"].(*Expression); params != nil {
		written := g.writeIndexParameters(params)
		if written != "" && !strings.HasPrefix(written, " ") {
			out += " "
		}
		out += written
	}
	// The words the key carries after it, in the order they were written.
	if options, _ := e.Args["options"].([]string); len(options) > 0 {
		out += " " + strings.Join(options, " ")
	}
	return out
}

// writeCompressConstraint writes which of a column's values are stored short:
// a list, one value, or nothing at all.
func (g *generator) writeCompressConstraint(e *Expression) string {
	switch v := e.Args["this"].(type) {
	case []*Expression:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, g.node(item))
		}
		return "COMPRESS (" + strings.Join(parts, ", ") + ")"
	case *Expression:
		if v != nil {
			return "COMPRESS " + g.node(v)
		}
	}
	return "COMPRESS"
}

// writeCaseSpecificConstraint writes whether the column's values are compared
// with their case or without it.
func (g *generator) writeCaseSpecificConstraint(e *Expression) string {
	if not, _ := e.Args["not_"].(bool); not {
		return "NOT CASESPECIFIC"
	}
	return "CASESPECIFIC"
}

// writeOnCommitProperty writes what happens to a temporary table's rows when
// the transaction ends.
func (g *generator) writeOnCommitProperty(e *Expression) string {
	if drop, _ := e.Args["delete"].(bool); drop {
		return "ON COMMIT DELETE ROWS"
	}
	return "ON COMMIT PRESERVE ROWS"
}

// writeDirectory writes the FILES a statement writes into rather than a table:
// `INSERT OVERWRITE LOCAL DIRECTORY 'x'`.
func (g *generator) writeDirectory(e *Expression) string {
	out := "DIRECTORY " + g.child(e, "this")
	if local, _ := e.Args["local"].(bool); local {
		out = "LOCAL " + out
	}
	if format := g.child(e, "row_format"); format != "" {
		out += " " + format
	}
	return out
}

// writeRowFormatDelimited writes how the rows and the values in them are
// separated in those files.
func (g *generator) writeRowFormatDelimited(e *Expression) string {
	out := "ROW FORMAT DELIMITED"
	for _, clause := range []struct{ key, words string }{
		{"fields", "FIELDS TERMINATED BY"},
		{"escaped", "ESCAPED BY"},
		{"collection_items", "COLLECTION ITEMS TERMINATED BY"},
		{"map_keys", "MAP KEYS TERMINATED BY"},
		{"lines", "LINES TERMINATED BY"},
		{"null", "NULL DEFINED AS"},
	} {
		if text := g.child(e, clause.key); text != "" {
			out += " " + clause.words + " " + text
		}
	}
	return out
}

// writeTimeseriesKey writes a key member that holds the TIME a row belongs to
// rather than anything to sort by.
func (g *generator) writeTimeseriesKey(e *Expression) string {
	return g.child(e, "this") + " TIMESERIES"
}

// writeForeignKey writes the columns that point at another table, and where.
func (g *generator) writeForeignKey(e *Expression) string {
	return "FOREIGN KEY (" + g.list(e) + ") " + g.child(e, "reference")
}

// writeConstraint writes a NAMED constraint on the table. It holds a LIST of
// the kinds it names -- one in practice, but the shape is a list.
func (g *generator) writeConstraint(e *Expression) string {
	items, _ := e.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		// A bare Properties entry -- T-SQL's own WITH (PAD_INDEX=ON, ...)
		// behind a key's index -- wraps its OWN word and parentheses here:
		// the generic Properties writer is the one the whole CREATE owns,
		// which places its wrap around properties gathered from the WHOLE
		// statement rather than around one item standing alone in a list.
		if item.Class == "Properties" {
			props, _ := item.Args["expressions"].([]*Expression)
			rendered := make([]string, 0, len(props))
			for _, prop := range props {
				rendered = append(rendered, g.node(prop))
			}
			parts = append(parts, "WITH ("+strings.Join(rendered, ", ")+")")
			continue
		}
		parts = append(parts, g.node(item))
	}
	return "CONSTRAINT " + g.child(e, "this") + " " + strings.Join(parts, " ")
}

// writeCheckConstraint writes a condition every row has to satisfy.
// writeComputedConstraint writes a column the engine fills for itself. The
// spelling is the dialect's whole answer -- PostgreSQL keeps the words
// GENERATED ALWAYS and STORED, and the neutral dialect writes only `AS x`.
func (g *generator) writeComputedConstraint(e *Expression) string {
	// MySQL writes the generated column with the expression unwrapped from
	// any parentheses it was read with, and always says STORED or VIRTUAL.
	if g.dialect == "mysql" {
		this, _ := e.Args["this"].(*Expression)
		for this != nil && this.Class == "Paren" {
			this, _ = this.Args["this"].(*Expression)
		}
		if this == nil {
			return g.fail(e.Class + " with no expression")
		}
		word := "VIRTUAL"
		if persisted, _ := e.Args["persisted"].(bool); persisted {
			word = "STORED"
		}
		return "GENERATED ALWAYS AS (" + g.node(this) + ") " + word
	}
	spelling := g.tables.ComputedColumnSpelling
	if spelling == "" {
		return g.fail(e.Class + ", which this dialect writes another way")
	}
	out := strings.ReplaceAll(spelling, "{expr}", g.child(e, "this"))
	persisted, _ := e.Args["persisted"].(bool)
	notNull, _ := e.Args["not_null"].(bool)
	if !persisted && !notNull {
		return out
	}
	// Whether the value is written down rather than recomputed, and whether
	// it may be null. Only the dialects that spell the constraint with a bare
	// AS have anywhere to put the words -- the others wrap the expression in
	// a GENERATED of their own, which has no room for them and would drop
	// what the column SAYS rather than how it is spelled.
	if !strings.HasPrefix(spelling, "AS ") {
		return g.fail(e.Class + " PERSISTED, which this dialect writes nowhere")
	}
	if notNull {
		return out + " PERSISTED NOT NULL"
	}
	return out + " PERSISTED"
}

// writeGeneratedAsIdentity writes a column the engine numbers for itself.
func (g *generator) writeGeneratedAsIdentity(e *Expression) string {
	// T-SQL has a short spelling of its own -- `IDENTITY(7, 9)` -- with
	// nowhere to put CYCLE, ON NULL or ALWAYS. A column that says one of
	// those is refused rather than written without it.
	if short := g.tables.IdentityShortSQL; short != "" {
		if always, _ := e.Args["this"].(bool); always {
			return g.fail(e.Class + " ALWAYS, which this dialect writes as BY DEFAULT")
		}
		if cycle, _ := e.Args["cycle"].(bool); cycle {
			return g.fail(e.Class + " CYCLE, which this dialect writes nowhere")
		}
		if onNull, _ := e.Args["on_null"].(bool); onNull {
			return g.fail(e.Class + " ON NULL, which this dialect writes nowhere")
		}
		if value := g.child(e, "expression"); value != "" {
			return g.fail(e.Class + " over an expression, which this dialect writes nowhere")
		}
		start, increment := g.child(e, "start"), g.child(e, "increment")
		if start == "" {
			start = "1"
		}
		if increment == "" {
			increment = "1"
		}
		short = strings.ReplaceAll(short, "{start}", start)
		return strings.ReplaceAll(short, "{increment}", increment)
	}
	if !g.tables.IdentityWritten {
		// T-SQL has no such constraint and rewrites every one into
		// `IDENTITY(start, increment)`, which drops CYCLE and ON NULL with
		// it.
		return g.fail(e.Class + ", which this dialect writes another way")
	}
	out := "GENERATED "
	if always, _ := e.Args["this"].(bool); always {
		out += "ALWAYS"
	} else {
		out += "BY DEFAULT"
		if onNull, _ := e.Args["on_null"].(bool); onNull {
			out += " ON NULL"
		}
	}
	// An identity carrying an EXPRESSION is a computed column the engine does
	// not store; the reference records it here rather than as a Computed.
	if value := g.child(e, "expression"); value != "" {
		return out + " AS (" + value + ")"
	}
	out += " AS IDENTITY"
	var options []string
	if start := g.child(e, "start"); start != "" {
		options = append(options, "START WITH "+start)
	}
	if increment := g.child(e, "increment"); increment != "" {
		options = append(options, "INCREMENT BY "+increment)
	}
	if minvalue := g.child(e, "minvalue"); minvalue != "" {
		options = append(options, "MINVALUE "+minvalue)
	}
	if maxvalue := g.child(e, "maxvalue"); maxvalue != "" {
		options = append(options, "MAXVALUE "+maxvalue)
	}
	// Unset (nil) means neither CYCLE nor NO CYCLE was written; the two
	// written forms are otherwise indistinguishable from a plain bool.
	if cycle, ok := e.Args["cycle"].(bool); ok {
		if cycle {
			options = append(options, "CYCLE")
		} else {
			options = append(options, "NO CYCLE")
		}
	}
	if len(options) == 0 {
		return out
	}
	return out + " (" + strings.Join(options, " ") + ")"
}

func (g *generator) writeCheckConstraint(e *Expression) string {
	out := "CHECK (" + g.child(e, "this") + ")"
	if enforced, _ := e.Args["enforced"].(bool); enforced {
		out += " ENFORCED"
	}
	return out
}

func (g *generator) writeCommentConstraint(e *Expression) string {
	// A dialect with nowhere to say it says nothing: PostgreSQL and DuckDB
	// write no column comment in a CREATE at all.
	if !g.tables.ColumnCommentWritten {
		return ""
	}
	return "COMMENT " + g.child(e, "this")
}

func (g *generator) writeCollateConstraint(e *Expression) string {
	return "COLLATE " + g.child(e, "this")
}

// writeAlter writes `ALTER TABLE [IF EXISTS] <name> <actions>`.
func (g *generator) writeAlter(e *Expression) string {
	kind, _ := e.Args["kind"].(string)
	out := "ALTER " + kind + " "
	if exists, _ := e.Args["exists"].(bool); exists {
		out += "IF EXISTS "
	}
	// ONLY says this table and not the ones that inherit from it; on an ALTER
	// the flag is on the statement rather than on the table.
	if e.Args["only"] == true {
		out += "ONLY "
	}
	out += g.child(e, "this")
	// Whether the rows already there are tested against what is being added.
	// Three states: the words CHECK, the word NOCHECK, and neither -- so an
	// absent argument is not the same as a false one.
	switch e.Args["check"] {
	case true:
		out += " WITH CHECK"
	case nil:
		out += " WITH NOCHECK"
	}
	actions, _ := e.Args["actions"].([]*Expression)
	was := g.inColumnList
	g.inColumnList = true
	parts := make([]string, 0, len(actions))
	for i, action := range actions {
		switch action.Class {
		case "ColumnDef":
			// T-SQL says neither the word COLUMN nor a second ADD: it writes
			// `ADD a INT, b INT` for the same list of definitions.
			lead := ""
			if i == 0 || g.tables.AlterRepeatsAdd {
				lead = "ADD "
				if g.tables.AlterAddColumnWord {
					lead += "COLUMN "
				}
			}
			if exists, _ := action.Args["exists"].(bool); exists {
				lead += "IF NOT EXISTS "
			}
			parts = append(parts, lead+g.node(action))
		case "Drop":
			// A Drop inside an ALTER names one thing on the table -- a COLUMN
			// or a CONSTRAINT -- and the kind is written the same way the
			// statement-level DROP writes it.
			tables, _ := action.Args["tables"].([]*Expression)
			if len(tables) != 1 {
				g.inColumnList = was
				return g.fail(e.Class + " dropping more than one thing")
			}
			kind, _ := action.Args["kind"].(string)
			if kind == "" {
				kind = "COLUMN"
			}
			text := "DROP " + kind + " "
			if exists, _ := action.Args["exists"].(bool); exists {
				text += "IF EXISTS "
			}
			text += g.node(tables[0])
			if cascade, _ := action.Args["cascade"].(bool); cascade {
				text += " CASCADE"
			}
			if restrict, _ := action.Args["restrict"].(bool); restrict {
				text += " RESTRICT"
			}
			parts = append(parts, text)
		case "Select", "Union", "Except", "Intersect":
			// A VIEW is altered by being GIVEN a new query, and the query is
			// introduced the same way a CREATE introduces one.
			parts = append(parts, "AS "+g.node(action))
		default:
			parts = append(parts, g.node(action))
		}
	}
	g.inColumnList = was
	out += " " + strings.Join(parts, ", ")
	out += g.alterOptionText(e)
	// A constraint added NOT VALID is not checked against the rows already
	// there, and the words go after everything the statement does.
	if notValid, _ := e.Args["not_valid"].(bool); notValid {
		out += " NOT VALID"
	}
	return out
}

// writeAddConstraint writes the constraints an ALTER adds. They are a LIST on
// the node, as the reference keeps them.
func (g *generator) exprListSep(e *Expression, key string) string {
	// An index's options are written one after another with a space between
	// them. Every other list a template fills is a CSV.
	if key == "options" && e.Class == "IndexColumnConstraint" {
		return " "
	}
	return ", "
}

func (g *generator) alterOptionText(e *Expression) string {
	options, _ := e.Args["options"].([]*Expression)
	if len(options) == 0 {
		return ""
	}
	parts := make([]string, 0, len(options))
	for _, opt := range options {
		parts = append(parts, g.node(opt))
	}
	return ", " + strings.Join(parts, ", ")
}

func (g *generator) writeAddConstraint(e *Expression) string {
	items, _ := e.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, g.node(item))
	}
	return "ADD " + strings.Join(parts, ", ")
}

// writeAddPartition writes a slice of the table an ALTER adds -- the
// PARTITION(...) call itself, an optional IF NOT EXISTS, and an optional
// LOCATION after it.
func (g *generator) writeAddPartition(e *Expression) string {
	out := "ADD "
	if exists, _ := e.Args["exists"].(bool); exists {
		out += "IF NOT EXISTS "
	}
	out += g.child(e, "this")
	if location := g.child(e, "location"); location != "" {
		out += " " + location
	}
	return out
}

// writeXMLTable writes `XMLTABLE([XMLNAMESPACES(...),] 'path' [PASSING
// ...] [RETURNING SEQUENCE BY REF] [COLUMNS ...])`, each optional part
// carrying its own word and a space in front of it.
func (g *generator) writeXMLTable(e *Expression) string {
	out := "XMLTABLE("
	if namespaces, _ := e.Args["namespaces"].([]*Expression); len(namespaces) > 0 {
		out += "XMLNAMESPACES(" + g.joined(namespaces) + "), "
	}
	out += g.child(e, "this")
	if passing, _ := e.Args["passing"].([]*Expression); len(passing) > 0 {
		out += " PASSING " + g.joined(passing)
	}
	if byRef, _ := e.Args["by_ref"].(bool); byRef {
		out += " RETURNING SEQUENCE BY REF"
	}
	if columns, _ := e.Args["columns"].([]*Expression); len(columns) > 0 {
		out += " COLUMNS " + g.joined(columns)
	}
	return out + ")"
}

// writeXMLNamespace writes one of an XMLTABLE's own namespaces: aliased --
// `'uri' AS ns` -- or, unaliased, the default namespace, which the word
// DEFAULT says explicitly since nothing else marks it.
func (g *generator) writeXMLNamespace(e *Expression) string {
	this, _ := e.Args["this"].(*Expression)
	written := g.node(this)
	if this != nil && this.Class == "Alias" {
		return written
	}
	return "DEFAULT " + written
}

// writeComprehension writes DuckDB's own list comprehension: `x FOR x IN l`,
// with an optional index name after a comma and an optional IF condition.
func (g *generator) writeComprehension(e *Expression) string {
	position := ""
	if pos, _ := e.Args["position"].(*Expression); pos != nil {
		position = ", " + g.node(pos)
	}
	condition := ""
	if cond, _ := e.Args["condition"].(*Expression); cond != nil {
		condition = " IF " + g.node(cond)
	}
	return g.child(e, "this") + " FOR " + g.child(e, "expression") + position +
		" IN " + g.child(e, "iterator") + condition
}

// writeRenameColumn writes the new name one column takes.
func (g *generator) writeRenameColumn(e *Expression) string {
	out := "RENAME COLUMN "
	if exists, _ := e.Args["exists"].(bool); exists {
		out += "IF EXISTS "
	}
	return out + g.child(e, "this") + " TO " + g.child(e, "to")
}

// writeAlterColumnDrop writes DROP DEFAULT, or DROP/SET NOT NULL when the
// column's nullability is what changed. A drop with no nullability word is
// the default being removed.
func (g *generator) writeAlterColumnDrop(out string, e *Expression) string {
	if _, said := e.Args["allow_null"].(bool); said {
		keyword := "SET"
		if drop, _ := e.Args["drop"].(bool); drop {
			keyword = "DROP"
		}
		return out + " " + keyword + " NOT NULL"
	}
	if drop, _ := e.Args["drop"].(bool); drop {
		return out + " DROP DEFAULT"
	}
	return g.fail(e.Class + " that says nothing about the column")
}

// writeAlterColumn writes what an ALTER says about one column. Exactly one of
// the four slots is filled, and which one it is says what the statement does.
func (g *generator) writeAlterColumn(e *Expression) string {
	// MySQL has no ALTER COLUMN ... SET DATA TYPE at all -- a type change is
	// its own MODIFY COLUMN, carrying only the column and its new type (no
	// COLLATE, no USING; those never parse for mysql to begin with).
	if g.dialect == "mysql" {
		if e.Args["dtype"] != nil {
			out := "MODIFY COLUMN " + g.child(e, "this") + " " + g.child(e, "dtype")
			if allowNull, said := e.Args["allow_null"].(bool); said {
				if allowNull {
					out += " NULL"
				} else {
					out += " NOT NULL"
				}
			}
			return out
		}
	}
	out := "ALTER COLUMN " + g.child(e, "this")
	if visible, _ := e.Args["visible"].(string); visible != "" {
		return out + " SET " + visible
	}
	switch {
	case e.Args["dtype"] != nil:
		// The phrase in front of the new type is the dialect's: `SET DATA
		// TYPE` in most, `TYPE` in Databricks, nothing at all in T-SQL.
		if word := g.tables.AlterColumnTypeWord; word != "" {
			out += " " + word
		}
		out += " " + g.child(e, "dtype")
		if collate := g.child(e, "collate"); collate != "" {
			out += " COLLATE " + collate
		}
		if using := g.child(e, "using"); using != "" {
			out += " USING " + using
		}
		// Whether the column still takes nulls. Where the dialect does not
		// write the words the reference drops them, which would say the
		// opposite of what the statement said -- so the port refuses instead.
		if allowNull, said := e.Args["allow_null"].(bool); said {
			if !g.tables.AlterColumnNullabilityWritten {
				return g.fail(e.Class + " that says whether nulls are allowed, " +
					"which this dialect writes nowhere")
			}
			if allowNull {
				out += " NULL"
			} else {
				out += " NOT NULL"
			}
		}
	case e.Args["default"] != nil:
		out += " SET DEFAULT " + g.child(e, "default")
	case e.Args["comment"] != nil:
		out += " COMMENT " + g.child(e, "comment")
	default:
		return g.writeAlterColumnDrop(out, e)
	}
	return out
}

// writeAlterRename writes the new name a table takes.
// writeDateDeltaCall writes DATEADD/DATEDIFF(unit, amount|start, date|end) --
// Redshift's own spelling for TsOrDsAdd/TsOrDsDiff, overriding Postgres's
// (which these classes would otherwise inherit): the unit as a bare word,
// then the two operands in the order the tree already holds them.
func (g *generator) writeDateDeltaCall(name string, e *Expression) string {
	unit, _ := e.Args["unit"].(*Expression)
	if unit == nil {
		unit = New("Var", Arg{"this", "DAY"})
	}
	return name + "(" + g.node(unit) + ", " + g.child(e, "expression") + ", " + g.child(e, "this") + ")"
}

// Databricks builds these same two classes from Spark's own DATE_ADD/
// DATEDIFF grammar, and writes them a different way entirely -- so this
// override, Redshift's own simple call spelling, only applies there. Every
// other dialect falls through to its ordinary probe-generated rendering.
func (g *generator) writeTsOrDsAdd(e *Expression) string {
	if g.dialect != "redshift" {
		return g.spell(e)
	}
	return g.writeDateDeltaCall("DATEADD", e)
}

func (g *generator) writeTsOrDsDiff(e *Expression) string {
	if g.dialect != "redshift" {
		return g.spell(e)
	}
	return g.writeDateDeltaCall("DATEDIFF", e)
}

// writeList writes LIST(a, b, ...), Materialize's own `LIST[a, b, ...]`
// bracket sugar excepted -- and even Materialize keeps the call form when
// the single argument is a SELECT, since `LIST[SELECT ...]` is not the
// syntax it read that shape from.
func (g *generator) writeList(e *Expression) string {
	if g.dialect != "materialize" {
		return g.spell(e)
	}
	items, _ := e.Args["expressions"].([]*Expression)
	if len(items) == 1 && holdsAQuery(items[0]) {
		return "LIST(" + g.node(items[0]) + ")"
	}
	return "LIST[" + g.list(e) + "]"
}

// writeConcat writes CONCAT(a, b, ...). Redshift always writes it as a `||`
// chain instead, unconditionally -- not dependent on the tree's own
// `coalesce` flag, which Redshift's own CONCAT() always sets anyway.
func (g *generator) writeConcat(e *Expression) string {
	items, _ := e.Args["expressions"].([]*Expression)
	if len(items) > 0 && g.tables.ConcatAsDPipe {
		chain := items[0]
		for _, next := range items[1:] {
			chain = New("DPipe", Arg{"this", chain}, Arg{"expression", next})
		}
		return g.node(chain)
	}
	// A single argument is sometimes written bare: `CONCAT(a)` and `a` mean
	// the same thing, and a dialect that does not accept the one-argument
	// call at all still has to write something for a tree that holds one.
	if len(items) == 1 && !g.tables.SupportsSingleArgConcat {
		return g.node(items[0])
	}
	return "CONCAT(" + g.list(e) + ")"
}

// writeMedian writes MEDIAN(x) as the reference does: as itself where the
// dialect has it, and as the 0.5 PERCENTILE_CONT where it does not -- SQLite,
// MySQL, Presto and PostgreSQL. The probe recorded no spelling for those,
// because the reference writes a different call there rather than renaming
// this one.
func (g *generator) writeMedian(e *Expression) string {
	if g.tables.SupportsMedian {
		return g.spell(e)
	}
	this, _ := e.Args["this"].(*Expression)
	if this == nil {
		return g.fail("Median without an argument")
	}
	half := New("Literal", Arg{"this", "0.5"}, Arg{"is_string", false})
	// The argument is copied: building the percentile over the node itself
	// would reparent it, and writing a tree must not change it.
	return g.node(New("PercentileCont", Arg{"this", this.Copy()}, Arg{"expression", half}))
}

// writeAlterDistStyle writes Redshift's `ALTER DISTSTYLE <style>` or `ALTER
// DISTSTYLE KEY DISTKEY <column>` -- which of the two depends on what kind
// of node `this` actually is, not on which keyword read it in: a bare style
// name parses as a Var, a column as anything else.
func (g *generator) writeAlterDistStyle(e *Expression) string {
	this, _ := e.Args["this"].(*Expression)
	text := g.child(e, "this")
	if this == nil || this.Class != "Var" {
		text = "KEY DISTKEY " + text
	}
	return "ALTER DISTSTYLE " + text
}

// writeAlterSortKey writes Redshift's `ALTER [COMPOUND] SORTKEY <AUTO|NONE>`
// or `... SORTKEY (<columns>)`.
func (g *generator) writeAlterSortKey(e *Expression) string {
	out := "ALTER"
	if compound, _ := e.Args["compound"].(bool); compound {
		out += " COMPOUND"
	}
	out += " SORTKEY "
	if this := g.child(e, "this"); this != "" {
		return out + this
	}
	return out + "(" + g.list(e) + ")"
}

func (g *generator) writeAlterRename(e *Expression) string {
	target, _ := e.Args["this"].(*Expression)
	if target == nil {
		return g.fail(e.Class + " with no target")
	}
	switch g.tables.RenameTarget {
	case "whole":
		return "RENAME TO " + g.node(target)
	case "name":
		// The new table lives where the old one did, so the qualifier is not
		// written. Only the name is.
		name, _ := target.Args["this"].(*Expression)
		if name == nil {
			return g.fail(e.Class + " with no name")
		}
		return "RENAME TO " + g.node(name)
	}
	// This dialect writes another statement entirely -- T-SQL calls a stored
	// procedure -- which is a transformation rather than a spelling.
	return g.fail(e.Class + ", which this dialect writes another way")
}

// writeUpdate writes `UPDATE <table> SET a = 1 [FROM ...] [WHERE ...]`.
//
// It serves two shapes. As a statement it has a target and a SET list; as the
// action of a MERGE branch it has the list alone, or -- DuckDB's `WHEN MATCHED
// THEN UPDATE` -- neither.
func (g *generator) writeUpdate(e *Expression) string {
	head := g.withPrefix(e, "UPDATE")
	if hint := g.child(e, "hint"); hint != "" {
		head += " " + hint
	}
	if this := g.child(e, "this"); this != "" {
		head += " " + this
	}
	if items, _ := e.Args["expressions"].([]*Expression); len(items) > 0 {
		head += " SET " + g.list(e)
	}
	returning := g.child(e, "returning")
	from := g.child(e, "from_")
	where := g.child(e, "where")
	options := g.writeQueryHintOptions(e)
	order := g.child(e, "order")
	limit := g.child(e, "limit")
	if g.tables.ReturningEnd {
		return clauses(head, from, where, returning, order, limit, options)
	}
	// T-SQL writes it here, between the assignments and the FROM.
	return clauses(head, returning, from, where, order, limit, options)
}

// clauses joins what a statement is made of, skipping the parts it has none
// of. The writers return their clause without a leading space, so the spaces
// belong to whoever puts them in a row.
func clauses(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " ")
}

// writeDelete writes `DELETE FROM <table> [USING ...] [WHERE ...]`.
func (g *generator) writeDelete(e *Expression) string {
	this := g.child(e, "this")
	if this == "" {
		// A DELETE inside an ALTER names no table of its own: the ALTER has
		// already named it, and what is left is which rows go.
		if where := g.child(e, "where"); where != "" {
			return "DELETE " + where
		}
		return g.fail(e.Class + " with no table")
	}
	// MySQL's Multiple-Table DELETE names, before the FROM, which of the
	// tables joined there actually lose rows -- and T-SQL's OUTPUT sits in
	// that very spot, straight after the verb: `DELETE x OUTPUT x.a FROM z`.
	tablesWord := ""
	if tables, _ := e.Args["tables"].([]*Expression); len(tables) > 0 {
		parts := make([]string, 0, len(tables))
		for _, t := range tables {
			parts = append(parts, g.node(t))
		}
		tablesWord = " " + strings.Join(parts, ", ")
	}
	body := "FROM " + this
	if using, _ := e.Args["using"].([]*Expression); len(using) > 0 {
		parts := make([]string, 0, len(using))
		for _, t := range using {
			// A comma join hangs off the table it follows and is written by
			// the table, which is why `USING a, b` is one entry here.
			parts = append(parts, g.node(t))
		}
		body += " USING " + strings.Join(parts, ", ")
	}
	cluster := g.child(e, "cluster")
	where := g.child(e, "where")
	returning := g.child(e, "returning")
	// Presto, Trino and DuckDB rewrite a multi-table DELETE (dropping the
	// joins, or turning them into a comma list), which this port does not.
	if g.dialect == "presto" || g.dialect == "trino" || g.dialect == "duckdb" {
		if target, _ := e.Args["this"].(*Expression); target != nil && target.Args["joins"] != nil {
			return g.fail(e.Class + " over a join, which this dialect rewrites")
		}
		if using, _ := e.Args["using"].([]*Expression); len(using) > 0 && using[0].Args["joins"] != nil {
			return g.fail(e.Class + " USING a join, which this dialect rewrites")
		}
		if tables, _ := e.Args["tables"].([]*Expression); len(tables) > 0 {
			return g.fail(e.Class + " naming its tables, which this dialect rewrites")
		}
	}
	order := g.child(e, "order")
	verb := g.withPrefix(e, "DELETE")
	if hint := g.child(e, "hint"); hint != "" {
		verb += " " + hint
	}
	limit := ""
	if top, _ := e.Args["limit"].(*Expression); e.Args["top"] == true && top != nil {
		if g.dialect != "tsql" {
			return g.fail("DELETE TOP outside T-SQL")
		}
		verb += " " + g.writeLimitWord(top, "TOP ")
	} else {
		limit = g.child(e, "limit")
	}
	verb += tablesWord
	if g.tables.ReturningEnd {
		return clauses(verb, body, cluster, where, returning, order, limit)
	}
	return clauses(verb, returning, body, cluster, where, order, limit)
}

// writeReturning writes the clause that says which rows a write hands back.
// T-SQL calls it OUTPUT; writeUpdate and writeDelete put it where the dialect
// wants it.
func (g *generator) writeReturning(e *Expression) string {
	out := g.tables.ReturningWord + " " + g.list(e)
	// T-SQL's OUTPUT writes the rows somewhere as well as returning them --
	// a table variable or a plain name, and no other dialect's RETURNING
	// takes one at all.
	if into, _ := e.Args["into"].(*Expression); into != nil {
		out += " INTO " + g.node(into)
	}
	return out
}

// writeMerge writes `MERGE INTO <target> USING <source> ON <cond> WHEN ...`.
//
// DuckDB's match is a column list rather than a condition, and it takes the
// place of the ON entirely rather than sitting beside it.
func (g *generator) writeMerge(e *Expression) string {
	target, _ := e.Args["this"].(*Expression)
	using := g.child(e, "using")
	whens, _ := e.Args["whens"].(*Expression)
	if target == nil || using == "" || whens == nil {
		// All three are what a MERGE IS: two relations and what to do about
		// how they line up. Writing it without one names no statement.
		return g.fail(e.Class + " missing what it matches or what it does")
	}
	// T-SQL's own locking hint stands BEFORE the target's alias --
	// `mytable WITH (HOLDLOCK) AS T` -- where the generic table writer would
	// put the alias first, same as it does everywhere else a table stands.
	// The alias is pulled off for this one render and appended after, rather
	// than written where the table writer would put it.
	targetAlias, hasAlias := target.Args["alias"].(*Expression)
	hints, _ := target.Args["hints"].([]*Expression)
	splitAlias := hasAlias && targetAlias != nil && len(hints) > 0 && hints[0].Class == "WithTableHint"
	var this string
	if splitAlias {
		target.Set("alias", nil)
		this = g.node(target) + " AS " + g.node(targetAlias)
		target.Set("alias", targetAlias)
	} else {
		this = g.node(target)
	}
	if this == "" {
		return g.fail(e.Class + " missing what it matches or what it does")
	}
	if g.tables.MergeWithoutTarget {
		g.markMergeTargets(target, whens)
	}
	out := g.withPrefix(e, "MERGE INTO "+this+" USING "+using)
	if on := g.child(e, "on"); on != "" {
		out += " ON " + on
	} else if columns, _ := e.Args["using_cond"].([]*Expression); len(columns) > 0 {
		parts := make([]string, 0, len(columns))
		for _, c := range columns {
			parts = append(parts, g.node(c))
		}
		out += " USING (" + strings.Join(parts, ", ") + ")"
	}
	return clauses(out, g.child(e, "whens"), g.child(e, "returning"))
}

// writeWhens writes the branches, in the order they were written.
func (g *generator) writeWhens(e *Expression) string {
	items, _ := e.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, g.node(item))
	}
	return strings.Join(parts, " ")
}

// writeWhen writes one branch.
//
// The INSERT and UPDATE spellings are built HERE rather than by their own
// writers: a branch's `INSERT (a, b) VALUES (1, 2)` names no table and is not
// the statement of the same name.
func (g *generator) writeWhen(e *Expression) string {
	out := "WHEN "
	if matched, _ := e.Args["matched"].(bool); matched {
		out += "MATCHED"
	} else {
		out += "NOT MATCHED"
	}
	if source, _ := e.Args["source"].(bool); source {
		out += " BY SOURCE"
	}
	if condition := g.child(e, "condition"); condition != "" {
		out += " AND " + condition
	}
	out += " THEN "

	then, _ := e.Args["then"].(*Expression)
	if then == nil {
		return g.fail(e.Class + " with no action")
	}
	switch then.Class {
	case "Insert":
		action := "INSERT"
		if this := g.child(then, "this"); this != "" {
			action += " " + this
		}
		if values := g.child(then, "expression"); values != "" {
			action += " VALUES " + values
		}
		return out + action
	case "Update":
		if items, _ := then.Args["expressions"].([]*Expression); len(items) > 0 {
			return out + "UPDATE SET " + g.list(then)
		}
		return out + "UPDATE"
	}
	return out + g.node(then)
}

// markMergeTargets finds the columns a MERGE branch ASSIGNS whose qualifier
// names the target table -- by its own name or by its alias -- so that
// writeColumn leaves the qualifier off.
//
// Only the assigned side. The condition, the right-hand side of an assignment
// and the VALUES of an INSERT all still refer to two tables and keep their
// qualifiers; the column LIST of an INSERT does not.
func (g *generator) markMergeTargets(table, whens *Expression) {
	targets := map[string]bool{}
	if name, _ := table.Args["this"].(*Expression); name != nil {
		targets[g.normalized(name)] = true
	}
	if alias, _ := table.Args["alias"].(*Expression); alias != nil {
		if name, _ := alias.Args["this"].(*Expression); name != nil {
			targets[g.normalized(name)] = true
		}
	}

	branches, _ := whens.Args["expressions"].([]*Expression)
	for _, when := range branches {
		then, _ := when.Args["then"].(*Expression)
		if then == nil {
			continue
		}
		switch then.Class {
		case "Update":
			g.markAssignedTargets(then, targets)
		case "Insert":
			columns, _ := then.Args["this"].(*Expression)
			if columns == nil || columns.Class != "Tuple" {
				continue
			}
			items, _ := columns.Args["expressions"].([]*Expression)
			for _, item := range items {
				g.markIfTarget(item, targets)
			}
		}
	}
}

// markAssignedTargets walks an UPDATE branch for every equality in it, as the
// reference does: an assignment nested inside another expression is assigned
// just the same. A subquery is its own scope and is left alone.
func (g *generator) markAssignedTargets(e *Expression, targets map[string]bool) {
	if e == nil || e.Class == "Select" || e.Class == "Subquery" {
		return
	}
	if e.Class == "EQ" {
		if lhs, _ := e.Args["this"].(*Expression); lhs != nil {
			g.markIfTarget(lhs, targets)
		}
	}
	for _, arg := range e.Args {
		switch child := arg.(type) {
		case *Expression:
			g.markAssignedTargets(child, targets)
		case []*Expression:
			for _, one := range child {
				g.markAssignedTargets(one, targets)
			}
		}
	}
}

func (g *generator) markIfTarget(column *Expression, targets map[string]bool) {
	if column == nil || column.Class != "Column" {
		return
	}
	qualifier, _ := column.Args["table"].(*Expression)
	if qualifier == nil || !targets[g.normalized(qualifier)] {
		return
	}
	if g.mergeTarget == nil {
		g.mergeTarget = map[*Expression]bool{}
	}
	g.mergeTarget[column] = true
}

// normalized is the case a name is COMPARED in, which is not always the case
// it is written in: PostgreSQL folds a bare name and keeps a quoted one, so
// `X.a` names the same table as `x` and `"X".a` does not.
func (g *generator) normalized(identifier *Expression) string {
	name, _ := identifier.Args["this"].(string)
	fold := g.tables.NormalizeUnquoted
	if identifier.Args["quoted"] == true {
		fold = g.tables.NormalizeQuoted
	}
	switch fold {
	case "lower":
		return strings.ToLower(name)
	case "upper":
		return strings.ToUpper(name)
	}
	return name
}

// writeFunctionRest writes everything after `CREATE ... FUNCTION `, which is
// the one CREATE whose properties are not all in one place: a return type goes
// after the parameter list in most dialects and INSIDE the body in DuckDB,
// and the rest go after the parameter list or -- in DuckDB -- nowhere at all.
func (g *generator) writeFunctionRest(e *Expression, out string) string {
	out += g.child(e, "this")

	var afterParams, afterAs []string
	properties, _ := e.Args["properties"].(*Expression)
	if properties != nil {
		items, _ := properties.Args["expressions"].([]*Expression)
		for _, item := range items {
			if item.Class == "TemporaryProperty" {
				continue // already written, in front of the kind
			}
			place := "schema"
			if item.Class == "ReturnsProperty" {
				place = g.tables.FunctionReturnsPlace[returnsShape(item)]
			} else if !g.tables.FunctionPropertiesWritten {
				place = ""
			}
			switch place {
			case "schema":
				afterParams = append(afterParams, g.node(item))
			case "alias":
				afterAs = append(afterAs, "TABLE")
			default:
				// The dialect writes this nowhere, so the function it makes
				// would promise less than the statement did.
				return g.fail(item.Class + ", which this dialect writes nowhere")
			}
		}
	}
	for _, part := range afterParams {
		out += " " + part
	}

	body, _ := e.Args["expression"].(*Expression)
	if body == nil {
		if len(afterAs) > 0 {
			return g.fail(e.Class + " whose return type has no body to sit in")
		}
		return out
	}
	// Databricks turns a table-valued function's body into a RETURN before
	// writing it, whatever it was written as, and then writes no AS in front
	// of one.
	// A macro's overloads each carry their own AS, so none is written in
	// front of them.
	if body.Class == "MacroOverloads" {
		return out + " " + g.node(body)
	}
	isReturn := body.Class == "Return"
	if !isReturn && g.tables.FunctionWrapsTableBody && g.returnsATable(properties) {
		return out + " " + g.tables.ReturnWord + " " + g.node(body)
	}
	if isReturn && !g.tables.FunctionReturnAs {
		return out + " " + g.node(body)
	}
	out += " AS"
	for _, part := range afterAs {
		out += " " + part
	}
	// The BEGIN of a statement body is recorded on the statement, as a
	// procedure's is; its END is the block's last statement.
	if begin, _ := e.Args["begin"].(bool); begin {
		out += " BEGIN"
	}
	return out + " " + g.node(body)
}

// returnsShape names which of the three shapes a RETURNS property holds, which
// is what decides where the dialect writes it.
func returnsShape(e *Expression) string {
	this, _ := e.Args["this"].(*Expression)
	switch {
	case this == nil:
		return "type"
	case this.Class == "Schema":
		return "schema"
	case this.Class == "Var":
		return "table"
	}
	return "type"
}

// returnsATable reports whether these properties say the function returns one.
func (g *generator) returnsATable(properties *Expression) bool {
	if properties == nil {
		return false
	}
	items, _ := properties.Args["expressions"].([]*Expression)
	for _, item := range items {
		if item.Class == "ReturnsProperty" {
			if isTable, _ := item.Args["is_table"].(bool); isTable {
				return true
			}
		}
	}
	return false
}

// The properties a function is described by. Each is a fixed phrase or a
// phrase with one operand, and the reference writes the operand of the two
// that have one WITHOUT quotes -- the string is the phrase, not a value.
func (g *generator) writeReturnsProperty(e *Expression) string {
	if null, _ := e.Args["null"].(bool); null {
		return "RETURNS NULL ON NULL INPUT"
	}
	out := "RETURNS "
	// T-SQL NAMES the table a function returns, and the name sits between the
	// word and the table it names.
	if named := g.child(e, "table"); named != "" {
		out += named + " "
	}
	return out + g.child(e, "this")
}

func (g *generator) writeLanguageProperty(e *Expression) string {
	return "LANGUAGE " + g.child(e, "this")
}

func (g *generator) writeStabilityProperty(e *Expression) string {
	this, _ := e.Args["this"].(*Expression)
	if this == nil {
		return g.fail(e.Class + " with no word")
	}
	word, _ := this.Args["this"].(string)
	// Trino has only DETERMINISTIC and its negation.
	if g.dialect == "trino" {
		if word == "IMMUTABLE" {
			return "DETERMINISTIC"
		}
		return "NOT DETERMINISTIC"
	}
	return word
}

func (g *generator) writeStrictProperty(*Expression) string { return "STRICT" }

// writeHeredoc writes a body the reference never read. The tag is not on the
// node, so every dialect writes the bare `$$`.
func (g *generator) writeHeredoc(e *Expression) string {
	body, _ := e.Args["this"].(string)
	tag, _ := e.Args["tag"].(string)
	return "$" + tag + "$" + body + "$" + tag + "$"
}

// writeSetConfigProperty writes the session setting a function runs under.
func (g *generator) writeSetConfigProperty(e *Expression) string {
	return g.child(e, "this")
}

// writeSet writes `SET a = 1`, the items it holds separated by commas.
func (g *generator) writeSet(e *Expression) string {
	if unset, _ := e.Args["unset"].(bool); unset {
		return g.fail(e.Class + " that unsets rather than sets")
	}
	return "SET " + g.list(e)
}

// writeBareSetItem writes a SET item that is not an assignment: MySQL's
// CHARACTER SET, NAMES, and TRANSACTION. The kind is the statement, and a
// column standing in for it would mean less than the input.
func (g *generator) writeBareSetItem(e *Expression) string {
	kind, _ := e.Args["kind"].(string)
	if kind == "" {
		return g.fail(e.Class + " that is not a setting")
	}
	out := kind
	if global, _ := e.Args["global_"].(bool); global {
		out = "GLOBAL " + out
	}
	if this := g.child(e, "this"); this != "" {
		out += " " + this
	}
	if items, _ := e.Args["expressions"].([]*Expression); len(items) > 0 {
		out += " " + g.joined(items)
	}
	if collate := g.child(e, "collate"); collate != "" {
		out += " COLLATE " + collate
	}
	return out
}

// mysqlPersistScope is MySQL's PERSIST and PERSIST_ONLY, scope words the
// shared table does not list. Any other dialect drops them, which would
// change which store the setting is written to.
func (g *generator) mysqlPersistScope(kind string) bool {
	return g.dialect == "mysql" && (kind == "PERSIST" || kind == "PERSIST_ONLY")
}

// writeSetItem writes one setting. The two sides are held as an equality and
// the dialect decides what goes between them -- T-SQL writes nothing at all.
func (g *generator) writeSetItem(e *Expression) string {
	item, _ := e.Args["this"].(*Expression)
	if item == nil || item.Class != "EQ" {
		return g.writeBareSetItem(e)
	}
	out := ""
	if kind, _ := e.Args["kind"].(string); kind != "" {
		// The scope word says WHICH setting is being changed -- a global one
		// or this session's. A dialect that has no such word writes none, and
		// the port refuses rather than changing the wrong scope.
		if !g.tables.SetItemKindWritten[kind] && !g.mysqlPersistScope(kind) {
			return g.fail(e.Class + " " + kind + ", a scope this dialect writes away")
		}
		out = kind + " "
	}
	// A VARIABLE takes an equals sign even where a SETTING does not: T-SQL
	// writes `SET XACT_ABORT ON` and `SET @count = 1`, which are two
	// statements wearing the same word.
	separator := g.tables.SetItemSeparator
	target, _ := item.Args["this"].(*Expression)
	if target != nil && target.Class == "Parameter" {
		separator = g.tables.SetItemVariableSeparator
	}
	if operator, _ := item.Args["operator"].(string); operator != "" {
		if target == nil || target.Class != "Parameter" {
			return g.fail(e.Class + " compound assignment " + operator + "= to a setting rather than a variable")
		}
		separator = " " + g.assignmentOperator(item, "=") + " "
	}
	return out + g.child(item, "this") + separator + g.child(item, "expression")
}

func (g *generator) writeCalledOnNullInputProperty(*Expression) string {
	return "CALLED ON NULL INPUT"
}

func (g *generator) writeSqlReadWriteProperty(e *Expression) string {
	phrase, _ := e.Args["this"].(string)
	return phrase
}

// writeUserDefinedFunction writes a function's name and its parameters.
func (g *generator) writeUserDefinedFunction(e *Expression) string {
	items, _ := e.Args["expressions"].([]*Expression)
	was := g.inColumnList
	g.inColumnList = true
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, g.node(item))
	}
	g.inColumnList = was
	// A function written WITHOUT parentheses keeps none: a macro whose
	// parameters moved onto its overloads is left naming itself and nothing
	// else, and writing `()` there would say it takes no arguments.
	if wrapped, _ := e.Args["wrapped"].(bool); !wrapped {
		if len(parts) == 0 {
			return g.child(e, "this")
		}
		return g.child(e, "this") + " " + strings.Join(parts, ", ")
	}
	return g.child(e, "this") + "(" + strings.Join(parts, ", ") + ")"
}

// writeInOutConstraint writes which way a parameter carries its value.
//
// PostgreSQL writes it in FRONT of the parameter; everywhere else it follows
// the type, and INOUT is two words there. Same node, two places.
func (g *generator) writeInOutConstraint(e *Expression) string {
	input, _ := e.Args["input_"].(bool)
	output, _ := e.Args["output"].(bool)
	variadic, _ := e.Args["variadic"].(bool)
	key := ""
	switch {
	case variadic:
		key = "variadic"
	case input && output:
		key = "inout"
	case output:
		key = "out"
	case input:
		key = "in"
	default:
		return g.fail(e.Class + " that says nothing")
	}
	// PostgreSQL spells both directions as one word; everyone else as two.
	return g.tables.ParameterModeWords[key]
}

// writeReturn writes what a function hands back. DuckDB writes no word at
// all, leaving the body where the word would have been.
func (g *generator) writeReturn(e *Expression) string {
	// A T-SQL RETURN that leaves without a value.
	if e.Args["this"] == nil {
		return g.tables.ReturnWord
	}
	if word := g.tables.ReturnWord; word != "" {
		return word + " " + g.child(e, "this")
	}
	return g.child(e, "this")
}

// readableAsABareName reports whether a name written without quotes would be
// read back as the same name. It is the tokenizer's own rule for what may
// continue a word, plus the symbols a dialect lets a name hold.
func readableAsABareName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if isIdentifierChar(r) || r == '$' || r == '#' || r == '@' {
			continue
		}
		return false
	}
	return true
}

// hasConstraint reports whether a column definition carries one of a KIND.
func hasConstraint(e *Expression, class string) bool {
	items, _ := e.Args["constraints"].([]*Expression)
	for _, item := range items {
		if item.Class == class {
			return true
		}
		if kind, _ := item.Args["kind"].(*Expression); kind != nil && kind.Class == class {
			return true
		}
	}
	return false
}

// kindOf is a column definition's declared type, or nil.
func kindOf(e *Expression) *Expression {
	kind, _ := e.Args["kind"].(*Expression)
	return kind
}

// writeIndex writes an index's name, the table it is on, and the columns --
// or, for Teradata's own trailing index naming a slice of the table it
// stands inside rather than ON one, its UNIQUE, PRIMARY and AMP flags and
// the word INDEX itself, which the table-carrying form leaves to whatever
// wrote the statement's own CREATE INDEX prefix.
//
// The name may be absent -- PostgreSQL lets the server choose one -- and
// Databricks puts the word TABLE between it and the table.
func (g *generator) writeIndex(e *Expression) string {
	out := ""
	if unique, _ := e.Args["unique"].(bool); unique {
		out += "UNIQUE "
	}
	if primary, _ := e.Args["primary"].(bool); primary {
		out += "PRIMARY "
	}
	if amp, _ := e.Args["amp"].(bool); amp {
		out += "AMP "
	}
	table := g.child(e, "table")
	if table == "" {
		out += "INDEX "
	}
	if name := g.child(e, "this"); name != "" {
		out += name + " "
	}
	if table != "" {
		out += g.tables.IndexOnWord + " " + table
	}
	params, _ := e.Args["params"].(*Expression)
	if params == nil {
		return g.fail(e.Class + " over no columns")
	}
	written := g.writeIndexParameters(params)
	// The columns follow the table with nothing between them -- `ON t(a)` --
	// and a method is a word of its own. Nothing at all -- a COLUMNSTORE
	// index covering the whole table names no columns -- leaves no space to
	// add either.
	if written != "" && !strings.HasPrefix(written, "(") && out != "" && !strings.HasSuffix(out, " ") {
		out += " "
	}
	return out + written
}

// writeIndexParameters writes everything that says HOW an index is built, in
// the order the reference writes them -- which is not the order it reads them
// in. The same parts describe an EXCLUDE constraint.
func (g *generator) writeIndexParameters(params *Expression) string {
	out := ""
	// The METHOD the index is built with, where one was named. No space in
	// front of it: what goes there is the caller's, because `ON t(a)` takes
	// none and `EXCLUDE (a)` takes one.
	if using, _ := params.Args["using"].(*Expression); using != nil {
		out += "USING " + g.node(using)
	}
	if columns, _ := params.Args["columns"].([]*Expression); len(columns) > 0 {
		parts := make([]string, 0, len(columns))
		for _, column := range columns {
			parts = append(parts, g.node(column))
		}
		out += "(" + strings.Join(parts, ", ") + ")"
	}
	// Columns carried alongside the index rather than indexed.
	if include, _ := params.Args["include"].([]*Expression); len(include) > 0 {
		names := make([]string, 0, len(include))
		for _, name := range include {
			names = append(names, g.node(name))
		}
		out += " INCLUDE (" + strings.Join(names, ", ") + ")"
	}
	// How it is stored. A bare false says the WITH was never written.
	if storage, _ := params.Args["with_storage"].([]*Expression); len(storage) > 0 {
		settings := make([]string, 0, len(storage))
		for _, setting := range storage {
			settings = append(settings, g.node(setting))
		}
		out += " WITH (" + strings.Join(settings, ", ") + ")"
	}
	if space, _ := params.Args["tablespace"].(*Expression); space != nil {
		out += " USING INDEX TABLESPACE " + g.node(space)
	}
	// A PARTIAL index covers only the rows a condition picks out.
	if where, _ := params.Args["where"].(*Expression); where != nil {
		out += " " + g.node(where)
	}
	if on, _ := params.Args["on"].(*Expression); on != nil {
		out += " ON " + g.node(on)
	}
	return out
}

// writeExcludeConstraint writes the rule that no two rows may both satisfy a
// set of comparisons. What follows the word is an index's own parameters.
func (g *generator) writeExcludeConstraint(e *Expression) string {
	params, _ := e.Args["this"].(*Expression)
	if params == nil {
		return g.fail(e.Class + " over nothing")
	}
	return "EXCLUDE " + g.writeIndexParameters(params)
}

// writeWithOperator writes an index member and the operator it is compared
// with: `col WITH &&`.
func (g *generator) writeWithOperator(e *Expression) string {
	return g.child(e, "this") + " WITH " + g.child(e, "op")
}

// writeOpclass writes a column and the operator class it is indexed with.
func (g *generator) writeOpclass(e *Expression) string {
	return g.child(e, "this") + " " + g.child(e, "expression")
}

// escapeControlCharacters turns the control characters a C-style escape can
// spell back into that escape. A literal backslash is left alone -- the
// reference does not double it here -- and so is a NUL, which has no spelling.
func escapeControlCharacters(body string) string {
	var out strings.Builder
	for _, r := range body {
		switch r {
		case '\a':
			out.WriteString(`\a`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '\v':
			out.WriteString(`\v`)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// writeTableHint writes the advice a table was given about how to read it.
func (g *generator) writeTableHint(e *Expression) string {
	return "WITH (" + g.list(e) + ")"
}

// writeTruncate writes the tables a TRUNCATE empties.
func (g *generator) writeTruncate(e *Expression) string {
	out := "TRUNCATE TABLE "
	if exists, _ := e.Args["exists"].(bool); exists {
		out += "IF EXISTS "
	}
	tables, _ := e.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(tables))
	for _, table := range tables {
		// ONLY says this table and not the ones that inherit from it, and the
		// table writes it itself.
		parts = append(parts, g.node(table))
	}
	out += strings.Join(parts, ", ")
	// Which slice of the table goes. Written before the rest, and never
	// dropped: a TRUNCATE that loses its partition empties the whole table.
	if partition, _ := e.Args["partition"].(*Expression); partition != nil {
		out += " " + g.node(partition)
	}
	if identity, _ := e.Args["identity"].(string); identity != "" {
		out += " " + identity + " IDENTITY"
	}
	if option, _ := e.Args["option"].(string); option != "" {
		out += " " + option
	}
	return out
}

// writeUse writes the database, schema or role a session moves to.
func (g *generator) writeUse(e *Expression) string {
	out := "USE "
	if kind := g.child(e, "kind"); kind != "" {
		out += kind + " "
	}
	return out + g.child(e, "this")
}

// writeTransaction writes BEGIN, COMMIT and ROLLBACK.
//
// T-SQL says TRANSACTION after the verb and DROPS the name that follows -- so
// a `ROLLBACK TO b` written there would roll back everything rather than to
// the savepoint, which is a different action and is refused instead.
func (g *generator) writeTransaction(e *Expression) string {
	// Presto spells its own BEGIN "START TRANSACTION" outright, never the
	// word the class name would otherwise suggest.
	modes := ""
	if items, _ := e.Args["modes"].([]string); len(items) > 0 {
		modes = " " + strings.Join(items, ", ")
	}
	if isPrestoFamily(g.dialect) && e.Class == "Transaction" {
		return "START TRANSACTION" + modes
	}
	verb := map[string]string{
		"Transaction": "BEGIN", "Commit": "COMMIT", "Rollback": "ROLLBACK",
	}[e.Class]
	if savepoint := g.child(e, "savepoint"); savepoint != "" {
		if !g.tables.TransactionSavepointWritten {
			return g.fail(e.Class + " to a savepoint, which this dialect writes away")
		}
		return verb + " TO " + savepoint
	}
	// Presto's word is START TRANSACTION, which only opens one.
	if word := g.tables.TransactionWord; word != "" && !isPrestoFamily(g.dialect) {
		verb += " " + word
	}
	if e.Class == "Transaction" {
		verb += modes
	}
	// Whether the commit waits for the log to reach disk. Dropping the words
	// says it does, which is the opposite of what was asked for.
	durability := ""
	if on, said := e.Args["durability"].(bool); said {
		durability = " WITH (DELAYED_DURABILITY = OFF)"
		if on {
			durability = " WITH (DELAYED_DURABILITY = ON)"
		}
	}
	// T-SQL's own MARK leaves a description of the transaction in the log,
	// found later by it -- and only stands where a name does too.
	mark := ""
	if m := g.child(e, "mark"); m != "" {
		mark = " WITH MARK " + m
	}
	if name := g.child(e, "this"); name != "" {
		if !g.tables.TransactionNameWritten {
			return g.fail(e.Class + " with a name, which this dialect writes away")
		}
		return verb + " " + name + durability + mark
	}
	if durability != "" {
		return verb + durability
	}
	// A COMMIT may say whether a new transaction starts where it ended. Both
	// spellings of that are templates the reference produced, so they are
	// looked up rather than written out here.
	if _, said := e.Args["chain"].(bool); said {
		return g.spell(e)
	}
	return verb
}

// writeGrant writes a permission handed over, and the REVOKE that takes it
// back.
func (g *generator) writeGrant(e *Expression) string {
	verb, joiner := "GRANT", "TO"
	if e.Class == "Revoke" {
		verb, joiner = "REVOKE", "FROM"
	}
	out := verb + " "
	grantOption, _ := e.Args["grant_option"].(bool)
	// On a REVOKE the option comes FIRST and takes away the right to pass the
	// privilege on; on a GRANT it comes last and hands that right over.
	if verb == "REVOKE" && grantOption {
		out += "GRANT OPTION FOR "
	}
	privileges, _ := e.Args["privileges"].([]*Expression)
	parts := make([]string, 0, len(privileges))
	for _, privilege := range privileges {
		parts = append(parts, g.node(privilege))
	}
	out += strings.Join(parts, ", ") + " ON "
	if kind, _ := e.Args["kind"].(string); kind != "" {
		out += kind + " "
	}
	out += g.child(e, "securable") + " " + joiner + " "

	principals, _ := e.Args["principals"].([]*Expression)
	parts = parts[:0]
	for _, principal := range principals {
		parts = append(parts, g.node(principal))
	}
	out += strings.Join(parts, ", ")
	if verb == "GRANT" && grantOption {
		out += " WITH GRANT OPTION"
	}
	if cascade, _ := e.Args["cascade"].(string); cascade != "" {
		out += " " + cascade
	}
	return out
}

// writeGrantPrivilege writes one right, and the columns it covers when the
// statement named them: `SELECT(a, b)` has no space before the list.
func (g *generator) writeGrantPrivilege(e *Expression) string {
	return g.appendParen(g.child(e, "this"), g.list(e))
}

// writeGrantPrincipal writes who the right is handed to, with the word that
// says what sort of principal it is when the statement said one.
func (g *generator) writeGrantPrincipal(e *Expression) string {
	out := ""
	if kind, _ := e.Args["kind"].(string); kind != "" {
		out = kind + " "
	}
	return out + g.child(e, "this")
}

// writeComment writes the note left on a table, a view or a column.
//
// MATERIALIZED is not a kind of its own: the reference keeps VIEW as the kind
// and the word as a flag beside it, so both have to be written.
func (g *generator) writeComment(e *Expression) string {
	kind, _ := e.Args["kind"].(string)
	if materialized, _ := e.Args["materialized"].(bool); materialized {
		kind = "MATERIALIZED " + kind
	}
	return "COMMENT ON " + kind + " " + g.child(e, "this") +
		" IS " + g.child(e, "expression")
}

// writePragma writes the engine setting a PRAGMA reads or changes.
func (g *generator) writePragma(e *Expression) string {
	return "PRAGMA " + g.child(e, "this")
}

// writeOnConflict writes what an INSERT does when a row is already there.
//
// The keys are written as ORDERED members, which is why one may carry a NULLS
// clause: the conflict is decided by an index, and this names which one.
func (g *generator) writeOnConflict(e *Expression) string {
	if dup, _ := e.Args["duplicate"].(bool); dup {
		// Only MySQL writes ON DUPLICATE KEY UPDATE, and without SET.
		if g.dialect != "mysql" {
			return g.fail(e.Class + " ON DUPLICATE KEY, which this dialect does not write")
		}
		action, _ := e.Args["action"].(*Expression)
		if action == nil {
			return g.fail(e.Class + " that says nothing to do")
		}
		name, _ := action.Args["this"].(string)
		out := "ON DUPLICATE KEY " + name
		if items, _ := e.Args["expressions"].([]*Expression); len(items) > 0 {
			out += " " + g.list(e)
		}
		if where := g.child(e, "where"); where != "" {
			out += " " + where
		}
		return out
	}
	out := "ON CONFLICT"
	if constraint := g.child(e, "constraint"); constraint != "" {
		out += " ON CONSTRAINT " + constraint
	}
	if keys, _ := e.Args["conflict_keys"].([]*Expression); len(keys) > 0 {
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, g.node(key))
		}
		out += "(" + strings.Join(parts, ", ") + ")"
	}
	if predicate := g.child(e, "index_predicate"); predicate != "" {
		out += " " + predicate
	}
	action, _ := e.Args["action"].(*Expression)
	if action == nil {
		return g.fail(e.Class + " that says nothing to do")
	}
	name, _ := action.Args["this"].(string)
	out += " " + name
	if items, _ := e.Args["expressions"].([]*Expression); len(items) > 0 {
		out += " SET " + g.list(e)
	}
	if where := g.child(e, "where"); where != "" {
		out += " " + where
	}
	return out
}

// writePartition writes which partition of a table is being written.
func (g *generator) writePartition(e *Expression) string {
	// Under MySQL's PARTITION BY RANGE/LIST the node only holds the bound it
	// carries, and writes as that bound alone.
	if g.dialect == "mysql" && e.Parent != nil &&
		(e.Parent.Class == "PartitionByRangeProperty" || e.Parent.Class == "PartitionByListProperty") {
		return g.list(e)
	}
	return strings.ReplaceAll(g.tables.PartitionSQL, "{members}", g.list(e))
}

// writeAlterSet writes what an `ALTER TABLE ... SET` sets.
//
// Only PostgreSQL writes the words that say WHAT is set; everywhere else the
// reference writes a bare `ALTER TABLE t SET`, which sets nothing at all, so
// the port refuses rather than writing that.
func (g *generator) writeAlterSet(e *Expression) string {
	// Redshift writes its table properties, location and file format as
	// clauses of their own.
	if g.dialect == "redshift" {
		out := "SET"
		if settings, _ := e.Args["expressions"].([]*Expression); len(settings) > 0 {
			out += " TABLE PROPERTIES (" + g.list(e) + ")"
		}
		if location := g.child(e, "location"); location != "" {
			out += " LOCATION " + location
		}
		if formats, _ := e.Args["file_format"].([]*Expression); len(formats) > 0 {
			parts := make([]string, 0, len(formats))
			for _, f := range formats {
				parts = append(parts, g.node(f))
			}
			out += " FILE FORMAT " + strings.Join(parts, " ")
		}
		if out == "SET" {
			return g.fail(e.Class + " that sets nothing")
		}
		return out
	}
	if g.child(e, "location") != "" || e.Args["file_format"] != nil {
		return g.fail(e.Class + " with a location or file format, which this dialect writes away")
	}
	if settings, _ := e.Args["expressions"].([]*Expression); len(settings) > 0 {
		list := g.list(e)
		if g.tables.AlterSetWrapsOptions {
			return "SET (" + list + ")"
		}
		return "SET " + list
	}
	for _, key := range []string{"option", "tablespace", "access_method"} {
		value := g.child(e, key)
		if value == "" {
			continue
		}
		if !g.tables.AlterSetOptionWritten {
			return g.fail(e.Class + ", which this dialect writes away")
		}
		switch key {
		case "tablespace":
			return "SET TABLESPACE " + value
		case "access_method":
			return "SET ACCESS METHOD " + value
		}
		return "SET " + value
	}
	return g.fail(e.Class + " that sets nothing")
}

// writeWithDataProperty writes whether a table made from a query is FILLED
// from it or only shaped by it.
func (g *generator) writeWithDataProperty(e *Expression) string {
	if !g.tables.WithDataWritten {
		// The words say whether the table has rows in it. A dialect that
		// writes them nowhere would make a copy where an empty table was
		// asked for, or the other way round.
		return g.fail(e.Class + ", which this dialect writes nowhere")
	}
	out := "WITH "
	if no, _ := e.Args["no"].(bool); no {
		out += "NO "
	}
	out += "DATA"
	if statistics, ok := e.Args["statistics"].(bool); ok {
		if statistics {
			return out + " AND STATISTICS"
		}
		return out + " AND NO STATISTICS"
	}
	return out
}

// writeColumnPosition writes where a newly added column goes among the ones
// already there.
func (g *generator) writeColumnPosition(e *Expression) string {
	where, _ := e.Args["position"].(string)
	if this := g.child(e, "this"); this != "" {
		return where + " " + this
	}
	return where
}

// standsWhereATableGoes reports whether a VALUES is being used as a TABLE
// rather than as the body of an INSERT.
//
// The reference asks the same question the same way -- by looking for a FROM
// or a JOIN above it -- because nothing on the node itself says which it is.
// A DELETE's USING counts too: it holds relations.
func standsWhereATableGoes(e *Expression) bool {
	for at := e.Parent; at != nil; at = at.Parent {
		switch at.Class {
		case "From", "Join", "Delete", "Table":
			return true
		case "Insert", "Select", "Union", "Except", "Intersect":
			return false
		}
	}
	return false
}

// writeAttach writes `ATTACH [IF NOT EXISTS] <this> [(options)]`.
//
// The word DATABASE never comes back: it is optional on the way in and the
// reference drops it, so `ATTACH DATABASE 'f'` and `ATTACH 'f'` are the same
// statement written the one way.
func (g *generator) writeAttach(e *Expression) string {
	out := "ATTACH"
	if exists, _ := e.Args["exists"].(bool); exists {
		out += " IF NOT EXISTS"
	}
	out += " " + g.child(e, "this")
	if options, _ := e.Args["expressions"].([]*Expression); len(options) > 0 {
		out += " (" + g.list(e) + ")"
	}
	return out
}

// writeDetach writes `DETACH [DATABASE IF EXISTS] <this>`.
//
// DuckDB requires the word DATABASE where IF EXISTS is written and accepts it
// nowhere else that matters, so the reference puts it in exactly there. The
// word is not in the tree: `DETACH DATABASE db` and `DETACH db` both come
// back as `DETACH db`, and `DETACH IF EXISTS f` gains the word it was
// written without.
func (g *generator) writeDetach(e *Expression) string {
	out := "DETACH"
	if exists, _ := e.Args["exists"].(bool); exists {
		out += " DATABASE IF EXISTS"
	}
	return out + " " + g.child(e, "this")
}

// writeAttachOption writes one setting of an ATTACH: a name, and a value
// separated from it by nothing but a space.
func (g *generator) writeAttachOption(e *Expression) string {
	out := g.child(e, "this")
	if value := g.child(e, "expression"); value != "" {
		out += " " + value
	}
	return out
}

// writeInstall writes `[FORCE] INSTALL <this> [FROM <source>]`.
//
// Only DuckDB has the statement; every other dialect's generator refuses it
// rather than writing something that dialect cannot run. The port reaches
// that case only when a tree parsed as DuckDB is written back as something
// else, because nowhere else is INSTALL a keyword to begin with.
func (g *generator) writeInstall(e *Expression) string {
	if g.dialect != "duckdb" {
		return g.fail("INSTALL, which this dialect has no spelling for")
	}
	out := "INSTALL "
	if force, _ := e.Args["force"].(bool); force {
		out = "FORCE " + out
	}
	out += g.child(e, "this")
	if from := g.child(e, "from_"); from != "" {
		out += " FROM " + from
	}
	return out
}

// writeCommand writes back a statement the tokenizer took verbatim: the
// keyword, and the text after it exactly as it was written.
func (g *generator) writeCommand(e *Expression) string {
	this, _ := e.Args["this"].(string)
	payload := ""
	switch v := e.Args["expression"].(type) {
	case string:
		payload = v
	case *Expression:
		payload, _ = v.Args["this"].(string)
	}
	if payload = strings.TrimSpace(payload); payload == "" {
		return this
	}
	return this + " " + payload
}

// writeCache writes `CACHE [LAZY] TABLE <table> [OPTIONS(k = v)] [AS <query>]`.
// The word TABLE is always written, whether or not it was read.
func (g *generator) writeCache(e *Expression) string {
	out := "CACHE"
	if lazy, _ := e.Args["lazy"].(bool); lazy {
		out += " LAZY"
	}
	out += " TABLE " + g.child(e, "this")
	if options, _ := e.Args["options"].([]*Expression); len(options) == 2 {
		out += " OPTIONS(" + g.node(options[0]) + " = " + g.node(options[1]) + ")"
	}
	if body := g.child(e, "expression"); body != "" {
		out += " AS " + body
	}
	return out
}

// writeUncache writes `UNCACHE TABLE [IF EXISTS] <table>`.
func (g *generator) writeUncache(e *Expression) string {
	out := "UNCACHE TABLE"
	if exists, _ := e.Args["exists"].(bool); exists {
		out += " IF EXISTS"
	}
	return out + " " + g.child(e, "this")
}

// writeDescribe writes `DESCRIBE [<style>] <subject> [AS JSON]`.
func (g *generator) writeDescribe(e *Expression) string {
	out := "DESCRIBE"
	if style, _ := e.Args["style"].(string); style != "" {
		out += " " + style
	}
	out += " " + g.child(e, "this")
	if asJSON, _ := e.Args["as_json"].(bool); asJSON {
		out += " AS JSON"
	}
	return out
}

// writeAnalyze writes `ANALYZE {options} {kind} {tables} {partition}
// {statistics}`, in that order whatever order they were read in.
func (g *generator) writeAnalyze(e *Expression) string {
	out := "ANALYZE"
	if options, _ := e.Args["options"].([]string); len(options) > 0 {
		out += " " + strings.Join(options, " ")
	}
	if kind, _ := e.Args["kind"].(string); kind != "" {
		out += " " + kind
	}
	if tables, _ := e.Args["tables"].([]*Expression); len(tables) > 0 {
		parts := make([]string, 0, len(tables))
		for _, table := range tables {
			parts = append(parts, g.node(table))
		}
		out += " " + strings.Join(parts, ", ")
	}
	if partition := g.child(e, "partition"); partition != "" {
		out += " " + partition
	}
	if statistics := g.child(e, "expression"); statistics != "" {
		out += " " + statistics
	}
	if properties := g.child(e, "properties"); properties != "" {
		out += " " + properties
	}
	return out
}

// writeAnalyzeStatistics writes `COMPUTE [DELTA] STATISTICS [what] [columns]`.
func (g *generator) writeAnalyzeStatistics(e *Expression) string {
	out, _ := e.Args["kind"].(string)
	if option, _ := e.Args["option"].(string); option != "" {
		out += " " + option
	}
	out += " STATISTICS"
	if what, _ := e.Args["this"].(string); what != "" {
		out += " " + what
	}
	if columns, _ := e.Args["expressions"].([]*Expression); len(columns) > 0 {
		out += " " + g.list(e)
	}
	return out
}

// isPlainNumber reports whether a node is a number WRITTEN as one: a numeric
// literal and nothing else. A negated literal counts as a number to the
// reference and does not here, because the two differ in whether the result
// can be read again.
func isPlainNumber(e *Expression) bool {
	if e == nil || e.Class != "Literal" {
		return false
	}
	str, _ := e.Args["is_string"].(bool)
	return !str
}

// withoutFoldedOrder is the call as it was before the ordering was folded
// into its first argument: the same node, with that argument put back.
func (g *generator) withoutFoldedOrder(e, order *Expression) *Expression {
	unfolded := New(e.Class)
	for _, key := range e.Keys {
		unfolded.Set(key, e.Args[key])
	}
	unfolded.Set("this", order.Args["this"])
	return unfolded
}

// writeLoadData writes `LOAD DATA [LOCAL] INPATH '<file>' [OVERWRITE] INTO
// TABLE <table> [PARTITION(...)] [INPUTFORMAT '<f>'] [SERDE '<s>']`.
//
// OVERWRITE goes between the path and the table, which is where it is
// written and not where it is read: the reference matches it before INTO and
// puts it back after the path.
func (g *generator) writeLoadData(e *Expression) string {
	out := "LOAD DATA"
	if local, _ := e.Args["local"].(bool); local {
		out += " LOCAL"
	}
	out += " INPATH " + g.child(e, "inpath")
	if overwrite, _ := e.Args["overwrite"].(bool); overwrite {
		out += " OVERWRITE"
	}
	out += " INTO TABLE " + g.child(e, "this")
	if partition := g.child(e, "partition"); partition != "" {
		out += " " + partition
	}
	if format := g.child(e, "input_format"); format != "" {
		out += " INPUTFORMAT " + format
	}
	if serde := g.child(e, "serde"); serde != "" {
		out += " SERDE " + serde
	}
	return out
}

// writeKwarg writes a named argument: `years => 1`.
func (g *generator) writeKwarg(e *Expression) string {
	return g.child(e, "this") + " => " + g.child(e, "expression")
}

// writeOpenJSONColumnDef writes one column of an OPENJSON WITH list.
//
// The template probe rejects a shape that begins with one argument and
// continues with another -- that is what an infix operator looks like, and a
// template substitutes text without knowing any precedence. This is not one:
// the pieces are simply written in order, and the ones that are missing take
// their separator with them.
func (g *generator) writeOpenJSONColumnDef(e *Expression) string {
	out := g.child(e, "this") + " " + g.child(e, "kind")
	if path := g.child(e, "path"); path != "" {
		out += " " + path
	}
	if e.Args["as_json"] == true {
		out += " AS JSON"
	}
	return out
}

// writeTsOrDsToDate writes the date coercion Databricks reads into YEAR, MONTH
// and the other date parts.
//
// `YEAR(y)` is a Year over a TsOrDsToDate there, and it is written back as
// `YEAR(y)`: the wrapper is spelled only where its parent is not one of the
// classes that imply it. That is a rule about the PARENT, so the template
// probe -- which renders a node on its own -- cannot see it, and the port
// wrote `YEAR(TO_DATE(y))`.
//
// A format the dialect does not spell itself becomes STR_TO_TIME.
// dateFromFormat writes TS_OR_DS_TO_DATE when it carries a format. The two
// default patterns are not a format: the reference drops them and casts.
// Anything else, where the dialect has no call of its own, is
// CAST(STR_TO_TIME(value, format) AS DATE). A dialect that has a call
// still writes that call.
func (g *generator) dateFromFormat(e *Expression) string {
	format, _ := e.Args["format"].(*Expression)
	if format == nil {
		return ""
	}
	if _, hasCall := g.tables.FunctionSQL[e.Class]; hasCall {
		return g.spell(e)
	}
	if cast := strToTimeCast(e); cast != nil {
		return g.node(cast)
	}
	return ""
}

// strToTimeCast is the tree CAST(STR_TO_TIME(value, format) AS DATE). A
// default format is not one: the reference drops it and casts the value.
func strToTimeCast(e *Expression) *Expression {
	format, _ := e.Args["format"].(*Expression)
	this, _ := e.Args["this"].(*Expression)
	if format == nil || this == nil || defaultDateFormat(format) {
		return nil
	}
	parsed := New("StrToTime", Arg{"this", this}, Arg{"format", format})
	if safe, _ := e.Args["safe"].(bool); safe {
		parsed.Set("safe", true)
	}
	return New("Cast", Arg{"this", parsed},
		Arg{"to", New("DataType", Arg{"this", DataTypeKind("DATE")})})
}

func defaultDateFormat(format *Expression) bool {
	text, _ := format.Args["this"].(string)
	return text == "%Y-%m-%d" || text == "%Y-%m-%d %H:%M:%S"
}

func (g *generator) writeTsOrDsToDate(e *Expression) string {
	if written := g.dateFromFormat(e); written != "" {
		return written
	}
	if e.Parent != nil {
		if _, implied := g.tables.TsOrDsParents[e.Parent.Class]; implied {
			return g.child(e, "this")
		}
	}
	// Elsewhere the node has no spelling of its own: it becomes the CAST it
	// stands for, and nothing at all where what it wraps is a date already.
	// Only Databricks writes a call, and its own spelling says so.
	if _, hasCall := g.tables.FunctionSQL[e.Class]; hasCall {
		return g.spell(e)
	}
	this, _ := e.Args["this"].(*Expression)
	if this == nil {
		return g.fail(e.Class + " over nothing")
	}
	if this.Class == "TsOrDsToDate" || castsToDate(this) {
		return g.node(this)
	}
	word := "Cast"
	if safe, _ := e.Args["safe"].(bool); safe {
		word = "TryCast"
	}
	return g.node(New(word, Arg{"this", this},
		Arg{"to", New("DataType", Arg{"this", DataTypeKind("DATE")})}))
}

// writeTimeToStr writes DATE_FORMAT and friends. MySQL's own generator
// strips a bare TsOrDsToTimestamp wrapper off `this` first -- the same
// `remove_ts_or_ds_to_date` DATE_ADD/DATE_SUB use, scaffolding the PARSER
// added purely to give the argument a temporal type, not a conversion the
// statement asked for.
var isoFractional = regexp.MustCompile(
	`^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}\.(\d{1,6})(Z|[+-]\d{2}(:?\d{2})?)?$`)

// subsecondPrecision is the reference's subsecond_precision: 0, 3 or 6.
func subsecondPrecision(literal string) int {
	m := isoFractional.FindStringSubmatch(literal)
	if m == nil {
		return 0
	}
	digits := strings.TrimRight(m[1]+strings.Repeat("0", 6-len(m[1])), "0")
	switch {
	case len(digits) > 3:
		return 6
	case len(digits) > 0:
		return 3
	}
	return 0
}

// writeEncodeDecode: Presto still writes TO_UTF8 / FROM_UTF8 when the
// charset is not utf-8. The reference warns and writes the call anyway;
// the utf-8 forms already match a template, so they stay on that path.
func (g *generator) writeEncodeDecode(e *Expression) string {
	if g.dialect != "presto" || isUTF8Charset(e) {
		return g.spell(e)
	}
	name := "TO_UTF8"
	if e.Class == "Decode" {
		name = "FROM_UTF8"
	}
	this := g.child(e, "this")
	if this == "" {
		return g.fail(e.Class + " without a value")
	}
	if e.Class == "Decode" {
		if replace := g.child(e, "replace"); replace != "" {
			return name + "(" + this + ", " + replace + ")"
		}
	}
	return name + "(" + this + ")"
}

func isUTF8Charset(e *Expression) bool {
	lit, _ := e.Args["charset"].(*Expression)
	if lit == nil || lit.Class != "Literal" {
		return false
	}
	text, _ := lit.Args["this"].(string)
	switch strings.ToLower(text) {
	case "utf-8", "utf8":
		return true
	default:
		return false
	}
}

// writeDateDiff: MySQL's DateDiff with a unit is TO_DAYS and the
// other forms the reference writes as DATEDIFF of the two dates. The unit
// is not an argument there, and a TsOrDs wrapper is parser scaffolding.
func (g *generator) writeDateDiff(e *Expression) string {
	if g.dialect != "mysql" || e.Args["unit"] == nil {
		return g.spell(e)
	}
	this, _ := e.Args["this"].(*Expression)
	expression, _ := e.Args["expression"].(*Expression)
	if this == nil || expression == nil {
		return g.fail(e.Class + " without both dates")
	}
	return "DATEDIFF(" + g.node(stripMySQLTsOrDsWrap(this)) + ", " + g.node(stripMySQLTsOrDsWrap(expression)) + ")"
}

// timeStrWithZone writes MySQL's TIME_STR_TO_TIME when a zone was given.
// Precision is not kept then, and the zone itself is not a cast argument:
// the reference writes TIMESTAMP of the original text.
func (g *generator) timeStrWithZone(e *Expression) string {
	dt := New("DataType", Arg{"this", DataTypeKind("TIMESTAMPTZ")})
	return g.node(New("Cast", Arg{"this", e.Args["this"]}, Arg{"to", dt}))
}

// writeTimeStrToTime: MySQL keeps the fractional-second precision of a
// literal when no zone was given (timestrtotime_sql, include_precision).
func (g *generator) writeTimeStrToTime(e *Expression) string {
	if g.dialect == "mysql" && e.Args["zone"] != nil {
		return g.timeStrWithZone(e)
	}
	if g.dialect == "mysql" && e.Args["zone"] == nil {
		if lit, _ := e.Args["this"].(*Expression); lit != nil && lit.Class == "Literal" {
			text, _ := lit.Args["this"].(string)
			if precision := subsecondPrecision(text); precision > 0 {
				dt := New("DataType", Arg{"this", DataTypeKind("TIMESTAMP")},
					Arg{"expressions", []*Expression{New("DataTypeParam",
						Arg{"this", New("Literal", Arg{"this", strconv.Itoa(precision)}, Arg{"is_string", false})})}})
				return g.node(New("Cast", Arg{"this", lit}, Arg{"to", dt}))
			}
		}
	}
	return g.spell(e)
}

func (g *generator) writeTimeToStr(e *Expression) string {
	if g.dialect == "mysql" {
		this, _ := e.Args["this"].(*Expression)
		if stripped := stripMySQLTsOrDsWrap(this); stripped != this {
			e = e.shallowCopy()
			e.Set("this", stripped)
		}
	}
	return g.spell(e)
}

// writeDeclareItem writes one declared variable: the names, the type, and the
// value it starts at.
//
// The template probe rejects a shape that begins with one argument and
// continues with another -- that is what an infix operator looks like -- and
// this is three arguments in a row. A TABLE type is a Schema, and the word
// TABLE is written here rather than carried on the node.
func (g *generator) writeDeclareItem(e *Expression) string {
	names, _ := e.Args["this"].([]*Expression)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, g.node(n))
	}
	out := strings.Join(parts, ", ")
	if kind, _ := e.Args["kind"].(*Expression); kind != nil {
		if kind.Class == "Schema" {
			out += " TABLE " + g.node(kind)
		} else {
			out += " " + g.node(kind)
		}
	}
	if value, _ := e.Args["default"].(*Expression); value != nil {
		out += " " + g.tables.DeclareAssignment + " " + g.node(value)
	}
	return out
}

// writeCredentials writes how a COPY authenticates: STORAGE_INTEGRATION,
// CREDENTIALS, ENCRYPTION, IAM_ROLE and REGION, each written only where the
// statement named it, in that fixed order -- the reference builds the node
// whether or not any were written, and an empty one renders empty.
func (g *generator) writeCredentials(e *Expression) string {
	credentialsVal, _ := e.Args["credentials"].(*Expression)
	credentials := ""
	if credentialsVal != nil {
		if credentialsVal.Class == "Literal" {
			// Redshift: CREDENTIALS <string>.
			if s := g.node(credentialsVal); s != "" {
				credentials = "CREDENTIALS " + s
			}
		} else {
			// Snowflake: CREDENTIALS = (...).
			return g.fail(e.Class + " CREDENTIALS = (...) options list")
		}
	}
	storage := ""
	if s, _ := e.Args["storage"].(*Expression); s != nil {
		if rendered := g.node(s); rendered != "" {
			storage = "STORAGE_INTEGRATION = " + rendered
		}
	}
	if enc, _ := e.Args["encryption"].([]*Expression); len(enc) > 0 {
		return g.fail(e.Class + " ENCRYPTION this port does not read")
	}
	iamRole := ""
	if role, _ := e.Args["iam_role"].(*Expression); role != nil {
		if s := g.node(role); s != "" {
			iamRole = "IAM_ROLE " + s
		}
	}
	region := ""
	if r, _ := e.Args["region"].(*Expression); r != nil {
		if s := g.node(r); s != "" {
			region = " REGION " + s
		}
	}
	return credentials + storage + iamRole + region
}

// writeCopyParameter writes one of a COPY's settings. Whether an `=` stands
// between the name and the value is the dialect's, not the statement's: the
// same tree is written both ways.
func (g *generator) writeCopyParameter(e *Expression) string {
	name := g.child(e, "this")
	// A LIST of settings -- FORMAT_OPTIONS, COPY_OPTIONS, CREDENTIAL -- is
	// parenthesised rather than a single value. The parser interleaves an
	// EMPTY SequenceProperties between every pair, an artifact of how the
	// reference's own property reader eats the comma between them; it
	// writes as "" and drops out of the join exactly where it was inserted,
	// so what survives is the settings themselves, comma-separated.
	if items, ok := e.Args["expressions"].([]*Expression); ok && len(items) > 0 {
		upper := strings.ToUpper(name)
		sep := ", "
		if upper == "FILE_FORMAT" {
			sep = " "
		}
		op := " = "
		if upper == "COPY_OPTIONS" || upper == "FORMAT_OPTIONS" {
			op = " "
		}
		var parts []string
		for _, item := range items {
			if s := g.node(item); s != "" {
				parts = append(parts, s)
			}
		}
		return name + op + "(" + strings.Join(parts, sep) + ")"
	}
	value := g.child(e, "expression")
	if value == "" {
		return name
	}
	if g.tables.CopyParamsNeedEQ {
		return name + " = " + value
	}
	return name + " " + value
}

// writeSequenceProperties writes what a CREATE SEQUENCE says about the numbers
// it hands out. Every piece is optional, and each brings its own words: the
// template probe fills them all and so never sees the shapes that matter.
func (g *generator) writeSequenceProperties(e *Expression) string {
	out := ""
	if dtype := g.child(e, "dtype"); dtype != "" {
		out += " AS " + dtype
	}
	for _, part := range []struct{ key, word string }{
		{"start", "START WITH"}, {"increment", "INCREMENT BY"},
		{"minvalue", "MINVALUE"}, {"maxvalue", "MAXVALUE"},
		{"owned", "OWNED BY"},
	} {
		if value := g.child(e, part.key); value != "" {
			out += " " + part.word + " " + value
		}
	}
	switch cache := e.Args["cache"].(type) {
	case bool:
		if cache {
			out += " CACHE"
		}
	case *Expression:
		if cache != nil {
			out += " CACHE " + g.node(cache)
		}
	}
	options, _ := e.Args["options"].([]*Expression)
	for _, option := range options {
		out += " " + g.node(option)
	}
	return strings.TrimPrefix(out, " ")
}

// writeLikeProperty writes `LIKE other`, which copies a table's shape.
//
// Whether it brings its own parentheses depends on its PARENT: PostgreSQL
// writes `(LIKE t)` where the property stands on its own and a bare `LIKE t`
// inside a column list, where the list supplies them. The template probe
// renders a node alone and so recorded only the first.
func (g *generator) writeLikeProperty(e *Expression) string {
	if !g.tables.SupportsCreateLike {
		return g.fail(e.Class + ", which this dialect writes as a query instead")
	}
	out := "LIKE " + g.child(e, "this")
	options, _ := e.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(options))
	for _, option := range options {
		word, _ := option.Args["this"].(string)
		parts = append(parts, word+" "+g.child(option, "value"))
	}
	if len(parts) > 0 {
		out += " " + strings.Join(parts, " ")
	}
	if g.tables.LikeInsideSchema && (e.Parent == nil || e.Parent.Class != "Schema") {
		out = "(" + out + ")"
	}
	return out
}

// lexesBackAsOneName reports whether writing this name bare gives it back.
//
// The character test above is not enough, and the failure is not local: where
// a dialect writes a parameter with a `$`, a `$` INSIDE a bare name pairs with
// that one and changes how everything between them lexes. `$0 AS A$` comes
// back as a parameter, a VAR called AS and a VAR called `A$` -- three tokens
// where there were four, and no alias among them. The reference does the same
// thing with its own output and is saved only by the comment it carries.
//
// So a bare name holding a dollar is refused once a dollar has already been
// written. `SELECT 1 AS a$b` on its own is fine and stays fine; it is the
// PAIR that is unreadable. Found by the generator fuzzer.
func (g *generator) lexesBackAsOneName(name string) bool {
	tk, err := NewTokenizer(g.dialect)
	if err != nil {
		return true
	}
	toks, err := tk.Tokenize(name)
	if err != nil || len(toks) != 1 || !strings.EqualFold(toks[0].Text, name) {
		return false
	}
	return !g.wroteDollar || !strings.Contains(name, "$")
}

// writeNextValueFor writes the sequence's next number, and the ordering it is
// handed out in. The probe recorded a template for the ordering from a column
// placeholder, which is not the shape an Order takes.
func (g *generator) writeNextValueFor(e *Expression) string {
	out := "NEXT VALUE FOR " + g.child(e, "this")
	if order, _ := e.Args["order"].(*Expression); order != nil {
		out += " OVER (" + g.node(order) + ")"
	}
	return out
}

// writeCopy writes rows moving between a table and a file.
//
// Three things about it are the dialect's rather than the statement's: whether
// the word INTO is written, whether the settings are wrapped in `WITH (...)`,
// and what separates them. The template probe fills every slot and so records
// one shape for all of it -- and joined Databricks' settings with commas,
// where that dialect writes spaces.
func (g *generator) writeCopy(e *Expression) string {
	out := "COPY"
	if g.tables.CopyIntoWritten {
		out += " INTO"
	}
	out += " " + g.child(e, "this")

	files, _ := e.Args["files"].([]*Expression)
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, g.node(f))
	}
	if len(names) > 0 {
		if e.Args["kind"] == true {
			out += " FROM "
		} else {
			out += " TO "
		}
		out += strings.Join(names, ", ")
	}
	if credentials := g.child(e, "credentials"); credentials != "" {
		out += " " + credentials
	}

	params, _ := e.Args["params"].([]*Expression)
	if len(params) == 0 {
		return out
	}
	sep := " "
	if g.tables.CopyParamsAreCSV {
		sep = ", "
	}
	written := make([]string, 0, len(params))
	for _, param := range params {
		written = append(written, g.node(param))
	}
	joined := strings.Join(written, sep)
	if g.tables.CopyParamsWrapped {
		return out + " WITH (" + joined + ")"
	}
	return out + " " + joined
}

// writePartitionedOfProperty writes `PARTITION OF <parent> <bound>`.
func (g *generator) writePartitionedOfProperty(e *Expression) string {
	out := "PARTITION OF " + g.child(e, "this")
	// A DEFAULT partition carries the bare word; every other spelling is a
	// bound spec, and only those take the FOR VALUES in front.
	bound, _ := e.Args["expression"].(*Expression)
	if bound != nil && bound.Class == "PartitionBoundSpec" {
		return out + " FOR VALUES " + g.node(bound)
	}
	return out + " DEFAULT"
}

// writePartitionBoundSpec writes which rows a partition holds. Which of the
// node's arguments are set says which of the three spellings was written.
func (g *generator) writePartitionBoundSpec(e *Expression) string {
	if values, ok := e.Args["this"].([]*Expression); ok {
		return "IN (" + g.joined(values) + ")"
	}
	if modulus := g.child(e, "this"); modulus != "" {
		return "WITH (MODULUS " + modulus + ", REMAINDER " + g.child(e, "expression") + ")"
	}
	from, _ := e.Args["from_expressions"].([]*Expression)
	to, _ := e.Args["to_expressions"].([]*Expression)
	return "FROM (" + g.joined(from) + ") TO (" + g.joined(to) + ")"
}

// joined writes a list of nodes separated by commas -- the shape a clause
// takes when its members are held under a key of their own rather than under
// the `expressions` that list() reads.
func (g *generator) joined(items []*Expression) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, g.node(item))
	}
	return strings.Join(parts, ", ")
}

// writeMacroOverloads writes a macro's several bodies, one after another. They
// carry their own AS, which is why the CREATE writes none in front of them.
func (g *generator) writeMacroOverloads(e *Expression) string {
	return g.list(e)
}

// writeMacroOverload writes one of them: `(a, b) AS a + b`.
func (g *generator) writeMacroOverload(e *Expression) string {
	params, _ := e.Args["expressions"].([]*Expression)
	out := "(" + g.joined(params) + ") AS "
	if isTable, _ := e.Args["is_table"].(bool); isTable {
		out += "TABLE "
	}
	return out + g.child(e, "this")
}

// writeTriggerProperties writes everything a trigger says about itself: when
// it fires, on what, over which rows, and what it runs.
func (g *generator) writeTriggerProperties(e *Expression) string {
	// DuckDB has no place to say what a trigger is. The reference omits the
	// properties and writes only the name.
	if g.tables.PropertyLocation["TriggerProperties"] == "UNSUPPORTED" {
		return ""
	}
	events, _ := e.Args["events"].([]*Expression)
	names := make([]string, 0, len(events))
	for _, event := range events {
		names = append(names, g.node(event))
	}
	timing, _ := e.Args["timing"].(string)
	parts := []string{strings.TrimSpace(timing + " " + strings.Join(names, " OR "))}
	parts = append(parts, "ON", g.child(e, "table"))
	if referenced := g.child(e, "referenced_table"); referenced != "" {
		parts = append(parts, "FROM", referenced)
	}
	// A CONSTRAINT TRIGGER may say WHEN its own check happens -- DEFERRABLE
	// (or NOT DEFERRABLE) alone, or with INITIALLY IMMEDIATE or DEFERRED
	// naming which it starts as.
	if deferrable, _ := e.Args["deferrable"].(string); deferrable != "" {
		parts = append(parts, deferrable)
	}
	if initially, _ := e.Args["initially"].(string); initially != "" {
		parts = append(parts, "INITIALLY "+initially)
	}
	if referencing := g.child(e, "referencing"); referencing != "" {
		parts = append(parts, referencing)
	}
	if forEach, _ := e.Args["for_each"].(string); forEach != "" {
		parts = append(parts, "FOR EACH "+forEach)
	}
	if when, _ := e.Args["when"].(*Expression); when != nil {
		parts = append(parts, "WHEN ("+g.node(when)+")")
	}
	return strings.Join(append(parts, g.child(e, "execute")), " ")
}

// writeTriggerEvent writes one of the things that make a trigger fire, and the
// columns an UPDATE watches where it names any.
func (g *generator) writeTriggerEvent(e *Expression) string {
	this, _ := e.Args["this"].(string)
	columns, _ := e.Args["columns"].([]*Expression)
	if len(columns) == 0 {
		return this
	}
	return this + " OF " + g.joined(columns)
}

// writeTriggerExecute writes what the trigger runs. The word is always
// FUNCTION: `EXECUTE PROCEDURE f()` names the same thing and the reference
// writes only the one spelling.
func (g *generator) writeTriggerExecute(e *Expression) string {
	return "EXECUTE FUNCTION " + g.child(e, "this")
}

// writeOutputParameter writes a T-SQL EXEC argument that receives a value
// back from the procedure: the variable, marked OUTPUT.
func (g *generator) writeOutputParameter(e *Expression) string {
	return g.child(e, "this") + " OUTPUT"
}

// writeExecute writes a procedure call that passes no arguments, which the
// probed templates never saw: the reference T-SQL generator's execute_sql,
// `EXECUTE [@status = ]proc`. A call with arguments is spelled as probed.
func (g *generator) writeExecute(e *Expression) string {
	if args, _ := e.Args["expressions"].([]*Expression); len(args) > 0 || !g.tables.ExecuteBuildsExecute {
		return g.spell(e)
	}
	out := "EXECUTE "
	if status := g.child(e, "return_status"); status != "" {
		out += status + " = "
	}
	return out + g.child(e, "this")
}

// writeWithinGroup writes the ordering an ordered-set aggregate is computed
// over -- `PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY x)`.
//
// Almost everywhere it stands outside the call in a clause of its own. DuckDB
// folds it INTO the call instead, and for a percentile also moves the order
// key into the first argument, sliding the fraction right: the same tree
// becomes `QUANTILE_CONT(x, 0.5 ORDER BY x)`. Databricks turns the pair into
// PERCENTILE_APPROX, which is a different function rather than a different
// spelling, and is refused.
func (g *generator) writeWithinGroup(e *Expression) string {
	call, _ := e.Args["this"].(*Expression)
	if call == nil {
		return g.fail(e.Class + " over nothing")
	}
	_, isPercentile := g.tables.PercentileClasses[call.Class]
	if isPercentile {
		switch g.tables.WithinGroupPercentile {
		case "outside":
			return g.child(e, "this") + " WITHIN GROUP (" + g.child(e, "expression") + ")"
		case "inside":
			return g.withinGroupInsideCall(g.percentileOverOrderKey(e, call), e)
		}
		return g.fail(e.Class + " over a percentile, which this dialect writes another way")
	}
	if g.tables.WithinGroupInside {
		return g.withinGroupInsideCall(call, e)
	}
	return g.child(e, "this") + " WITHIN GROUP (" + g.child(e, "expression") + ")"
}

// percentileOverOrderKey moves a percentile's ORDER KEY into its first
// argument and slides the fraction right, which is how DuckDB's QUANTILE
// takes the pair: `PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY x)` is
// `QUANTILE_CONT(x, 0.5 ...)`. A copy, so the tree the caller holds is left
// as it was written.
func (g *generator) percentileOverOrderKey(e, call *Expression) *Expression {
	order, _ := e.Args["expression"].(*Expression)
	if order == nil {
		return call
	}
	items, _ := order.Args["expressions"].([]*Expression)
	if len(items) == 0 {
		return call
	}
	key, _ := items[0].Args["this"].(*Expression)
	if key == nil {
		return call
	}
	moved := New(call.Class)
	for _, k := range call.Keys {
		moved.Set(k, call.Args[k])
	}
	moved.Set("expression", call.Args["this"])
	moved.Set("this", key)
	return moved
}

// withinGroupInsideCall writes the ordering among the call's arguments, by
// reopening the call's closing parenthesis. The reference reaches the same
// place the same way, which is why `MODE()` comes back as `MODE( ORDER BY x)`
// with the space its empty argument list left behind.
func (g *generator) withinGroupInsideCall(call, e *Expression) string {
	out := g.node(call)
	if !strings.HasSuffix(out, ")") {
		return g.fail(e.Class + " over something that is not a call")
	}
	return out[:len(out)-1] + " " + g.child(e, "expression") + ")"
}

// writeIgnoreNulls and writeRespectNulls write what a call does with the rows
// whose value is missing.
func (g *generator) writeIgnoreNulls(e *Expression) string {
	return g.writeNullTreatment(e, "IGNORE NULLS")
}

func (g *generator) writeRespectNulls(e *Expression) string {
	return g.writeNullTreatment(e, "RESPECT NULLS")
}

// writeNullTreatment writes the words in the place this dialect puts them.
//
// Almost everywhere they follow the call: `FIRST_VALUE(x) IGNORE NULLS`.
// DuckDB writes them INSIDE the argument list instead, and only for the window
// functions that take them -- a call that ignores nulls anyway loses the words
// with nothing else changed, and every other use it calls unsupported. The
// port refuses exactly where the reference does, because dropping the words
// off a SUM changes what the call counts.
func (g *generator) writeNullTreatment(e *Expression, words string) string {
	call, _ := e.Args["this"].(*Expression)
	if call == nil {
		return g.fail(e.Class + " over nothing")
	}
	if !g.tables.IgnoreNullsInFunc {
		return g.child(e, "this") + " " + words
	}
	if _, ok := g.tables.IgnoreNullsWindowFuncs[call.Class]; ok {
		return g.nullTreatmentInsideCall(e, call, words)
	}
	if _, ok := g.tables.IgnoreNullsDropped[call.Class]; ok {
		// The call ignores nulls of its own accord here, so the words say
		// nothing the call does not already say.
		return g.child(e, "this")
	}
	// Everything left writes the words NOWHERE. Only a dialect that spells
	// them INSIDE the call reaches here at all -- the others wrote them after
	// it and returned above -- and such a dialect takes them on the window
	// functions alone, dropping them from every other call.
	return g.child(e, "this")
}

// nullTreatmentInsideCall writes the words among the call's arguments, by
// reopening its closing parenthesis.
//
// They attach to the LAST argument, after an ordering that is inside the call
// with them -- `LAST_VALUE(x ORDER BY x IGNORE NULLS)`. Only DuckDB writes
// them inside at all, and it writes them there.
func (g *generator) nullTreatmentInsideCall(e, call *Expression, words string) string {
	out := g.node(call)
	if !strings.HasSuffix(out, ")") {
		return g.fail(e.Class + " over something that is not a call")
	}
	return out[:len(out)-1] + " " + words + ")"
}

// writeRegexpFlagged writes a regexp call and the FLAGS that say how the match
// is done -- whether it takes every occurrence, ignores case, and so on.
//
// The flags are an argument like any other where a dialect writes them
// through. DuckDB keeps only the ones it knows and only from a string literal;
// Databricks writes none. A flag says what the call DOES, so where one cannot
// be written the statement is refused rather than written without it.
func (g *generator) writeRegexpFlagged(e *Expression) string {
	key, named := g.tables.RegexpFlagArgs[e.Class]
	if !named {
		return g.spell(e)
	}
	flags, _ := e.Args[key].(*Expression)
	if flags == nil {
		return g.spell(e)
	}
	if !g.tables.RegexpFlagsWritten {
		return g.fail(e.Class + " with flags, which this dialect writes nowhere")
	}
	if g.tables.RegexpFlagsNeedLiteral {
		// A flag the dialect reads out of a string, so a column standing
		// there is a flag it cannot read: the reference drops it and says so.
		text, _ := flags.Args["this"].(string)
		if flags.Class != "Literal" || flags.Args["is_string"] != true {
			return g.fail(e.Class + " whose flags are not a string, which this dialect cannot read")
		}
		for _, r := range text {
			if !strings.ContainsRune(g.tables.RegexpFlags, r) {
				return g.fail(e.Class + " with the flag " + string(r) + ", which this dialect drops")
			}
		}
	}
	return g.regexpCallWithFlags(e, key)
}

// regexpCallWithFlags writes the call with the flags as its last argument.
//
// The arguments in front of them are the ones the dialect's own spelling would
// have written, so the spelling is asked for and the flags appended inside its
// closing parenthesis.
//
// A POSITION and an OCCURRENCE -- which say WHICH match to take -- were once
// refused here: the port could not READ a call carrying them, so it had no
// rendering to hold a spelling to. It can now, and they are named like any
// other argument.
func (g *generator) regexpCallWithFlags(e *Expression, flagKey string) string {
	// The call is spelled WITHOUT its flags and they are appended inside its
	// closing parenthesis. An argument the dialect would leave out of a
	// shorter call has to stay while that happens: DuckDB drops a zero group
	// from `REGEXP_EXTRACT(a, p)` and keeps it in
	// `REGEXP_EXTRACT(a, p, 0, 'i')`, because the flags come after it and
	// something has to hold their place.
	bare := New(e.Class)
	for _, key := range e.Keys {
		if key != flagKey {
			bare.Set(key, e.Args[key])
		}
	}
	wasKeeping := g.spellKeepsZeros
	g.spellKeepsZeros = true
	out := g.spell(bare)
	g.spellKeepsZeros = wasKeeping
	if !strings.HasSuffix(out, ")") {
		return g.fail(e.Class + " whose spelling is not a call")
	}
	return out[:len(out)-1] + ", " + g.child(e, flagKey) + ")"
}

// castsToDate reports whether a node is already a cast to DATE, which is what
// a TS_OR_DS_TO_DATE around it would ask for.
func castsToDate(e *Expression) bool {
	if e.Class != "Cast" && e.Class != "TryCast" {
		return false
	}
	to, _ := e.Args["to"].(*Expression)
	if to == nil {
		return false
	}
	kind, _ := to.Args["this"].(DataTypeKind)
	return string(kind) == "DATE"
}

// writeTableSample writes how much of a table a query reads: `USING SAMPLE
// RESERVOIR (5 ROWS)` in DuckDB, `TABLESAMPLE (5 PERCENT)` elsewhere.
//
// Every part of the spelling is the dialect's -- the words that open it,
// whether the sampling METHOD is written, whether a bare number counts rows or
// a percentage, and what the repeatable seed is called.
func (g *generator) writeTableSample(e *Expression) string {
	sample := g.tables.TableSample
	method := ""
	if m := g.child(e, "method"); m != "" && sample.WithMethod {
		method = m + " "
	}
	expr := ""
	if numerator := g.child(e, "bucket_numerator"); numerator != "" {
		expr = "BUCKET " + numerator + " OUT OF " + g.child(e, "bucket_denominator")
		if field := g.child(e, "bucket_field"); field != "" {
			expr += " ON " + field
		}
	}
	if percent := g.child(e, "percent"); percent != "" {
		if !sample.SizeIsPercent {
			percent += " PERCENT"
		}
		expr += percent
	}
	if size := g.child(e, "size"); size != "" {
		// A discrete count of ROWS can only be taken one way -- keep the
		// first n you see -- so a dialect that names another method beside
		// one REPLACES it, which says something the statement did not. The
		// port refuses rather than following.
		if m, _ := e.Args["method"].(*Expression); m != nil && sample.SizeIsRows {
			if name, _ := m.Args["this"].(string); !strings.EqualFold(name, "RESERVOIR") {
				return g.fail(e.Class + " counting rows by " + name +
					", which this dialect writes as RESERVOIR")
			}
		}
		if sample.SizeIsRows {
			size += " ROWS"
		}
		expr += size
	}
	if sample.RequiresParens {
		expr = "(" + expr + ")"
	}
	// The word is the TABLE form, with the space in front the table writer
	// expects. A sample hanging off the QUERY is the same node under a
	// different word, and the select writer swaps it.
	word := sample.Keywords
	if g.tables.TableSampleWord != "" {
		word = g.tables.TableSampleWord
	}
	out := " " + word + " " + method + expr
	// The seed makes the sample REPEATABLE: the same rows come back every
	// time it is run.
	if seed := g.child(e, "seed"); seed != "" {
		out += " " + sample.SeedKeyword + " (" + seed + ")"
	}
	return out
}

// writeDateAdd, writeDateSub, writeDatetimeAdd and writeDatetimeSub write a
// date or datetime shifted by an amount. Each dialect spells this its own
// way -- an operator (`d + INTERVAL 1 DAY`), a unit-first call
// (`DATEADD(DAY, 1, d)`), a signed-amount call (`DATE_ADD(d, -1)`), or a
// plain function call naming all three arguments (`DATE_ADD(d, 1, DAY)`) --
// and no generic FuncSpec/SyntaxSQL template covers the shape for most of
// them, so each is written out directly rather than probed for.
func (g *generator) writeDateAdd(e *Expression) string {
	return g.writeDateArith(e, "Date", 1)
}

func (g *generator) writeDateSub(e *Expression) string {
	return g.writeDateArith(e, "Date", -1)
}

func (g *generator) writeDatetimeAdd(e *Expression) string {
	return g.writeDateArith(e, "Datetime", 1)
}

func (g *generator) writeDatetimeSub(e *Expression) string {
	return g.writeDateArith(e, "Datetime", -1)
}

// writeDateArith dispatches DateAdd/DateSub/DatetimeAdd/DatetimeSub to the
// shape the current dialect writes them in. domain is "Date" or "Datetime";
// sign is +1 for the ADD classes and -1 for the SUB classes.
func (g *generator) writeDateArith(e *Expression, domain string, sign int) string {
	this, _ := e.Args["this"].(*Expression)
	amount, _ := e.Args["expression"].(*Expression)
	unit, _ := e.Args["unit"].(*Expression)
	if this == nil || amount == nil {
		return g.fail(e.Class + " with a missing operand")
	}
	name := strings.ToUpper(domain) + "_" + map[int]string{1: "ADD", -1: "SUB"}[sign]

	switch g.dialect {
	case "postgres":
		if domain == "Date" {
			op := "+"
			if sign < 0 {
				op = "-"
			}
			return g.dateArithOperator(this, amount, unit, op, true, "")
		}
		return g.dateArithGenericFallback(name, this, amount, unit, false)
	case "duckdb":
		op := "+"
		if sign < 0 {
			op = "-"
		}
		castTo := DataTypeKind("DATE")
		if domain == "Datetime" {
			castTo = DataTypeKind("TIMESTAMP")
		}
		return g.dateArithOperator(this, amount, unit, op, false, castTo)
	case "databricks":
		if domain == "Date" {
			if sign > 0 {
				return g.dateArithUnitFirst(this, amount, unit, "DATEADD", New("Var", Arg{"this", "DAY"}))
			}
			return g.dateArithHiveDelta(this, amount, unit)
		}
		if sign > 0 {
			return g.dateArithUnitFirst(this, amount, unit, "TIMESTAMPADD", nil)
		}
		return g.dateArithTimestampSub(this, amount, unit)
	case "tsql":
		if domain == "Date" && sign > 0 {
			return g.dateArithUnitFirst(this, amount, unit, "DATEADD", New("Var", Arg{"this", "DAY"}))
		}
		return g.dateArithGenericFallback(name, this, amount, unit, false)
	case "presto", "trino":
		if domain == "Date" {
			return g.dateArithPresto(this, amount, unit, sign)
		}
		return g.dateArithGenericFallback(name, this, amount, unit, false)
	case "dremio":
		if domain == "Date" {
			return g.dateArithDremio(name, this, amount, unit)
		}
		return g.dateArithGenericFallback(name, this, amount, unit, false)
	case "mysql":
		if domain == "Date" {
			return g.dateArithMySQL(name, this, amount, unit)
		}
		return g.dateArithGenericFallback(name, this, amount, unit, false)
	default:
		return g.dateArithGenericFallback(name, this, amount, unit, domain == "Date" && sign > 0)
	}
}

// isPlainNumericLiteral reports whether e is a bare, non-string Literal --
// the strict sense the reference means by isinstance(x, exp.Literal). A
// negative amount is Neg(Literal(...)) in this port's tree (see numberLit),
// never Literal("-5"), so Neg is deliberately excluded: the reference's own
// literal check excludes it the same way, and a Neg amount is written
// through the same non-literal path as any other expression below.
func isPlainNumericLiteral(e *Expression) bool {
	if e == nil || e.Class != "Literal" {
		return false
	}
	isString, _ := e.Args["is_string"].(bool)
	return !isString
}

// dateArithGenericFallback writes the plain call shape `NAME(this, expr[,
// unit])`: the unit is left off entirely when absent -- never defaulted,
// because a written-in default is a unit the statement never named, and
// reading that text back builds a tree with an explicit unit where the one
// generated from had none, which fails this port's round-trip check. Where
// present, quoteUnit says whether it is written as a quoted string (the
// default dialect's DateAdd) or bare (everywhere else here).
func (g *generator) dateArithGenericFallback(name string, this, amount, unit *Expression, quoteUnit bool) string {
	args := []string{g.node(this), g.node(amount)}
	if unit != nil {
		if quoteUnit {
			args = append(args, "'"+strings.ToUpper(unit.Name())+"'")
		} else {
			args = append(args, g.node(unit))
		}
	}
	return name + "(" + strings.Join(args, ", ") + ")"
}

// dateArithOperator writes the `this OP INTERVAL ...` shape used by
// postgres and duckdb. A plain numeric literal amount is written directly
// (quoted into the interval's string where quoteInterval asks for that);
// any other amount is instead multiplied against a one-unit interval
// (postgres) or parenthesized inside the interval (duckdb) -- the two
// dialects diverge here, verified against the reference, not a guess.
func (g *generator) dateArithOperator(this, amount, unit *Expression, op string, quoteInterval bool, castStringTo DataTypeKind) string {
	if castStringTo != "" && isStringLiteral(this) {
		this = New("Cast", Arg{"this", this},
			Arg{"to", New("DataType", Arg{"this", castStringTo})})
	}
	if amount.Class == "Interval" {
		return g.node(this) + " " + op + " " + g.node(amount)
	}
	if quoteInterval {
		// postgres: a literal amount becomes the interval's own quoted
		// text (`INTERVAL '5 DAY'`); anything else keeps the amount as a
		// separate factor multiplied against one unit (`INTERVAL '1 DAY' *
		// x`) -- the sign lives in op, not in the amount, either way.
		if isPlainNumericLiteral(amount) {
			text, _ := amount.Args["this"].(string)
			interval := New("Interval", Arg{"this", New("Literal", Arg{"this", text}, Arg{"is_string", true})})
			if unit != nil {
				interval.Args["unit"] = unit
			}
			return g.node(this) + " " + op + " " + g.node(interval)
		}
		one := New("Literal", Arg{"this", "1"}, Arg{"is_string", true})
		oneInterval := New("Interval", Arg{"this", one})
		if unit != nil {
			oneInterval.Args["unit"] = unit
		}
		mul := New("Mul", Arg{"this", oneInterval}, Arg{"expression", amount})
		return g.node(this) + " " + op + " " + g.node(mul)
	}
	// duckdb: the unit always shows, defaulting to DAY; a literal amount is
	// written bare, anything else is parenthesized.
	if unit == nil {
		unit = New("Var", Arg{"this", "DAY"})
	}
	value := amount
	if !isPlainNumericLiteral(amount) {
		value = New("Paren", Arg{"this", amount})
	}
	interval := New("Interval", Arg{"this", value}, Arg{"unit", unit})
	return g.node(this) + " " + op + " " + g.node(interval)
}

// dateArithUnitFirst writes the `FUNC(unit, amount, this)` shape used by
// tsql/databricks DateAdd and databricks DatetimeAdd. defaultUnit is the
// unit to assume when the statement named none, or nil where the dialect
// has no default and simply omits the argument (databricks' TIMESTAMPADD).
func (g *generator) dateArithUnitFirst(this, amount, unit *Expression, funcName string, defaultUnit *Expression) string {
	if unit == nil {
		unit = defaultUnit
	}
	args := []string{}
	if unit != nil {
		args = append(args, g.node(unit))
	}
	args = append(args, g.node(amount), g.node(this))
	return funcName + "(" + strings.Join(args, ", ") + ")"
}

// dateArithPresto writes Presto/Trino's DATE_ADD('UNIT', amount, this): the
// unit always shows, quoted and uppercased, defaulting to DAY when the
// statement named none -- unit_to_str's own default. The amount is cast to
// BIGINT when it is not already an integer (the reference's own _to_int,
// which annotates the amount's type if it doesn't have one yet), and a SUB
// multiplies by -1 AFTER that cast decision, never before -- the reference's
// own order, confirmed against the pinned corpus.
func (g *generator) dateArithPresto(this, amount, unit *Expression, sign int) string {
	unitName := "DAY"
	if unit != nil {
		unitName = strings.ToUpper(unit.Name())
	}
	if t := Annotate(amount, g.dialect); !IsIntegerType(t) {
		amount = New("Cast", Arg{"this", amount},
			Arg{"to", New("DataType", Arg{"this", DataTypeKind("BIGINT")})})
	}
	if sign < 0 {
		amount = New("Mul", Arg{"this", amount}, Arg{"expression", numberLit(-1, true)})
	}
	return "DATE_ADD('" + unitName + "', " + g.node(amount) + ", " + g.node(this) + ")"
}

// dateArithDremio writes Dremio's own DATE_ADD/DATE_SUB: a missing unit or a
// unit of DAY writes the plain two-argument call, and any other unit wraps
// the amount in `CAST(... AS INTERVAL unit)` -- name is already DATE_ADD or
// DATE_SUB, chosen by the caller, and neither form ever negates the amount:
// a SUB's own sign already lives in whatever the parser recorded there (see
// buildDremioDateDeltaWithCastInterval), not applied again here.
func (g *generator) dateArithDremio(name string, this, amount, unit *Expression) string {
	unitName := ""
	if unit != nil {
		unitName = strings.ToUpper(unit.Name())
	}
	if unitName == "" || unitName == "DAY" {
		return name + "(" + g.node(this) + ", " + g.node(amount) + ")"
	}
	return name + "(" + g.node(this) + ", CAST(" + g.node(amount) + " AS INTERVAL " + unitName + "))"
}

// dateArithMySQL writes MySQL's own DATE_ADD/DATE_SUB: the amount and unit
// are rebuilt into a real Interval node and written through the ordinary
// Interval writer, rather than as two bare positional arguments -- the
// reference's own `date_add_sql`. `this` first has a bare TsOrDsToDate or
// TsOrDsToTimestamp wrapper stripped off it, the reference's own
// `remove_ts_or_ds_to_date`: the PARSER adds that wrapper purely so the
// argument annotates with a real temporal type, and a dialect whose own
// DATE_ADD already accepts anything never needs to see it written back.
func (g *generator) dateArithMySQL(name string, this, amount, unit *Expression) string {
	this = stripMySQLTsOrDsWrap(this)
	interval := New("Interval", Arg{"this", amount}, Arg{"unit", unit})
	return name + "(" + g.node(this) + ", " + g.node(interval) + ")"
}

// stripMySQLTsOrDsWrap is the reference's own `remove_ts_or_ds_to_date`: a
// TsOrDsToDate/TsOrDsToTimestamp wrapper the PARSER added purely to give an
// argument a temporal type comes back off before writing, but only where it
// carries no format of its own -- one that does is a real conversion the
// statement asked for, not scaffolding.
func stripMySQLTsOrDsWrap(e *Expression) *Expression {
	if e == nil || (e.Class != "TsOrDsToDate" && e.Class != "TsOrDsToTimestamp") {
		return e
	}
	if e.Args["format"] != nil {
		return e
	}
	inner, _ := e.Args["this"].(*Expression)
	if inner == nil {
		return e
	}
	return inner
}

// dateArithTimestampSub writes databricks' DatetimeSub: TIMESTAMPADD with
// the amount always multiplied by -1 -- as a real Mul node, never folded
// into a signed literal even where the amount already is one. Confirmed
// against the reference: a literal amount stays `5 * -1`, not `-5`.
func (g *generator) dateArithTimestampSub(this, amount, unit *Expression) string {
	mul := New("Mul", Arg{"this", amount}, Arg{"expression", numberLit(-1, true)})
	args := []string{}
	if unit != nil {
		args = append(args, g.node(unit))
	}
	args = append(args, g.node(mul), g.node(this))
	return "TIMESTAMPADD(" + strings.Join(args, ", ") + ")"
}

// hiveDateDelta maps a unit to the function and per-unit multiplier the
// Hive family (which databricks' DateSub inherits) folds it through --
// unrecognized or absent units fall back to (DATE_ADD, 1), same as DAY.
var hiveDateDelta = map[string]struct {
	Func       string
	Multiplier int
}{
	"YEAR":    {"ADD_MONTHS", 12},
	"MONTH":   {"ADD_MONTHS", 1},
	"QUARTER": {"ADD_MONTHS", 3},
	"WEEK":    {"DATE_ADD", 7},
	"DAY":     {"DATE_ADD", 1},
}

// dateArithHiveDelta writes databricks' DateSub: the unit picks a function
// and a multiplier (negated, since this is always Sub) from hiveDateDelta,
// and the unit itself never appears in the output. A plain numeric literal
// amount is folded straight into a signed literal; anything else is instead
// multiplied by the signed multiplier as a Mul node.
func (g *generator) dateArithHiveDelta(this, amount, unit *Expression) string {
	unitName := ""
	if unit != nil {
		unitName = strings.ToUpper(unit.Name())
	}
	delta, ok := hiveDateDelta[unitName]
	if !ok {
		delta = hiveDateDelta["DAY"]
	}
	multiplier := -delta.Multiplier

	var increment *Expression
	if isPlainNumericLiteral(amount) {
		value, ok := numberOf(amount)
		if !ok {
			return g.fail("DateSub with an unreadable amount")
		}
		integral := isIntegerLiteral(amount)
		increment = numberLit(value*float64(multiplier), integral)
	} else {
		increment = New("Mul", Arg{"this", amount}, Arg{"expression", numberLit(float64(multiplier), true)})
	}
	return delta.Func + "(" + g.node(this) + ", " + g.node(increment) + ")"
}

// sinkPropertiesFollowQuery moves a SINK's WITH list to after its query.
// Every other CREATE keeps that list where writeProperties put it.
func (g *generator) sinkPropertiesFollowQuery(e *Expression, afterSchema string) (string, string) {
	kind, _ := e.Args["kind"].(string)
	if kind != "SINK" {
		return afterSchema, ""
	}
	if _, ok := e.Args["expression"].(*Expression); !ok {
		return afterSchema, ""
	}
	return "", afterSchema + g.sinkFormatProperties(e)
}

// sinkFormatProperties writes FORMAT and ENCODE, which stand after a
// sink's query and after its WITH list.
func (g *generator) sinkFormatProperties(e *Expression) string {
	properties, _ := e.Args["properties"].(*Expression)
	if properties == nil {
		return ""
	}
	items, _ := properties.Args["expressions"].([]*Expression)
	out := ""
	for _, item := range items {
		switch item.Class {
		case "FileFormatProperty", "EncodeProperty":
			if text := g.node(item); text != "" {
				out += " " + text
			}
		}
	}
	return out
}

// writeEncodeProperty writes ENCODE format [(settings)] and, when the key
// flag is set, KEY ENCODE.
func (g *generator) writeEncodeProperty(e *Expression) string {
	word := "ENCODE"
	if key, _ := e.Args["key"].(bool); key {
		word = "KEY ENCODE"
	}
	out := word + " " + g.child(e, "this")
	props, _ := e.Args["properties"].(*Expression)
	if props == nil {
		return out
	}
	items, _ := props.Args["expressions"].([]*Expression)
	return out + " (" + g.joined(items) + ")"
}

// writeFileFormat writes the storage format a table is written in.
//
// The format is a WORD rather than a value -- Databricks says `USING PARQUET`
// where the rest say `FORMAT=PARQUET` -- so what goes into the spelling is the
// argument's NAME rather than its rendering.
func (g *generator) writeFileFormat(e *Expression) string {
	this, _ := e.Args["this"].(*Expression)
	if this == nil {
		return g.fail(e.Class + " naming no format")
	}
	// `STORED AS ...` sets this flag, and the HIVE FAMILY spells THAT its own
	// way regardless of the probed template above -- `STORED AS` for the pair
	// INPUTFORMAT/OUTPUTFORMAT reads into, or the format's own name
	// UPPERCASED otherwise. Every other dialect here ignores the flag the
	// same way the reference's own base writer does, and always uses the
	// probed template -- which only ever saw the case without the flag for
	// the one dialect (Databricks) that IS the Hive family here, which is
	// `USING {name}`. The family is told apart by where the property STANDS:
	// probed at the top of the statement rather than in the WITH list.
	if hiveFormat, _ := e.Args["hive_format"].(bool); hiveFormat &&
		g.tables.PropertyLocation["FileFormatProperty"] == "POST_SCHEMA" {
		if this.Class == "InputOutputFormat" {
			return "STORED AS " + g.node(this)
		}
		return "STORED AS " + strings.ToUpper(this.Name())
	}
	// Presto always writes a fresh quoted string built from the format's
	// bare NAME, whatever it was written as (`STORED AS 'PARQUET'` and
	// `WITH (FORMAT = 'PARQUET')` both read into the same node and write the
	// same way) -- the harvested template already carries its own quotes,
	// which double them up against a `this` that is itself a quoted Literal.
	if isPrestoFamily(g.dialect) {
		lit := New("Literal", Arg{"this", this.Name()}, Arg{"is_string", true})
		return "format=" + g.node(lit)
	}
	if g.tables.FileFormatSQL == "" {
		return g.fail(e.Class + ", which this dialect writes nowhere")
	}
	// The format as it was WRITTEN: a bare word stays bare and a quoted one
	// keeps its quotes, which is the difference between `USING PARQUET` and
	// `FORMAT='parquet'`.
	return strings.ReplaceAll(g.tables.FileFormatSQL, "{name}", g.node(this))
}

// writeSplitPart writes the nth piece of a string split on a delimiter.
//
// T-SQL has no such call and counts the pieces of a DOTTED name from the other
// end instead: `SPLIT_PART('a.b.c', '.', 1)` is `PARSENAME('a.b.c', 3)`. That
// only works where the delimiter is a dot, every argument is a literal, and
// the name has at most the four parts PARSENAME counts -- so a split on
// anything else has no spelling here at all.
func (g *generator) writeSplitPart(e *Expression) string {
	if g.tables.SplitPartCountsBackwards == "" {
		return g.spell(e)
	}
	this, _ := e.Args["this"].(*Expression)
	delimiter, _ := e.Args["delimiter"].(*Expression)
	index, _ := e.Args["part_index"].(*Expression)
	// Anything PARSENAME cannot count is written as NOTHING -- an empty
	// projection, `SELECT FROM t`. That is what the reference does, and it
	// is unreadable in both. Refusing instead would be the safer output but
	// a different answer than the reference gives, and the port's job is to
	// be a faithful account of what the reference will send to the engine.
	if !isLiteral(this) || !isLiteral(delimiter) || !isLiteral(index) {
		return ""
	}
	if text, _ := delimiter.Args["this"].(string); text != "." {
		return ""
	}
	name, _ := this.Args["this"].(string)
	parts := strings.Count(name, ".") + 1
	wanted, err := strconv.Atoi(indexText(index))
	if err != nil || parts > 4 {
		return ""
	}
	// Counted from the OTHER end: PARSENAME numbers a dotted name right to
	// left, so the piece asked for from the left is the total less it.
	return strings.ReplaceAll(g.tables.SplitPartCountsBackwards, "{this}", g.node(this)) +
		strconv.Itoa(parts+1-wanted) + ")"
}

// indexText is the number a literal names, as text.
func indexText(e *Expression) string {
	text, _ := e.Args["this"].(string)
	return text
}

// writeShow writes MySQL's SHOW statements (the reference's show_sql). Other
// dialects keep the generic spelling.
func (g *generator) writeShow(e *Expression) string {
	if g.dialect != "mysql" {
		return g.spell(e)
	}
	name, _ := e.Args["this"].(string)
	truthy := func(k string) bool { b, _ := e.Args[k].(bool); return b }
	prefixed := func(prefix, key string) string {
		if x, _ := e.Args[key].(*Expression); x != nil {
			if text := g.node(x); text != "" {
				return " " + prefix + " " + text
			}
		}
		return ""
	}
	full, global := "", ""
	if truthy("full") {
		full = " FULL"
	}
	if truthy("global_") {
		global = " GLOBAL"
	}
	target := ""
	if t, _ := e.Args["target"].(*Expression); t != nil {
		if text := g.node(t); text != "" {
			target = " " + text
		}
	}
	switch name {
	case "COLUMNS", "INDEX":
		target = " FROM" + target
	case "GRANTS":
		target = " FOR" + target
	case "LINKS", "PARTITIONS":
		if target != "" {
			target = " ON" + target
		}
	case "PROJECTIONS":
		if target != "" {
			target = " ON TABLE" + target
		}
	}
	where := ""
	if w, _ := e.Args["where"].(*Expression); w != nil {
		where = " " + g.node(w)
	}
	types := ""
	if ts, _ := e.Args["types"].([]*Expression); len(ts) > 0 {
		parts := make([]string, 0, len(ts))
		for _, t := range ts {
			parts = append(parts, g.node(t))
		}
		types = " " + strings.Join(parts, ", ")
	}
	var offset, limit string
	if name == "PROFILE" {
		offset = prefixed("OFFSET", "offset")
		limit = prefixed("LIMIT", "limit")
	} else {
		lim := g.child(e, "limit")
		off := g.child(e, "offset")
		if lim != "" {
			if off != "" {
				lim = off + ", " + lim
			}
			limit = " LIMIT " + lim
		}
	}
	mutexOrStatus := ""
	if name == "ENGINE" {
		mutexOrStatus = " STATUS"
		if truthy("mutex") {
			mutexOrStatus = " MUTEX"
		}
	}
	json := ""
	if truthy("json") {
		json = " JSON"
	}
	return "SHOW" + full + global + " " + name + json + target + prefixed("FOR TABLE", "for_table") +
		types + prefixed("FROM", "db") + prefixed("FOR QUERY", "query") + prefixed("IN", "log") +
		prefixed("FROM", "position") + prefixed("FOR CHANNEL", "channel") + mutexOrStatus +
		prefixed("LIKE", "like") + where + offset + limit + prefixed("FOR GROUP", "for_group") +
		prefixed("FOR USER", "for_user") + prefixed("FOR ROLE", "for_role") +
		prefixed("INTO OUTFILE", "into_outfile")
}

// The routine statements below are Trino's own; the reference's base
// generator declines every one of them, so every other dialect does too.

func (g *generator) routineLabel(e *Expression) string {
	if label := g.child(e, "label"); label != "" {
		return label + ": "
	}
	return ""
}

func (g *generator) joinedProperties(e *Expression, key string) []string {
	props, _ := e.Args[key].(*Expression)
	if props == nil {
		return nil
	}
	items, _ := props.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, g.node(item))
	}
	return parts
}

func (g *generator) writeFunctionSpecification(e *Expression) string {
	if g.dialect != "trino" {
		return g.fail("an inline function, which this dialect does not write")
	}
	characteristics := ""
	if parts := g.joinedProperties(e, "characteristics"); len(parts) > 0 {
		characteristics = " " + strings.Join(parts, " ")
	}
	with := ""
	if parts := g.joinedProperties(e, "properties"); len(parts) > 0 {
		with = " WITH (" + strings.Join(parts, ", ") + ")"
	}
	return "FUNCTION " + g.child(e, "this") + characteristics + with + " " + g.child(e, "expression")
}

func (g *generator) writeIfBlock(e *Expression) string {
	if g.dialect == "tsql" {
		return g.writeTSQLIfBlock(e)
	}
	if g.dialect != "trino" {
		return g.spell(e)
	}
	// ELSEIF chains nest through `false`; write them flat.
	var branches []string
	node := e
	for node != nil && node.Class == "IfBlock" {
		keyword := "IF"
		if len(branches) > 0 {
			keyword = "ELSEIF"
		}
		branches = append(branches, keyword+" "+g.child(node, "this")+" THEN "+g.child(node, "true")+";")
		next, _ := node.Args["false"].(*Expression)
		node = next
	}
	if node != nil {
		branches = append(branches, "ELSE "+g.node(node)+";")
	}
	return strings.Join(branches, " ") + " END IF"
}

func (g *generator) writeCaseStatement(e *Expression) string {
	if g.dialect != "trino" {
		return g.fail("a CASE statement, which this dialect does not write")
	}
	head := "CASE"
	if this := g.child(e, "this"); this != "" {
		head += " " + this
	}
	branches := []string{head}
	ifs, _ := e.Args["ifs"].([]*Expression)
	for _, node := range ifs {
		branches = append(branches, "WHEN "+g.child(node, "this")+" THEN "+g.child(node, "true")+";")
	}
	if def := g.child(e, "default"); def != "" {
		branches = append(branches, "ELSE "+def+";")
	}
	branches = append(branches, "END CASE")
	return strings.Join(branches, " ")
}

func (g *generator) writeWhileBlock(e *Expression) string {
	if g.dialect != "trino" {
		return g.fail("a WHILE block, which this dialect does not write")
	}
	return g.routineLabel(e) + "WHILE " + g.child(e, "this") + " DO " + g.child(e, "body") + "; END WHILE"
}

func (g *generator) writeLoopBlock(e *Expression) string {
	if g.dialect != "trino" {
		return g.fail("a LOOP block, which this dialect does not write")
	}
	return g.routineLabel(e) + "LOOP " + g.child(e, "body") + "; END LOOP"
}

func (g *generator) writeRepeatBlock(e *Expression) string {
	if g.dialect != "trino" {
		return g.fail("a REPEAT block, which this dialect does not write")
	}
	return g.routineLabel(e) + "REPEAT " + g.child(e, "body") + "; UNTIL " + g.child(e, "until") + " END REPEAT"
}

func (g *generator) writeLeave(e *Expression) string {
	if g.dialect != "trino" {
		return g.fail("LEAVE, which this dialect does not write")
	}
	return "LEAVE " + g.child(e, "this")
}

func (g *generator) writeIterate(e *Expression) string {
	if g.dialect != "trino" {
		return g.fail("ITERATE, which this dialect does not write")
	}
	return "ITERATE " + g.child(e, "this")
}

func (g *generator) writeJSONExtractQuote(e *Expression) string {
	option, _ := e.Args["option"].(string)
	scalar := ""
	if on, _ := e.Args["scalar"].(bool); on {
		scalar = " ON SCALAR STRING"
	}
	return option + " QUOTES" + scalar
}

func (g *generator) writeOnCondition(e *Expression) string {
	part := func(key, on string) string {
		switch v := e.Args[key].(type) {
		case *Expression:
			return "DEFAULT " + g.node(v) + " ON " + on
		case string:
			return v
		}
		return ""
	}
	empty, errorPart := part("empty", "EMPTY"), part("error", "ERROR")
	if errorPart != "" && empty != "" {
		errorPart = empty + " " + errorPart
		empty = ""
	}
	null := ""
	if v, ok := e.Args["null"].(string); ok {
		null = v
	}
	return empty + errorPart + null
}

func (g *generator) writeJSONValue(e *Expression) string {
	text := g.child(e, "path")
	if returning := g.child(e, "returning"); returning != "" {
		text += " RETURNING " + returning
	}
	if on := g.child(e, "on_condition"); on != "" {
		text += " " + on
	}
	return "JSON_VALUE(" + g.child(e, "this") + ", " + text + ")"
}

func (g *generator) writeIndexTableHint(e *Expression) string {
	this, _ := e.Args["this"].(string)
	out := this + " INDEX"
	if target, _ := e.Args["target"].(string); target != "" {
		out += " FOR " + target
	}
	return out + " (" + g.list(e) + ")"
}

func (g *generator) writeOverflowTruncate(e *Expression) string {
	out := "TRUNCATE"
	if filler := g.child(e, "this"); filler != "" {
		out += " " + filler
	}
	if withCount, _ := e.Args["with_count"].(bool); withCount {
		return out + " WITH COUNT"
	}
	return out + " WITHOUT COUNT"
}

// writeAnalyzeHistogram: `UPDATE|DROP HISTOGRAM ON <cols> [WITH n BUCKETS]
// [AUTO|MANUAL UPDATE]`.
func (g *generator) writeAnalyzeHistogram(e *Expression) string {
	this, _ := e.Args["this"].(string)
	out := this + " HISTOGRAM ON " + g.list(e)
	if inner := g.child(e, "expression"); inner != "" {
		out += " " + inner
	}
	if option, _ := e.Args["update_options"].(string); option != "" {
		out += " " + option + " UPDATE"
	}
	return out
}

func (g *generator) writeAnalyzeWith(e *Expression) string {
	items, _ := e.Args["expressions"].([]string)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, "WITH "+item)
	}
	return strings.Join(parts, " ")
}

func (g *generator) writeUsingData(e *Expression) string {
	return "USING DATA " + g.child(e, "this")
}

func (g *generator) writeAnalyzeColumns(e *Expression) string {
	this, _ := e.Args["this"].(string)
	return this
}

func (g *generator) writeIntroducer(e *Expression) string {
	this, _ := e.Args["this"].(string)
	return this + " " + g.child(e, "expression")
}

func (g *generator) writeMatchAgainst(e *Expression) string {
	if g.dialect != "mysql" {
		if m, _ := e.Args["modifier"].(string); m != "" {
			return g.fail(e.Class + " with a modifier, which this dialect does not write")
		}
		return g.spell(e)
	}
	columns, _ := e.Args["expressions"].([]*Expression)
	parts := make([]string, 0, len(columns))
	for _, c := range columns {
		parts = append(parts, g.node(c))
	}
	modifier := ""
	if m, _ := e.Args["modifier"].(string); m != "" {
		modifier = " " + m
	}
	return "MATCH(" + strings.Join(parts, ", ") + ") AGAINST(" + g.child(e, "this") + modifier + ")"
}

func (g *generator) writeRenameIndex(e *Expression) string {
	return "RENAME INDEX " + g.child(e, "this") + " TO " + g.child(e, "to")
}

func (g *generator) writeAlterIndex(e *Expression) string {
	out := "ALTER INDEX " + g.child(e, "this")
	if visible, said := e.Args["visible"].(bool); said {
		if visible {
			return out + " VISIBLE"
		}
		return out + " INVISIBLE"
	}
	return out
}

func (g *generator) writeDropPrimaryKey(*Expression) string { return "DROP PRIMARY KEY" }

// writeInitcap writes INITCAP. Presto and Trino have no such function, so the
// default-delimiter form is a REGEXP_REPLACE; a custom delimiter is refused.
// DuckDB rewrites it as a different regular expression this port does not
// emit. Everywhere else the default character class is left off the call.
func (g *generator) writeInitcap(e *Expression) string {
	if g.dialect == "duckdb" {
		return g.fail("INITCAP is written as a regular expression in DuckDB")
	}
	custom := !initcapUsesDefaultDelimiters(e)
	if g.dialect == "presto" || g.dialect == "trino" {
		if custom {
			return g.fail("INITCAP does not support custom delimiters")
		}
		return "REGEXP_REPLACE(" + g.child(e, "this") + ", '(\\w)(\\w*)', x -> UPPER(x[1]) || LOWER(x[2]))"
	}
	if custom && g.dialect != "" {
		return g.fail("INITCAP does not support custom delimiters")
	}
	out := "INITCAP(" + g.child(e, "this")
	if custom {
		out += ", " + g.child(e, "expression")
	}
	return out + ")"
}

func initcapUsesDefaultDelimiters(e *Expression) bool {
	delim, _ := e.Args["expression"].(*Expression)
	if delim == nil {
		return true
	}
	if delim.Class != "Literal" {
		return false
	}
	text, _ := delim.Args["this"].(string)
	isString, _ := delim.Args["is_string"].(bool)
	return isString && text == initcapDefaultDelimiters
}
