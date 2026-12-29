package plugins

import "context"

// limitedDB is DB for a plugin with restricted files. The queries get the original context,
// because hooks use what is in it.
type limitedDB struct {
	source *DB
	limits *limiter
}

func (d *limitedDB) Query(ctx context.Context, query string, args []any) ([]*limitedEntity, error) {
	records, err := d.source.Query(unlimitedContext(ctx), query, unlimitedList(args))
	return d.limits.entities(records), err
}

func (d *limitedDB) Exec(ctx context.Context, query string, args []any) (*limitedResult, error) {
	result, err := d.source.Exec(unlimitedContext(ctx), query, unlimitedList(args))
	if err != nil {
		return nil, err
	}

	return &limitedResult{result}, nil
}

func (d *limitedDB) Create(ctx context.Context, schemaName string, value map[string]any) (*limitedEntity, error) {
	record, err := d.source.Create(unlimitedContext(ctx), schemaName, unlimitedMap(value))
	return d.limits.entity(record), err
}

func (d *limitedDB) Builder(schemaName string) (*limitedBuilder, error) {
	builder, err := d.source.Builder(schemaName)
	if err != nil {
		return nil, err
	}

	return &limitedBuilder{builder, d.limits}, nil
}

func (d *limitedDB) Tx(ctx context.Context) (*limitedDB, error) {
	tx, err := d.source.Tx(unlimitedContext(ctx))
	if err != nil {
		return nil, err
	}

	return &limitedDB{tx, d.limits}, nil
}

func (d *limitedDB) Commit() error   { return d.source.Commit() }
func (d *limitedDB) Rollback() error { return d.source.Rollback() }

type limitedBuilder struct {
	source *Builder
	limits *limiter
}

func (b *limitedBuilder) Create(ctx context.Context, value map[string]any) (*limitedEntity, error) {
	record, err := b.source.Create(unlimitedContext(ctx), unlimitedMap(value))
	return b.limits.entity(record), err
}

func (b *limitedBuilder) Where(predicates ...map[string]any) (*limitedBuilder, error) {
	for _, predicate := range predicates {
		unlimitedMap(predicate)
	}
	_, err := b.source.Where(predicates...)

	return b, err
}

func (b *limitedBuilder) Limit(limit uint) *limitedBuilder {
	b.source.Limit(limit)
	return b
}

func (b *limitedBuilder) Offset(offset uint) *limitedBuilder {
	b.source.Offset(offset)
	return b
}

func (b *limitedBuilder) Select(fields []string) *limitedBuilder {
	b.source.Select(fields)
	return b
}

func (b *limitedBuilder) Count(ctx context.Context) (int, error) {
	return b.source.Count(unlimitedContext(ctx))
}

func (b *limitedBuilder) Get(ctx context.Context) ([]*limitedEntity, error) {
	records, err := b.source.Get(unlimitedContext(ctx))
	return b.limits.entities(records), err
}

func (b *limitedBuilder) First(ctx context.Context) (*limitedEntity, error) {
	record, err := b.source.First(unlimitedContext(ctx))
	return b.limits.entity(record), err
}

func (b *limitedBuilder) Only(ctx context.Context) (*limitedEntity, error) {
	record, err := b.source.Only(unlimitedContext(ctx))
	return b.limits.entity(record), err
}

func (b *limitedBuilder) Update(ctx context.Context, value map[string]any) ([]*limitedEntity, error) {
	records, err := b.source.Update(unlimitedContext(ctx), unlimitedMap(value))
	return b.limits.entities(records), err
}

func (b *limitedBuilder) Delete(ctx context.Context) (int, error) {
	return b.source.Delete(unlimitedContext(ctx))
}
