package schemaservice

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
)

type SchemasExport struct {
	Schemas *[]string `json:"schemas"`
}

func (ss *SchemaService) Export(c fs.Context, schemasExport *SchemasExport) (any, error) {
	if schemasExport.Schemas == nil || len(*schemasExport.Schemas) == 0 {
		return nil, errors.BadRequest("schemas is required")
	}

	store := ss.store()
	schemasIsNotExist := make([]string, 0)
	for _, sc := range *schemasExport.Schemas {
		exists := false
		if checkSchemaName(sc) == nil {
			var err error
			if exists, err = store.Has(c, sc); err != nil {
				return nil, errors.InternalServerError().Wrap(err)
			}
		}
		if !exists {
			schemasIsNotExist = append(schemasIsNotExist, sc)
		}
	}
	if len(schemasIsNotExist) > 0 {
		return nil, errors.NotFound("schemas %s is not exist", strings.Join(schemasIsNotExist, ", "))
	}

	// Create a buffer to write our archive to
	buffer := new(bytes.Buffer)
	// Create a new zip archive
	zipWriter := zip.NewWriter(buffer)
	for _, schema := range *schemasExport.Schemas {
		data, err := store.Read(c, schema)
		if err != nil {
			return nil, err
		}

		// Create a zip entry for the file
		zipFile, err := zipWriter.Create(schema + ".json")
		if err != nil {
			return nil, err
		}

		// Write the file content to the zip entry
		_, err = zipFile.Write(data)
		if err != nil {
			return nil, err
		}
	}
	// Make sure to check the error on Close
	if err := zipWriter.Close(); err != nil {
		return nil, err
	}

	// Set the headers
	header := make(http.Header)
	header.Set("Content-Type", "application/zip")
	header.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", "schemas.zip"))

	return &fs.HTTPResponse{
		StatusCode: http.StatusOK,
		Header:     header,
		Stream:     buffer,
	}, nil
}
