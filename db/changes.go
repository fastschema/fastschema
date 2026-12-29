package db

// Reverse returns the renames that go back to the names from before the changes, also if
// only some of them were done. The content of a table that keeps its new name would look
// lost.
func (c *Changes) Reverse() *Changes {
	if c == nil {
		return nil
	}

	back := &Changes{Undo: true}
	names := map[string]string{}
	for _, rename := range c.RenameTables {
		names[rename.From] = rename.To
		item := *rename
		item.From, item.To = rename.To, rename.From
		back.RenameTables = append(back.RenameTables, &item)
	}
	for _, rename := range c.RenameFields {
		item := *rename
		item.From, item.To = rename.To, rename.From
		if table, ok := names[rename.SchemaNamespace]; ok {
			item.SchemaNamespace = table
		}
		back.RenameFields = append(back.RenameFields, &item)
	}

	return back
}
