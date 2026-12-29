package openapi

import (
	"slices"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/contentversion"
	"github.com/fastschema/fastschema/schema"
)

// removeVersionResources removes the routes for the versions of any schema from the document if
// no schema has versions.
func removeVersionResources(content *fs.Resource, schemas []*schema.Schema) {
	if content == nil || slices.ContainsFunc(schemas, func(s *schema.Schema) bool { return s.Versions != nil }) {
		return
	}
	for _, name := range []string{"versions", "version", "restore", "versions-delete"} {
		content.Remove(name)
	}
}

// addVersionResources adds the routes that only schemas with versions have.
func addVersionResources(group *fs.Resource, id fs.Arg, create, detail any) {
	group.Remove("update")
	group.AddResource("update", nil, &fs.Meta{
		Put:        "/:id",
		Args:       fs.Args{"id": id, "base_version": contentversion.BaseArg},
		Signatures: []any{create, detail},
	})
	group.Remove("delete")
	group.AddResource("delete", nil, &fs.Meta{
		Delete:     "/:id",
		Args:       fs.Args{"id": id, "base_version": contentversion.BaseArg},
		Signatures: []any{nil, IDOnlySchema},
	})
	group.AddResource("versions", nil, &fs.Meta{
		Get:        "/:id/versions",
		Args:       fs.Args{"id": id, "page": contentversion.PageArg, "limit": contentversion.LimitArg},
		Signatures: []any{nil, contentversion.List{}},
	})
	group.AddResource("version", nil, &fs.Meta{
		Get:  "/:id/versions/:number",
		Args: fs.Args{"id": id, "number": contentversion.NumberArg, "compare": contentversion.CompareArg},
	})
	group.AddResource("restore", nil, &fs.Meta{
		Post: "/:id/versions/:number/restore",
		Args: fs.Args{
			"id": id, "number": contentversion.NumberArg, "base_version": contentversion.BaseArg,
			"dry_run": contentversion.DryRunArg, "fields": contentversion.FieldsArg,
		},
		Signatures: []any{nil, contentversion.Restored{}},
	})
	group.AddResource("versions-delete", nil, &fs.Meta{
		Delete:     "/:id/versions",
		Args:       fs.Args{"id": id},
		Signatures: []any{nil, contentversion.Deleted{}},
	})
}
