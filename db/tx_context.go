package db

import "context"

type txContextKey struct{}

// ContextWithTx returns a context that carries the transaction of a mutation to
// its hooks. A nil transaction hides the one of the parent context.
func ContextWithTx(ctx context.Context, tx Client) context.Context {
	return context.WithValue(ctx, txContextKey{}, tx)
}

// TxFromContext returns the transaction of the mutation a create, update or
// delete hook runs for, or nil if the mutation is not part of a transaction.
//
// Hooks should use it for their own queries. With another client they need a
// second connection while the transaction holds the first one, which blocks
// forever when all connections are held by transactions. They also would not see
// the changes of the transaction, and would not be rolled back with it.
func TxFromContext(ctx context.Context) Client {
	if ctx == nil {
		return nil
	}

	tx, _ := ctx.Value(txContextKey{}).(Client)
	return tx
}
