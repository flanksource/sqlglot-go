//go:build integration

package workflow

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostgreSQL table properties in saved plans", func() {
	It("reviews the rewrite warning and applies the saved bundle twice without reopening it", func(ctx SpecContext) {
		db := newPostgres(ctx)
		execAll(ctx, db, `CREATE TABLE nodes (id integer PRIMARY KEY, parent_id integer NOT NULL CONSTRAINT parent REFERENCES nodes(id))`,
			`INSERT INTO nodes VALUES (1, 1)`)
		const hcl = `schema "public" {}
table "nodes" {
  schema = schema.public
  unlogged = true
  storage_params { fillfactor = 77 }
  column "id" { type = integer }
  column "parent_id" { type = integer }
  primary_key { columns = [column.id] }
  foreign_key "parent" {
    columns = [column.parent_id]
    ref_columns = [column.id]
    deferrable = INITIALLY_DEFERRED
  }
}`
		opts := Options{Dialect: "postgres", Schema: "public", Source: Source{Kind: "bundle", Files: []File{{Path: "schema.hcl", Content: hcl}}}}
		plan, err := Plan(ctx, db, opts)
		Expect(err).NotTo(HaveOccurred())
		review, err := Review(plan.Artifact, opts.Dialect, opts.Schema)
		Expect(err).NotTo(HaveOccurred())
		Expect(review.Warnings).To(ContainElement(ContainSubstring("ACCESS EXCLUSIVE")))
		request := ApplyOptions{Dialect: opts.Dialect, Schema: opts.Schema, Artifact: review.Artifact, Acks: review.Acks}
		_, err = Apply(ctx, db, request)
		Expect(err).NotTo(HaveOccurred())
		const row = `SELECT c.relfilenode::text FROM pg_class c JOIN nodes n ON n.tableoid = c.oid WHERE n.id = 1`
		file := scalarString(ctx, db, row)
		_, err = Apply(ctx, db, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(scalarString(ctx, db, row)).To(Equal(file))
		next, err := Plan(ctx, db, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(next.Changes).To(BeEmpty())
		Expect(next.Warnings).To(BeEmpty())
	})
})
