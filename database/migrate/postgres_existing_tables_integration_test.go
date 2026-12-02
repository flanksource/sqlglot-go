//go:build integration

// Specs for planning changes to tables a PostgreSQL database already has: a serial column declared
// as a plain integer, and a foreign key to a table the same apply creates.
package migrate

import (
	"context"
	"database/sql"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostgreSQL tables that exist before the apply", Label("integration"), func() {
	var (
		dsn string
		db  *sql.DB
	)
	BeforeEach(func(ctx SpecContext) { dsn, db = newPostgresDatabase(ctx) })

	apply := func(ctx context.Context, hcl string) error {
		return Apply(ctx, dsn, hclBundle(hcl, nil), WithDir("db"), WithName("acme/existing"))
	}

	It("declares a bigserial column as bigint, dropping its sequence and keeping its rows", func(ctx SpecContext) {
		mustExecAll(ctx, db,
			"CREATE TABLE job_logs (job_id bigserial PRIMARY KEY, body text NOT NULL)",
			"INSERT INTO job_logs (body) VALUES ('first')")

		Expect(apply(ctx, `schema "public" {}
table "job_logs" {
  schema = schema.public
  column "job_id" { type = bigint }
  column "body" { type = text }
  primary_key { columns = [column.job_id] }
}
`)).To(Succeed())

		Expect(scalarOf(ctx, db, "SELECT count(*) FROM pg_class WHERE relkind = 'S' AND relname = 'job_logs_job_id_seq'")).To(Equal("0"))
		Expect(scalarOf(ctx, db, "SELECT COALESCE(column_default, 'none') FROM information_schema.columns WHERE table_name = 'job_logs' AND column_name = 'job_id'")).To(Equal("none"))
		Expect(scalarOf(ctx, db, "SELECT job_id || ' ' || body FROM job_logs")).To(Equal("1 first"))
	})

	It("adds a column with a foreign key to a table the same apply creates", func(ctx SpecContext) {
		mustExecAll(ctx, db,
			"CREATE TABLE entries (url text PRIMARY KEY)",
			"INSERT INTO entries VALUES ('https://example.test')")

		Expect(apply(ctx, `schema "public" {}
table "entries" {
  schema = schema.public
  column "url" { type = text }
  column "user_id" {
    type = uuid
    null = true
  }
  primary_key { columns = [column.url] }
  foreign_key "entries_user_id_fkey" {
    columns     = [column.user_id]
    ref_columns = [table.users.column.id]
    on_delete   = SET_NULL
  }
}
table "users" {
  schema = schema.public
  column "id" { type = uuid }
  primary_key { columns = [column.id] }
}
`)).To(Succeed())

		Expect(scalarOf(ctx, db, "SELECT confrelid::regclass::text FROM pg_constraint WHERE conname = 'entries_user_id_fkey'")).To(Equal("users"))
		Expect(scalarOf(ctx, db, "SELECT url FROM entries WHERE user_id IS NULL")).To(Equal("https://example.test"))
	})

	// Tables that reference each other make the planner add every foreign key last, apart from the
	// rest of its table's changes.
	It("widens a primary key and adds a foreign key to a table the same apply creates, among tables that reference each other", func(ctx SpecContext) {
		mustExecAll(ctx, db,
			"CREATE TABLE entries (url text PRIMARY KEY)",
			"INSERT INTO entries VALUES ('https://example.test')")

		Expect(apply(ctx, `schema "public" {}
table "entries" {
  schema = schema.public
  column "url" { type = text }
  column "org_id" {
    type    = integer
    default = 1
  }
  column "user_id" {
    type = uuid
    null = true
  }
  primary_key { columns = [column.org_id, column.url] }
  foreign_key "entries_user_id_fkey" {
    columns     = [column.user_id]
    ref_columns = [table.users.column.id]
    on_delete   = SET_NULL
  }
}
table "orgs" {
  schema = schema.public
  column "id" { type = integer }
  column "owner_id" {
    type = uuid
    null = true
  }
  primary_key { columns = [column.id] }
  foreign_key "orgs_owner_id_fkey" {
    columns     = [column.owner_id]
    ref_columns = [table.users.column.id]
  }
}
table "users" {
  schema = schema.public
  column "id" { type = uuid }
  column "org_id" { type = integer }
  primary_key { columns = [column.id] }
  foreign_key "users_org_id_fkey" {
    columns     = [column.org_id]
    ref_columns = [table.orgs.column.id]
  }
}
`)).To(Succeed())

		Expect(scalarOf(ctx, db, "SELECT confrelid::regclass::text FROM pg_constraint WHERE conname = 'entries_user_id_fkey'")).To(Equal("users"))
		Expect(scalarOf(ctx, db, "SELECT string_agg(a.attname, ',' ORDER BY k.ord) FROM pg_constraint c CROSS JOIN unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord) JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum WHERE c.conname = 'entries_pkey'")).To(Equal("org_id,url"))
		Expect(scalarOf(ctx, db, "SELECT org_id || ' ' || url FROM entries")).To(Equal("1 https://example.test"))
	})

	It("widens a unique index by a column the same apply adds", func(ctx SpecContext) {
		mustExecAll(ctx, db,
			"CREATE TABLE runs (id integer PRIMARY KEY, name text NOT NULL)",
			"CREATE UNIQUE INDEX runs_unique ON runs (name)",
			"INSERT INTO runs VALUES (1, 'first')")

		Expect(apply(ctx, `schema "public" {}
table "runs" {
  schema = schema.public
  column "id" { type = integer }
  column "name" { type = text }
  column "org_id" {
    type    = integer
    default = 1
  }
  primary_key { columns = [column.id] }
  index "runs_unique" {
    unique  = true
    columns = [column.org_id, column.name]
  }
}
`)).To(Succeed())

		Expect(scalarOf(ctx, db, "SELECT indexdef FROM pg_indexes WHERE indexname = 'runs_unique'")).To(ContainSubstring("(org_id, name)"))
		Expect(scalarOf(ctx, db, "SELECT org_id || ' ' || name FROM runs")).To(Equal("1 first"))
	})

	It("widens a primary key and an index by a column the same apply adds, with a foreign key to a table it creates", func(ctx SpecContext) {
		mustExecAll(ctx, db,
			"CREATE TABLE pulls (provider text, number bigint, updated_at timestamptz, PRIMARY KEY (provider, number))",
			"CREATE INDEX pulls_updated_at ON pulls (updated_at)",
			"INSERT INTO pulls VALUES ('github', 7, now())")

		Expect(apply(ctx, `schema "public" {}
table "pulls" {
  schema = schema.public
  column "provider" { type = text }
  column "number" { type = bigint }
  column "updated_at" {
    type = timestamptz
    null = true
  }
  column "org_id" {
    type    = integer
    default = 1
  }
  column "user_id" {
    type = uuid
    null = true
  }
  primary_key { columns = [column.org_id, column.provider, column.number] }
  index "pulls_updated_at" { columns = [column.org_id, column.updated_at] }
  index "pulls_owner_idx" { columns = [column.org_id, column.user_id] }
  foreign_key "pulls_user_id_fkey" {
    columns     = [column.user_id]
    ref_columns = [table.users.column.id]
    on_delete   = SET_NULL
  }
}
table "users" {
  schema = schema.public
  column "id" { type = uuid }
  primary_key { columns = [column.id] }
}
`)).To(Succeed())

		Expect(scalarOf(ctx, db, "SELECT indexdef FROM pg_indexes WHERE indexname = 'pulls_updated_at'")).To(ContainSubstring("(org_id, updated_at)"))
		Expect(scalarOf(ctx, db, "SELECT indexdef FROM pg_indexes WHERE indexname = 'pulls_owner_idx'")).To(ContainSubstring("(org_id, user_id)"))
		Expect(scalarOf(ctx, db, "SELECT confrelid::regclass::text FROM pg_constraint WHERE conname = 'pulls_user_id_fkey'")).To(Equal("users"))
		Expect(scalarOf(ctx, db, "SELECT org_id || ' ' || provider || ' ' || number FROM pulls")).To(Equal("1 github 7"))
	})
})
