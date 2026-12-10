package migrate

import (
	"testing"
	"testing/fstest"

	"ariga.io/atlas/sql/postgres"
	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/database/migrate/security"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

func TestLoadHCLSeparatesAtlasAndSecurityBlocks(t *testing.T) {
	filesystem := fstest.MapFS{"migrations/schema.hcl": &fstest.MapFile{Data: []byte(`
schema "public" {}

table "connections" {
  schema = schema.public
  column "id" { type = text }
}
table "profiles" {
  schema = schema.public
  column "id" { type = text }
}

role "base" { external = true }
role "reader" {
  comment   = "Query reader"
  member_of = [role.base]
}
permission {
  for_each   = [table.connections, table.profiles]
  for        = each.value
  to         = role.reader
  privileges = [SELECT]
}
permission {
  for        = table.connections.column.id
  to         = PUBLIC
  privileges = [SELECT]
  grantable  = true
}
`)}}
	loaded, err := loadHCL(hclSource{FS: filesystem, Dir: "migrations"})
	require.NoError(t, err)
	parser, spec := loaded.Parser, loaded.Security
	require.Len(t, spec.Roles, 2)
	assert.Equal(t, []string{"base"}, spec.Roles[1].MemberOf)
	require.Len(t, spec.Permissions, 3)
	assert.Equal(t, "table:public.connections", spec.Permissions[0].Target)
	assert.Equal(t, "table:public.profiles", spec.Permissions[1].Target)
	assert.Equal(t, "column:public.connections.id", spec.Permissions[2].Target)
	assert.Equal(t, "PUBLIC", spec.Permissions[2].Grantee)

	realm := &schema.Realm{}
	require.NoError(t, postgres.EvalHCL.Eval(parser, realm, nil), "filtered document must remain valid Atlas HCL")
	require.Len(t, realm.Schemas, 1)
	assert.Len(t, realm.Schemas[0].Tables, 2)
}

func TestLoadHCLUsesSharedVariables(t *testing.T) {
	filesystem := fstest.MapFS{"schema.hcl": &fstest.MapFile{Data: []byte(`
variable "role_comment" { type = string }
variable "can_grant" { type = bool }
schema "public" {}
table "items" {
  schema = schema.public
  column "id" { type = text }
}
role "reader" { comment = var.role_comment }
permission {
  for = table.items
  to = role.reader
  privileges = [SELECT]
  grantable = var.can_grant
}
`)}}
	input := map[string]cty.Value{
		"role_comment": cty.StringVal("from input"),
		"can_grant":    cty.True,
	}
	loaded, err := loadHCL(hclSource{FS: filesystem, Dir: ".", Input: input})
	require.NoError(t, err)
	parser, spec := loaded.Parser, loaded.Security
	require.NotNil(t, spec.Roles[0].Comment)
	assert.Equal(t, "from input", *spec.Roles[0].Comment)
	assert.True(t, spec.Permissions[0].Grantable)
	realm := &schema.Realm{}
	require.NoError(t, postgres.EvalHCL.Eval(parser, realm, input))
}

func TestLoadHCLDecodesStarDatabaseAndPartialPermissions(t *testing.T) {
	filesystem := fstest.MapFS{"schema.hcl": &fstest.MapFile{Data: []byte(`
schema "public" {}
table "items" {
  schema = schema.public
  column "id" { type = text }
}
role "reader" {
  partial = true
  login   = true
}
permission {
  for        = table["*"]
  to         = role.reader
  privileges = ["*"]
  default    = true
}
permission {
  for        = sequence["*"]
  to         = role.reader
  privileges = [USAGE]
  partial    = true
}
permission {
  for        = database
  to         = role.reader
  privileges = [CONNECT, TEMPORARY]
}
`)}}
	loaded, err := loadHCL(hclSource{FS: filesystem, Dir: "."})
	require.NoError(t, err)
	assert.Equal(t, []security.Role{{Name: "reader", Partial: true, Attributes: map[string]bool{"login": true}}}, loaded.Security.Roles)
	assert.Equal(t, []security.Permission{
		{Grantee: "reader", Target: "table:public.*", Privileges: []string{"*"}, Default: true},
		{Grantee: "reader", Target: "sequence:public.*", Privileges: []string{"USAGE"}, Partial: true},
		{Grantee: "reader", Target: "database", Privileges: []string{"CONNECT", "TEMPORARY"}},
	}, loaded.Security.Permissions)
	assert.Equal(t, security.Objects{Tables: []string{"items"}}, loaded.Declared)
	assert.Equal(t, "table:tenant.*", loaded.securityRequest("postgres", "tenant").Spec.Permissions[0].Target)
}

func TestLoadHCLRejectsExternalRoleWithAttributes(t *testing.T) {
	filesystem := fstest.MapFS{"schema.hcl": &fstest.MapFile{Data: []byte(`
schema "public" {}
role "base" {
  external = true
  login    = true
}
`)}}
	_, err := loadHCL(hclSource{FS: filesystem, Dir: "."})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `role "base" is external`)
}

func TestLoadHCLRejectsUnsupportedPermissionTarget(t *testing.T) {
	filesystem := fstest.MapFS{"schema.hcl": &fstest.MapFile{Data: []byte(`
schema "public" {}
role "reader" {}
permission {
  for = "view:public.summary"
  to = role.reader
  privileges = [SELECT]
}
`)}}
	_, err := loadHCL(hclSource{FS: filesystem, Dir: "."})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported permission target kind")
}
