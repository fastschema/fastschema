package entdbadapter

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
)

// The functions in this file are for services that keep copies of records. They neither run
// hooks nor apply getters, and see soft-deleted records, so the caller must decide what a
// user gets to see.

// lockedLinks is the number of records whose links a statement locks.
const lockedLinks = 100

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

// lockingUnion is a query of several locking ones.
type lockingUnion struct {
	selectors []*sql.Selector
	order     string
}

// LockEach returns a query that locks the rows of each value on MySQL. The function returns the
// query for one of them, which must compare the first columns of an index with single values.
//
// A locking read locks every row that it looks at, also those that do not match. With a list of
// values or a join, the plan can be a scan, for a small table and for many values. Then it waits
// for the transactions that have changed other rows, and MariaDB fails with the error 1020 if one
// of these rows is newer than the snapshot of the transaction.
func LockEach(values []any, query func(value any) *sql.Selector) sql.Querier {
	union := lockingUnion{}
	for _, value := range values {
		union.selectors = append(union.selectors, query(value).ForUpdate())
	}

	return union
}

// Query implements sql.Querier.
func (u lockingUnion) Query() (string, []any) {
	queries, args := make([]string, 0, len(u.selectors)), []any{}
	for _, selector := range u.selectors {
		query, values := selector.Query()
		queries, args = append(queries, "("+query+")"), append(args, values...)
	}

	return strings.Join(queries, " UNION ALL ") + u.order, args
}

// DeleteStored deletes rows by their primary keys and returns their number. On MySQL, it does not
// look at other rows, see LockEach.
func DeleteStored(ctx context.Context, client db.Client, table, key string, ids []any) (int, error) {
	builder := sql.Dialect(client.Dialect())
	if client.Dialect() != dialect.MySQL || len(ids) == 0 {
		return ExecStored(ctx, client, builder.Delete(table).Where(sql.In(key, ids...)))
	}

	// The optimizer scans the table for a long list, and MySQL has no index hint for a delete of
	// one table. The join always goes from the list to the rows.
	return ExecStored(ctx, client, sql.ExprFunc(func(b *sql.Builder) {
		b.WriteString("DELETE t FROM (SELECT ").Arg(ids[0]).WriteString(" AS id")
		for _, id := range ids[1:] {
			b.WriteString(" UNION ALL SELECT ").Arg(id)
		}
		b.WriteString(") AS ids STRAIGHT_JOIN ").Ident(table).WriteString(" AS t ON t.").Ident(key).WriteString(" = ids.id")
	}))
}

// Link is a row of the junction table of a many-to-many relation.
type Link struct {
	RecordID any
	TargetID any
}

// StoredLinks returns the links of records by a many-to-many relation, sorted by their IDs. With
// lock, it locks them on MySQL, see LockEach.
func StoredLinks(
	ctx context.Context,
	client db.Client,
	relation *schema.Relation,
	ids []any,
	lock bool,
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
	linksOf := func(predicate *sql.Predicate) *sql.Selector {
		return builder.Select(table.C(own), table.C(target)).From(table).Where(predicate)
	}
	links := []Link{}
	read := func(querier sql.Querier) error {
		query, args := querier.Query()
		rows, owners, err := queryEntities(ctx, adapter.Driver(), relation.JunctionSchema, ownField, query, args)
		for i, row := range rows {
			links = append(links, Link{RecordID: owners[i], TargetID: row.Get(target)})
		}
		return err
	}
	if !lock || client.Dialect() != dialect.MySQL {
		err := read(linksOf(sql.In(table.C(own), ids...)).OrderBy(table.C(own), table.C(target)))
		return links, err
	}

	for chunk := range slices.Chunk(ids, lockedLinks) {
		union := lockingUnion{order: " ORDER BY 1, 2"}
		for _, id := range chunk {
			union.selectors = append(union.selectors, linksOf(sql.EQ(table.C(own), id)).ForUpdate())
		}
		if err := read(union); err != nil {
			return nil, err
		}
	}

	return links, nil
}
