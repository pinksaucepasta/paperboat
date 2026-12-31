package db

import (
	"context"
	"database/sql/driver"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// A request made with an API token or by a connected agent is let into a team by its own approval, not by its person's
// company sign-in (paperboat.team_member_sso_ok). That question is asked deep inside SQL functions, so every transaction of
// such a request says who asks, in the setting paperboat.credential. It is local to the transaction: a connection behind a
// transaction pooler serves somebody else next. A statement outside a transaction gets one of its own.

type credentialKey struct{}

// WithCredential says that ctx is a request account made with the API token, or by the agent, id.
func WithCredential(ctx context.Context, account, id string) context.Context {
	return context.WithValue(ctx, credentialKey{}, account+" "+id)
}

// Credential is the account and the token or agent that made the request, empty for a person's own.
func Credential(ctx context.Context) string {
	credential, _ := ctx.Value(credentialKey{}).(string)
	return credential
}

// credentialSetup is the statement that tells a transaction of ctx its credential, empty when there is none. SET LOCAL takes
// no snapshot, so a serializable transaction still takes its own with its first statement.
func credentialSetup(ctx context.Context) string {
	credential := Credential(ctx)
	if credential == "" {
		return ""
	}
	return "SET LOCAL paperboat.credential TO '" + strings.ReplaceAll(strings.ReplaceAll(credential, "\x00", ""), "'", "''") + "'"
}

// asCredential runs one statement of the pool in a transaction that knows the request's credential.
func (p *Pool) asCredential(ctx context.Context, run func(pgx.Tx) error) error {
	tx, err := p.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	if err = run(tx); err != nil {
		_ = rollbackFailedTx(tx)
		return err
	}
	return tx.Commit(ctx)
}

func (p *Pool) queryAsCredential(ctx context.Context, sql string, args []any) (pgx.Rows, error) {
	tx, err := p.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		_ = rollbackFailedTx(tx)
		return nil, err
	}
	return &credentialRows{Rows: rows, ctx: ctx, tx: tx}, nil
}

// credentialRows ends its transaction when the rows end, as rows of the pool give their connection back.
type credentialRows struct {
	pgx.Rows
	ctx    context.Context
	tx     pgx.Tx
	closed bool
	err    error
}

func (r *credentialRows) Next() bool {
	more := r.Rows.Next()
	if !more {
		r.Close()
	}
	return more
}

func (r *credentialRows) Close() {
	r.Rows.Close()
	if r.closed {
		return
	}
	r.closed = true
	if r.Rows.Err() != nil {
		_ = rollbackFailedTx(r.tx)
		return
	}
	r.err = r.tx.Commit(r.ctx)
}

func (r *credentialRows) Err() error {
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.err
}

// The same for database/sql.

func (c sentOnceConn) alone() bool { return c.Conn.Conn().PgConn().TxStatus() == 'I' }

func (c sentOnceConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, options)
	if setup := credentialSetup(ctx); err == nil && setup != "" {
		if _, err = c.Conn.Conn().Exec(ctx, setup); err != nil {
			_ = tx.Rollback()
			return nil, sentOnce(ctx, true, err)
		}
	}
	return tx, err
}

func (c sentOnceConn) begin(ctx context.Context, setup string) error {
	_, err := c.Conn.Conn().Exec(ctx, "begin; "+setup)
	return err
}

// end commits what begin began, or rolls it back when a statement in it failed. It does not end with the request: the
// connection goes back to the pool.
func (c sentOnceConn) end(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	_, err := c.Conn.Conn().Exec(ctx, "commit")
	return err
}

type credentialDriverRows struct {
	*stdlib.Rows
	end func() error
}

func (r credentialDriverRows) Close() error {
	err := r.Rows.Close()
	if ended := r.end(); err == nil {
		err = ended
	}
	return err
}
