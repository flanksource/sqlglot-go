package sqlglot

import "testing"

// T-SQL inserts the result set a procedure returns: `INSERT INTO t [(cols)]
// EXEC proc args`. The body is the Execute statement, generated as EXECUTE
// as a statement of its own is.
func TestTSQLInsertExec(t *testing.T) {
	for _, tc := range []struct {
		sql, want, class string
	}{
		{"INSERT INTO @grants (TableName, Rows) EXEC dbo.mc_Grant @ProductGUID = 'p', @PlanGUID = @g_10", "INSERT INTO @grants (TableName, Rows) EXECUTE dbo.mc_Grant @ProductGUID = 'p', @PlanGUID = @g_10", "Execute"},
		{"INSERT INTO t EXEC p", "INSERT INTO t EXECUTE p", "Execute"},
		{"INSERT INTO #r (a) EXECUTE sp_executesql @sql, N'@x INT', @x = 1", "INSERT INTO #r (a) EXECUTE sp_executesql @sql, N'@x INT', @x = 1", "ExecuteSql"},
	} {
		tree, err := ParseOne(tc.sql, "tsql")
		if err != nil {
			t.Fatalf("ParseOne(%s): %v", tc.sql, err)
		}
		body, _ := tree.Args["expression"].(*Expression)
		if tree.Class != "Insert" || body == nil || body.Class != tc.class {
			t.Fatalf("ParseOne(%s) = %s with body %v, want Insert with body %s", tc.sql, tree.Class, body, tc.class)
		}
		got, err := Generate(tree, "tsql")
		if err != nil {
			t.Fatalf("Generate(%s): %v", tc.sql, err)
		}
		if got != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
	}
}

// A dialect where EXEC builds no Execute statement still refuses the insert.
func TestInsertExecRefusedOutsideTSQL(t *testing.T) {
	if _, err := ParseOne("INSERT INTO t EXEC p", "postgres"); err == nil {
		t.Fatal("ParseOne(INSERT INTO t EXEC p) on postgres: want an error")
	}
}
