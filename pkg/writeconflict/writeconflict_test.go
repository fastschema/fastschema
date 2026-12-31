package writeconflict_test

import (
	stderrors "errors"
	"fmt"
	"testing"

	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/writeconflict"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
)

func TestError(t *testing.T) {
	changed, noSavepoint := &mysql.MySQLError{Number: 1020, Message: "table"}, &mysql.MySQLError{Number: 1305}
	for _, err := range []error{
		changed,
		&mysql.MySQLError{Number: 1205},
		&mysql.MySQLError{Number: 1213},
		&pgconn.PgError{Code: "40001"},
		&pgconn.PgError{Code: "40P01"},
		fmt.Errorf("the change is not saved: %w", changed),
		fmt.Errorf("error while rolling back savepoint: %w, original error: %w", noSavepoint, changed),
	} {
		answer := writeconflict.Error(err)
		var status *errors.Error
		assert.True(t, errors.As(answer, &status), "%v", err)
		assert.Equal(t, 409, status.Status)
		assert.Equal(t, writeconflict.Message, status.Message)
		assert.ErrorIs(t, answer, err, "the reason can still be found")
	}

	assert.NoError(t, writeconflict.Error(nil))
	for _, err := range []error{
		stderrors.New("other"), noSavepoint, &pgconn.PgError{Code: "23505"}, errors.InternalServerError().Wrap(changed),
	} {
		assert.Same(t, err, writeconflict.Error(err))
	}
}
