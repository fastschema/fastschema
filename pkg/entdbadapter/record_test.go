package entdbadapter

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noteRecorder stores an activity for every mutation of a role.
type noteRecorder struct {
	client    db.Client
	mutations []*db.RecordedMutation
	existing  []int // the roles in the transaction when Record is called
	err       error
	running   int // the mutations that have begun and not ended
	begun     []int
}

func (r *noteRecorder) Begin(m *db.RecordedMutation) func() {
	r.running++
	r.begun = append(r.begun, len(m.Originals))
	return func() { r.running-- }
}

func (r *noteRecorder) Records(s *schema.Schema, _ db.MutationAction) bool { return s.Name == "role" }

func (r *noteRecorder) Record(ctx context.Context, tx db.Client, m *db.RecordedMutation) error {
	if db.TxFromContext(ctx) != tx || !tx.IsTx() {
		return errors.New("the context must have the transaction")
	}
	if r.running != 1 {
		return errors.New("the mutation must have begun")
	}
	count, err := db.Builder[*fs.Role](tx).Count(ctx)
	if err != nil {
		return err
	}
	r.mutations, r.existing = append(r.mutations, m), append(r.existing, count)
	if _, err := db.Create[*fs.Activity](ctx, tx, entity.New().Set("action", string(m.Action))); err != nil {
		return err
	}
	return r.err
}

func (r *noteRecorder) notes(t *testing.T) []string {
	t.Helper()
	notes, err := db.Builder[*fs.Activity](r.client).Order("id").Get(t.Context())
	require.NoError(t, err)
	return utils.Map(notes, func(note *fs.Activity) string { return note.Action })
}

func newRecorderClient(t *testing.T, softDeletes bool) (*noteRecorder, *db.Hooks) {
	t.Helper()
	recorder := &noteRecorder{}
	hooks := &db.Hooks{Recorders: []db.MutationRecorder{recorder}}
	client, err := NewClient(&db.Config{
		Driver: "sqlite", Name: filepath.Join(t.TempDir(), "test.db"), MigrationDir: t.TempDir(),
		UseSoftDeletes: softDeletes, Hooks: func() *db.Hooks { return hooks },
	}, utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	recorder.client = client
	return recorder, hooks
}

func createRole(ctx context.Context, client db.Client, name string) error {
	_, err := db.Create[*fs.Role](ctx, client, entity.New().Set("name", name))
	return err
}

func TestRecorder(t *testing.T) {
	for name, softDeletes := range map[string]bool{"delete": false, "soft delete": true} {
		t.Run(name, func(t *testing.T) {
			r, hooks := newRecorderClient(t, softDeletes)
			ctx, hookCalls := t.Context(), 0
			// The hooks run after the transaction of the recorder, as without a recorder.
			hooks.PostDBCreate = append(hooks.PostDBCreate, func(ctx context.Context, s *schema.Schema, _ *entity.Entity, _ any) error {
				if s.Name == "role" {
					hookCalls++
					assert.Nil(t, db.TxFromContext(ctx))
					assert.Len(t, r.notes(t), 1)
				}
				return nil
			})
			require.NoError(t, createRole(ctx, r.client, "one"))
			assert.Equal(t, 1, hookCalls)
			assert.NotNil(t, r.mutations[0].ID)
			assert.Equal(t, "one", r.mutations[0].Data.Get("name"))

			hooks.PostDBCreate = nil
			require.NoError(t, createRole(ctx, r.client, "two"))
			roles := utils.Must(r.client.Model("role"))
			affected, err := roles.Mutation().Where(db.EQ("name", "one")).Update(ctx, entity.New().Set("name", "new"))
			require.NoError(t, err)
			assert.Equal(t, 1, affected)
			assert.Equal(t, "one", r.mutations[2].Originals[0].Get("name"))

			affected, err = roles.Mutation().Where(db.EQ("name", "new")).Delete(ctx)
			require.NoError(t, err)
			assert.Equal(t, 1, affected)
			require.Len(t, r.mutations, 4, "a soft delete is not an update")
			assert.Equal(t, "new", r.mutations[3].Originals[0].Get("name"))
			assert.Equal(t, []int{1, 2, 2, 2}, r.existing, "the record is there until it is deleted")
			assert.Equal(t, []string{"create", "create", "update", "delete"}, r.notes(t))

			affected, err = roles.Mutation().Where(db.EQ("name", "new")).Delete(ctx)
			require.NoError(t, err)
			assert.Zero(t, affected)
			assert.Len(t, r.notes(t), 4, "nothing was deleted")
			assert.Equal(t, []int{0, 0, 1, 1, 0}, r.begun)
			assert.Zero(t, r.running)
		})
	}
}

func TestRecorderErrorUndoesMutation(t *testing.T) {
	r, _ := newRecorderClient(t, false)
	ctx := t.Context()
	require.NoError(t, createRole(ctx, r.client, "one"))
	roles := utils.Must(r.client.Model("role"))
	names := func() []string {
		found, err := db.Builder[*fs.Role](r.client).Get(ctx)
		require.NoError(t, err)
		return utils.Map(found, func(role *fs.Role) string { return role.Name })
	}

	r.err = errors.New("no space left")
	require.ErrorIs(t, createRole(ctx, r.client, "two"), r.err)
	_, err := roles.Mutation().Where(db.EQ("name", "one")).Update(ctx, entity.New().Set("name", "new"))
	require.ErrorIs(t, err, r.err)
	_, err = roles.Mutation().Where(db.EQ("name", "one")).Delete(ctx)
	require.ErrorIs(t, err, r.err)

	// The caller may go on with its transaction after an error.
	require.NoError(t, db.WithTx(r.client, ctx, func(tx db.Client) error {
		require.ErrorIs(t, createRole(ctx, tx, "three"), r.err)
		r.err = nil
		return createRole(ctx, tx, "four")
	}))
	assert.ElementsMatch(t, []string{"one", "four"}, names())
	assert.Len(t, r.notes(t), 2)
	assert.Zero(t, r.running)
}

func TestRecorderInTransaction(t *testing.T) {
	r, _ := newRecorderClient(t, false)
	errRollback := errors.New("rollback")
	require.ErrorIs(t, db.WithTx(r.client, t.Context(), func(tx db.Client) error {
		require.NoError(t, createRole(t.Context(), tx, "one"))
		return errRollback
	}), errRollback)
	assert.Len(t, r.mutations, 1)
	assert.Empty(t, r.notes(t))

	committed := false
	require.NoError(t, db.WithTx(r.client, t.Context(), func(tx db.Client) error {
		require.NoError(t, createRole(t.Context(), tx, "one"))
		db.AfterCommit(db.ContextWithTx(t.Context(), tx), func() { committed = true })
		assert.False(t, committed)
		return nil
	}))
	assert.True(t, committed)
	assert.Len(t, r.notes(t), 1)
}

// A schema without timestamps cannot have deleted records.
func TestQueryWithoutTimestampsAndSoftDeletes(t *testing.T) {
	r, _ := newRecorderClient(t, true)
	count, err := db.Builder[*fs.WebhookDelivery](r.client).Count(t.Context())
	require.NoError(t, err)
	assert.Zero(t, count)
	deliveries, err := db.Builder[*fs.WebhookDelivery](r.client).Get(t.Context())
	require.NoError(t, err)
	assert.Empty(t, deliveries)
}

// A hook can limit a mutation to other records, such as those of a tenant.
func TestRecorderAfterHookChangesPredicates(t *testing.T) {
	for name, softDeletes := range map[string]bool{"delete": false, "soft delete": true} {
		t.Run(name, func(t *testing.T) {
			r, hooks := newRecorderClient(t, softDeletes)
			for _, role := range []string{"one", "two"} {
				require.NoError(t, createRole(t.Context(), r.client, role))
			}
			limit := func(predicates *[]*db.Predicate) { *predicates = append(*predicates, db.EQ("name", "one")) }
			hooks.PreDBUpdate = []db.PreDBUpdate{
				func(_ context.Context, _ *schema.Schema, predicates *[]*db.Predicate, _ *entity.Entity) error {
					limit(predicates)
					return nil
				},
			}
			hooks.PreDBDelete = []db.PreDBDelete{
				func(_ context.Context, _ *schema.Schema, predicates *[]*db.Predicate) error {
					limit(predicates)
					return nil
				},
			}
			roles := utils.Must(r.client.Model("role"))
			_, err := roles.Mutation().Update(t.Context(), entity.New().Set("description", "new"))
			require.NoError(t, err)
			_, err = roles.Mutation().Delete(t.Context())
			require.NoError(t, err)
			require.Len(t, r.mutations, 4)
			for _, mutation := range r.mutations[2:] {
				require.Len(t, mutation.Originals, 1, mutation.Action)
				assert.Equal(t, "one", mutation.Originals[0].Get("name"))
			}
		})
	}
}
