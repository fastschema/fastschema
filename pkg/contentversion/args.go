package contentversion

import "github.com/fastschema/fastschema/fs"

// The parameters of the routes for versions, for the documentation.
var (
	NumberArg = fs.CreateArg(fs.TypeInt64, "The number of the version")
	BaseArg   = fs.Arg{
		Type:        fs.TypeInt64,
		Description: "The version that the change is based on. The answer is 409 if the record has another one by now",
	}
	CompareArg = fs.Arg{
		Type:        fs.TypeString,
		Description: "Another version or \"current\", to get the differences instead of the data",
	}
	DryRunArg = fs.Arg{Type: fs.TypeBool, Description: "Only tell what would be restored"}
	FieldsArg = fs.Arg{Type: fs.TypeString, Description: "The fields to restore, all by default", Example: "title,body"}
	PageArg   = fs.Arg{Type: fs.TypeUint, Description: "The page number"}
	LimitArg  = fs.Arg{Type: fs.TypeUint, Description: "The number of items per page"}
)
