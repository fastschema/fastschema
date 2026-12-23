package entity

import (
	"fmt"

	"github.com/buger/jsonparser"
)

// MarshalJSON implements the json.Marshaler interface.
func (e *Entity) MarshalJSON() ([]byte, error) {
	return e.data.MarshalJSON()
}

// UnmarshalJSON implements the json.Unmarshaler interface.
func (e *Entity) UnmarshalJSON(data []byte) (err error) {
	return jsonparser.ObjectEach(
		data,
		func(keyData []byte, valueData []byte, dataType jsonparser.ValueType, offset int) error {
			if dataType == jsonparser.Object {
				value, err := NewEntityFromJSON(string(valueData))
				if err != nil {
					return err
				}

				e.Set(string(keyData), value)
				return nil
			}

			// Process array data
			if dataType == jsonparser.Array {
				entityValues := []*Entity{}
				nonEntityValues := []any{}
				var itemErr error

				// Process array data
				if _, err := jsonparser.ArrayEach(valueData, func(
					itemValue []byte,
					itemDataType jsonparser.ValueType,
					itemOffset int,
					err error,
				) {
					if itemErr != nil {
						return
					}

					if itemDataType == jsonparser.Object {
						var value *Entity
						if value, itemErr = NewEntityFromJSON(string(itemValue)); itemErr == nil {
							entityValues = append(entityValues, value)
						}
						return
					}

					var value any
					if value, itemErr = UnmarshalJSONValue(data, itemValue, itemDataType, itemOffset); itemErr == nil {
						nonEntityValues = append(nonEntityValues, value)
					}
				}); err != nil {
					return err
				}

				if itemErr != nil {
					return itemErr
				}

				/** Process array data **/
				if len(entityValues) > 0 && len(nonEntityValues) > 0 {
					return fmt.Errorf(
						"cannot mix entities and non-entities in a slice: %s=%v",
						string(keyData),
						string(valueData),
					)
				}

				if len(entityValues) > 0 {
					e.Set(string(keyData), entityValues)
					return nil
				}

				if len(nonEntityValues) > 0 {
					e.Set(string(keyData), nonEntityValues)
					return nil
				}

				// Fallback for empty array
				e.Set(string(keyData), nil)

				/** End process array data **/

				return nil
			}

			value, err := UnmarshalJSONValue(data, valueData, dataType, offset)
			if err != nil {
				return err
			}

			e.Set(string(keyData), value)

			return nil
		},
	)
}
