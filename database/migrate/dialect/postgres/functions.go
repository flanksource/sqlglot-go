package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/lib/pq"
)

const (
	captureFunctionSQL = `SELECT pg_get_functiondef(p.oid), pg_get_userbyid(p.proowner), COALESCE(obj_description(p.oid, 'pg_proc'), '')
 FROM pg_proc p WHERE p.oid = $1 AND p.prokind <> 'a'`

	// functionGrantsSQL lists who may execute a function. Without a stored ACL
	// it has PostgreSQL's default one, written out because the migrating role's
	// default privileges may give the new function another.
	// Grants of one privilege by several grantors become one: the owner issues
	// them all when the function is re-created.
	functionGrantsSQL = `SELECT CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(a.grantee) END, a.privilege_type, bool_or(a.is_grantable), ''::text
 FROM pg_proc p CROSS JOIN LATERAL aclexplode(COALESCE(p.proacl, acldefault('f', p.proowner))) a WHERE p.oid = $1 GROUP BY 1, 2 ORDER BY 1, 2`

	// functionRevokesSQL lists who may execute a new function just because the
	// migrating role creates it: PUBLIC, the owner, and that role's ALTER DEFAULT
	// PRIVILEGES.
	functionRevokesSQL = `SELECT 'PUBLIC' UNION SELECT pg_get_userbyid(proowner) FROM pg_proc WHERE oid = $1 UNION
 SELECT pg_get_userbyid(a.grantee)
 FROM pg_proc p JOIN pg_default_acl d ON d.defaclnamespace IN (0, p.pronamespace) AND d.defaclobjtype = 'f'
 CROSS JOIN LATERAL aclexplode(d.defaclacl) a
 WHERE p.oid = $1 AND d.defaclrole = (SELECT oid FROM pg_roles WHERE rolname = current_user) AND a.grantee <> 0
 ORDER BY 1`

	// functionUserSQL finds an object that uses the function and is not rebuilt
	// with it, such as a policy, a column default, a constraint or an index.
	functionUserSQL = `SELECT pg_describe_object(d.classid, d.objid, d.objsubid)
 FROM pg_depend d
 LEFT JOIN pg_rewrite r ON d.classid = 'pg_rewrite'::regclass AND r.oid = d.objid
 LEFT JOIN pg_class v ON v.oid = r.ev_class AND v.relkind IN ('v', 'm')
 WHERE d.refclassid = 'pg_proc'::regclass AND d.refobjid = $1 AND d.deptype IN ('n', 'a') AND d.classid <> 'pg_proc'::regclass AND v.oid IS NULL
 AND NOT (d.classid='pg_trigger'::regclass AND d.objid=ANY(coalesce($2::oid[],'{}')))
 ORDER BY 1 LIMIT 1`
)

// revokePrefix starts the statement that takes away what creating the function
// grants by itself.
func revokePrefix(function migrate.Name) string {
	return fmt.Sprintf("REVOKE ALL ON %s FROM ", atlasdriver.RoutineString(function))
}

// captureFunction reads the statements that re-create a function as it was:
// its definition, then owner, comment and grants. The refusal says why they
// would not bring everything back.
func captureFunction(ctx context.Context, q engine.Querier, f readerRef) (stmts []string, refusal string, err error) {
	var definition, owner, comment string
	rows, err := q.QueryContext(ctx, captureFunctionSQL, f.oid)
	if err != nil {
		return nil, "", fmt.Errorf("capture function %s.%s: %w", f.schema, f.name, err)
	}
	found := rows.Next()
	if found {
		err = rows.Scan(&definition, &owner, &comment)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return nil, "", fmt.Errorf("capture function %s.%s: %w", f.schema, f.name, err)
	}
	if !found {
		return nil, fmt.Sprintf("aggregate %s.%s cannot be re-created; drop it first and create it again afterwards", f.schema, f.name), nil
	}
	target := atlasdriver.RoutineString(f.table())
	stmts = []string{strings.TrimSpace(definition), fmt.Sprintf("ALTER %s OWNER TO %s", target, atlasdriver.QuoteIdent(owner))}
	if comment != "" {
		stmts = append(stmts, fmt.Sprintf("COMMENT ON %s IS '%s'", target, strings.ReplaceAll(comment, "'", "''")))
	}
	return functionPrivileges(ctx, q, f, target, stmts, nil)
}

func functionPrivileges(ctx context.Context, q engine.Querier, f readerRef, target string, stmts []string, triggers []int64) ([]string, string, error) {
	revokes, err := queryStrings(ctx, q, functionRevokesSQL, f.oid)
	if err != nil {
		return nil, "", fmt.Errorf("capture default privileges for %s.%s: %w", f.schema, f.name, err)
	}
	for i, r := range revokes {
		revokes[i] = quoteGrantee(r)
	}
	stmts = append(stmts, "REVOKE ALL ON "+target+" FROM "+strings.Join(revokes, ", "))
	grants, err := captureGrants(ctx, q, target, functionGrantsSQL, f.oid)
	if err != nil {
		return nil, "", fmt.Errorf("capture grants of %s.%s: %w", f.schema, f.name, err)
	}
	users, err := queryStrings(ctx, q, functionUserSQL, f.oid, pq.Array(triggers))
	if err != nil {
		return nil, "", fmt.Errorf("inspect what uses %s.%s: %w", f.schema, f.name, err)
	}
	var refusal string
	if len(users) > 0 {
		refusal = fmt.Sprintf("%s uses function %s.%s, which has to be dropped and re-created; drop what uses it first and create it again afterwards", users[0], f.schema, f.name)
	}
	return append(stmts, grants...), refusal, nil
}
