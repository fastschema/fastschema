package file_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The user can correct a broken rule, so the answer has its message.
func TestUploadBreaksRuleOfFileSchema(t *testing.T) {
	service, server := createFileService(t)
	maxLength := 5
	utils.Must(service.DB().Model("file")).Schema().Field("name").Validation = &schema.FieldValidation{MaxLength: &maxLength}

	mw, body := createFileBody(t)
	require.NoError(t, mw.Close())
	req := httptest.NewRequest("POST", "/file/upload", body)
	req.Header.Add("Content-Type", mw.FormDataContentType())
	resp := utils.Must(server.Test(req))
	response := utils.Must(utils.ReadCloserToString(resp.Body))
	assert.Equal(t, 200, resp.StatusCode)

	result := uploadResponse{}
	require.NoError(t, json.Unmarshal([]byte(response), &result))
	assert.Empty(t, result.Data["success"])
	require.Len(t, result.Data["error"], 1)
	assert.Contains(t, response, `"error":"Name must have at most 5 characters"`)
	assert.Empty(t, storedFiles(t, service.Disk().Root()), "nothing refers to the file")
}
