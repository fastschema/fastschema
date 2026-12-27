package openapi_test

import (
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/openapi"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/ogen-go/ogen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type libraryPage struct{ Lines []string }

type libraryBook struct {
	Pages   []*libraryPage
	Similar []*libraryBook
}

type libraryShelf struct{ Books map[string]libraryBook }

type library struct {
	Shelves []libraryShelf
	Opening struct{ Hour int }
	Closing struct{ Hour int }
}

// A struct in a list or a map can lead to others that nothing else uses.
func TestReferencesAreDefined(t *testing.T) {
	var first []byte
	for range 20 {
		resources := fs.NewResourcesManager()
		resources.Group("api").Add(fs.Get("library", func(fs.Context, any) (*library, error) { return nil, nil }))
		oas, err := openapi.NewSpec(&openapi.OpenAPISpecConfig{Resources: resources})
		require.NoError(t, err)
		for name, fields := range map[string][]string{
			"library":         {"Shelves", "Opening", "Closing"},
			"libraryShelf":    {"Books"},
			"libraryBook":     {"Pages", "Similar"},
			"libraryPage":     {"Lines"},
			"library.Opening": {"Hour"},
			"library.Closing": {"Hour"}, // the same type as the other one
		} {
			if s := oas.Schema(name); assert.NotNil(t, s, name) {
				assert.Equal(t, fields, utils.Map(s.Properties, func(p ogen.Property) string { return p.Name }), name)
			}
		}

		if first == nil {
			first = oas.Spec()
		}
		assert.Equal(t, string(first), string(oas.Spec()))
	}
}
