package schemaservice

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/schema"
)

const maxImportSize = 5 * 1024 * 1024

func (ss *SchemaService) Import(c fs.Context, _ any) (fs.Map, error) {
	files, err := c.Files()
	if err != nil {
		return nil, err
	}

	// check if total files size > 5MB
	totalSize := uint64(0)
	for _, file := range files {
		totalSize += file.Size
	}
	if totalSize > maxImportSize {
		return nil, errors.BadRequest("total files size should be less than 5MB")
	}

	newSchemas := map[string]*schema.Schema{}
	for _, file := range files {
		s := &schema.Schema{}
		data, err := io.ReadAll(file.Reader)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, s); err != nil {
			return nil, errors.BadRequest("could not read file '%s': %s", file.Name, err.Error())
		}
		s.IsJunctionSchema = false
		if err := checkSchemaName(s.Name); err != nil {
			return nil, err
		}
		if _, ok := newSchemas[s.Name]; ok {
			return nil, errors.BadRequest("schema '%s' is defined in two files", s.Name)
		}
		if err := s.ValidateRules(); err != nil {
			return nil, invalidSchemaError(err)
		}
		newSchemas[s.Name] = s
	}

	ss.mu.Lock()
	defer ss.mu.Unlock()
	if err := ss.finishRollback(c); err != nil {
		return nil, err
	}

	for name, s := range newSchemas {
		if err := ss.checkWriteAccess(c, nil, s, nil, nil); err != nil {
			return nil, err
		}
		if err := ss.checkVersionKeys(c, s); err != nil {
			return nil, err
		}
		if exists, err := ss.store().Has(c, name); err != nil {
			return nil, errors.InternalServerError().Wrap(err)
		} else if exists {
			return nil, errors.BadRequest("schema already exists in current system")
		}
	}

	withVersions := []*schema.Schema{}
	for _, s := range newSchemas {
		hasVersions, err := ss.setVersionKeys(c, s)
		if err != nil {
			return nil, err
		}
		if hasVersions {
			withVersions = append(withVersions, s)
		}
	}

	if err := ss.change(c, func(draft schemastore.Draft) error {
		if err := saveSchemas(draft, newSchemas); err != nil {
			return err
		}

		// Report mistakes of the files, such as unknown target schemas.
		if err := ss.checkImport(newSchemas); err != nil {
			return err
		}

		// Existing schemas get the fields for the relations of the new ones.
		changed := map[string]*schema.Schema{}
		for _, s := range newSchemas {
			if err := ss.addBackReferences(s, newSchemas, changed); err != nil {
				return err
			}
		}

		return saveSchemas(draft, changed)
	}); err != nil {
		return nil, err
	}

	for _, s := range withVersions {
		warnAboutOldVersions(c, s)
	}
	WarnInvalidDefaults(c.Logger(), ss.app.DB(), slices.Collect(maps.Values(newSchemas))...)

	return fs.Map{"message": "Schema imported"}, nil
}

// checkImport validates the new schemas and that the targets of their relations
// are known.
func (ss *SchemaService) checkImport(newSchemas map[string]*schema.Schema) error {
	for _, s := range newSchemas {
		if err := s.Clone().Init(false); err != nil {
			return fmt.Errorf("schema '%s': %w", s.Name, err)
		}

		for _, field := range s.Fields {
			if !field.Type.IsRelationType() || field.Type.IsFileType() {
				continue
			}

			_, isNew := newSchemas[field.Relation.TargetSchemaName]
			if _, err := ss.app.SchemaBuilder().Schema(field.Relation.TargetSchemaName); err != nil && !isNew {
				return schema.NewRelationNodeError(s, field)
			}
		}
	}

	return nil
}
