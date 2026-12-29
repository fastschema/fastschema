package openapi

import (
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
)

// The answers of the content service, which cannot be imported here.

type versionInfo struct {
	Number       int64      `json:"number"`
	Action       string     `json:"action"`
	Draft        bool       `json:"draft"`
	RestoredFrom int64      `json:"restored_from"`
	ActorID      *uuid.UUID `json:"actor_id"`
	ActorType    string     `json:"actor_type"`
	Size         int64      `json:"size"`
	CreatedAt    *time.Time `json:"created_at"`
}

type versionList struct {
	Total       uint           `json:"total"`
	PerPage     uint           `json:"per_page"`
	CurrentPage uint           `json:"current_page"`
	LastPage    uint           `json:"last_page"`
	Items       []*versionInfo `json:"items"`
}

type skippedField struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

type versionRestored struct {
	Version  int64           `json:"version"`
	Restored []string        `json:"restored"`
	Skipped  []*skippedField `json:"skipped"`
}

type versionsDeleted struct {
	Deleted int `json:"deleted"`
}

// addVersionResources adds the routes that only schemas with versions have.
func addVersionResources(group *fs.Resource, id fs.Arg, create, detail any) {
	number := fs.CreateArg(fs.TypeInt64, "The number of the version")
	base := fs.Arg{
		Type:        fs.TypeInt64,
		Description: "The version that the change is based on. The answer is 409 if the record has another one by now",
	}

	group.Remove("update")
	group.AddResource("update", nil, &fs.Meta{
		Put:        "/:id",
		Args:       fs.Args{"id": id, "base_version": base},
		Signatures: []any{create, detail},
	})
	group.AddResource("versions", nil, &fs.Meta{
		Get: "/:id/versions",
		Args: fs.Args{
			"id":    id,
			"page":  {Type: fs.TypeUint, Description: "The page number"},
			"limit": {Type: fs.TypeUint, Description: "The number of items per page"},
		},
		Signatures: []any{nil, versionList{}},
	})
	group.AddResource("version", nil, &fs.Meta{
		Get: "/:id/versions/:number",
		Args: fs.Args{
			"id": id, "number": number,
			"compare": {Type: fs.TypeString, Description: "Another version or \"current\", to get the differences instead of the data"},
		},
	})
	group.AddResource("restore", nil, &fs.Meta{
		Post: "/:id/versions/:number/restore",
		Args: fs.Args{
			"id": id, "number": number, "base_version": base,
			"dry_run": {Type: fs.TypeBool, Description: "Only tell what would be restored"},
			"fields":  {Type: fs.TypeString, Description: "The fields to restore, all by default", Example: "title,body"},
		},
		Signatures: []any{nil, versionRestored{}},
	})
	group.AddResource("versions-delete", nil, &fs.Meta{
		Delete:     "/:id/versions",
		Args:       fs.Args{"id": id},
		Signatures: []any{nil, versionsDeleted{}},
	})
}
