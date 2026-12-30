package entdbadapter

import (
	"context"
	"errors"
	"fmt"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
)

// The functions in this file are for services that keep copies of records. They neither run
// hooks nor apply getters, and see soft-deleted records, so the caller must decide what a
// user gets to see.

var errNoAdapter = errors.New("client is not an ent adapter")

// QueryStored returns the rows of a query with the values as they are in the database. They
// are converted by the types of the fields of the schema, null values are left out.
func QueryStored(ctx context.Context, client db.Client, s *schema.Schema, query sql.Querier) ([]*entity.Entity, error) {
	adapter, ok := client.(EntAdapter)
	if !ok {
		return nil, errNoAdapter
	}

	statement, args := query.Query()
	records, _, err := queryEntities(ctx, adapter.Driver(), s, nil, statement, args)

	return records, err
}

// ExecStored runs a statement and returns the number of the affected rows.
func ExecStored(ctx context.Context, client db.Client, query sql.Querier) (int, error) {
	adapter, ok := client.(EntAdapter)
	if !ok {
		return 0, errNoAdapter
	}

	statement, args := query.Query()
	result, err := driverExec(adapter.Driver(), ctx, statement, args)
	if err != nil {
		return 0, err
	}
	affected, err := result.RowsAffected()

	return int(affected), err
}

// Link is a row of the junction table of a many-to-many relation.
type Link struct {
	RecordID any
	TargetID any
}

// StoredLinks returns the links of records by a many-to-many relation, sorted by their IDs. The
// caller can change the query, for example to lock the rows.
func StoredLinks(
	ctx context.Context,
	client db.Client,
	relation *schema.Relation,
	ids []any,
	change func(*sql.Selector) *sql.Selector,
) ([]Link, error) {
	adapter, ok := client.(EntAdapter)
	if !ok {
		return nil, errNoAdapter
	}
	edge, err := adapter.NewEdgeSpec(relation, nil)
	if err != nil {
		return nil, err
	}
	if !relation.Type.IsM2M() || relation.JunctionSchema == nil || len(edge.Columns) != 2 {
		return nil, fmt.Errorf("relation %s has no junction table", relation.Name)
	}

	own, target := edge.Columns[0], edge.Columns[1]
	if edge.Inverse {
		own, target = target, own
	}
	ownField := relation.JunctionSchema.Field(own)
	if ownField == nil {
		return nil, fmt.Errorf("column %s of relation %s not found", own, relation.Name)
	}

	builder := sql.Dialect(client.Dialect())
	table := builder.Table(edge.Table)
	query, args := change(builder.Select(table.C(own), table.C(target)).From(table).
		Where(sql.In(table.C(own), ids...)).
		OrderBy(table.C(own), table.C(target))).
		Query()
	rows, owners, err := queryEntities(ctx, adapter.Driver(), relation.JunctionSchema, ownField, query, args)
	if err != nil {
		return nil, err
	}

	links := make([]Link, 0, len(rows))
	for i, row := range rows {
		links = append(links, Link{RecordID: owners[i], TargetID: row.Get(target)})
	}

	return links, nil
}
