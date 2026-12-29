package contentservice

import (
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/fastschema/fastschema/schema"
	fileservice "github.com/fastschema/fastschema/services/file"
)

// isRootUser checks if the given entity is a root user by checking if any of their roles have Root: true
func isRootUser(e *entity.Entity) bool {
	if e == nil {
		return false
	}

	rolesValue := e.Get("roles")
	if rolesValue == nil {
		return false
	}

	roles, ok := rolesValue.([]*entity.Entity)
	if !ok {
		return false
	}

	for _, role := range roles {
		if root, ok := role.Get("root").(bool); ok && root {
			return true
		}
	}

	return false
}

func (cs *ContentService) Delete(c fs.Context, _ any) (any, error) {
	schemaName := c.Arg("schema")
	model, err := cs.model(schemaName)
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}
	if err := cs.checkWrite(c, model.Schema(), nil); err != nil {
		return nil, err
	}

	idValue, err := parseIDArg(model.Schema(), c.Arg("id"))
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}
	if _, err := cs.expectVersion(c, model.Schema(), idValue, nil); err != nil {
		return nil, err
	}

	primaryKeyName := model.Schema().PrimaryKeyName()
	query := model.Query(db.EQ(primaryKeyName, idValue))
	// For users, we need to select roles to check if they are root users
	if schemaName == "user" {
		query = query.Select("roles")
	}

	record, err := query.Only(c)
	if err != nil {
		return nil, queryError(err)
	}

	// Check if trying to delete a root user
	if schemaName == "user" && isRootUser(record) {
		return nil, errors.BadRequest("Cannot delete root user.")
	}
	if err := cs.checkDelete(c, model.Schema(), record); err != nil {
		return nil, err
	}

	if _, err := model.Mutation().Where(db.EQ(primaryKeyName, idValue)).Delete(c); err != nil {
		if answer := cs.versionError(c, model.Schema(), err); answer != nil {
			return nil, answer
		}
		return nil, errors.BadRequest().Wrap(err)
	}

	if err := cs.deleteFileContent(c, model.Schema(), record); err != nil {
		return nil, err
	}

	return entity.New(idValue), nil
}

func (cs *ContentService) BulkDelete(c fs.Context, _ any) (int, error) {
	schemaName := c.Arg("schema")
	model, err := cs.model(schemaName)
	if err != nil {
		return 0, errors.BadRequest(err.Error())
	}
	if err := cs.checkWrite(c, model.Schema(), nil); err != nil {
		return 0, err
	}
	if err := cs.refuseBase(c, model.Schema()); err != nil {
		return 0, err
	}

	predicates, err := db.CreatePredicatesFromFilterObject(
		cs.DB().SchemaBuilder(),
		model.Schema(),
		c.Arg("filter"),
	)
	if err != nil {
		return 0, errors.BadRequest(err.Error())
	}

	// The number of changed records tells which ones match.
	access := relationaccess.New(c, cs.DB().SchemaBuilder())
	if err := access.Predicates(model.Schema(), predicates...); err != nil {
		return 0, err
	}

	query := model.Query(predicates...)
	// For users, we need to select roles to check if they are root users
	if schemaName == "user" {
		query = query.Select("roles")
	}

	records, err := query.Get(c)
	if err != nil {
		return 0, errors.BadRequest().Wrap(err)
	}

	if len(records) == 0 {
		return 0, nil
	}
	if err := cs.checkDelete(c, model.Schema(), records...); err != nil {
		return 0, err
	}

	primaryKeyName := model.Schema().PrimaryKeyName()
	ids := make([]any, 0, len(records))
	for _, record := range records {
		// Check if trying to delete a root user
		if schemaName == "user" && isRootUser(record) {
			return 0, errors.BadRequest("Cannot delete root user.")
		}
		ids = append(ids, record.ID())
	}

	recordDelete, err := model.Mutation().
		Where(db.In(primaryKeyName, ids)).
		Delete(c)
	if err != nil {
		if answer := cs.versionError(c, model.Schema(), err); answer != nil {
			return 0, answer
		}
		return 0, errors.InternalServerError().Wrap(err)
	}

	if err := cs.deleteFileContent(c, model.Schema(), records...); err != nil {
		return 0, err
	}

	return recordDelete, nil
}

// deleteFileContent deletes the content of deleted file records. It would stay
// available at its URL otherwise.
func (cs *ContentService) deleteFileContent(c fs.Context, s *schema.Schema, records ...*entity.Entity) error {
	if s.Name != "file" {
		return nil
	}

	files := make([]*fs.File, 0, len(records))
	for _, record := range records {
		files = append(files, &fs.File{Disk: record.GetString("disk"), Path: record.GetString("path")})
	}

	err := fileservice.DeleteContent(c, cs.Disk, files)
	// The thumbnails must not stay if the content of a file cannot be deleted.
	if failed := cs.files.DeleteThumbnails(c, files); err == nil {
		err = failed
	}

	return err
}
