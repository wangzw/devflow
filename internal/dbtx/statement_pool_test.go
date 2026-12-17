package dbtx

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
)

type recordedPoolCall struct {
	op      string
	query   string
	ctx     context.Context
	doneNil bool
}

type recordingPool struct {
	mu    sync.Mutex
	calls []recordedPoolCall
	err   error
}

func (p *recordingPool) note(op, query string, ctx context.Context) {
	p.mu.Lock()
	p.calls = append(p.calls, recordedPoolCall{
		op:      op,
		query:   query,
		ctx:     ctx,
		doneNil: ctx == nil || ctx.Done() == nil,
	})
	p.mu.Unlock()
}

func (p *recordingPool) recorded() []recordedPoolCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	calls := make([]recordedPoolCall, len(p.calls))
	copy(calls, p.calls)
	return calls
}

func (p *recordingPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	p.note("prepare", query, ctx)
	return nil, p.err
}

func (p *recordingPool) ExecContext(ctx context.Context, query string, _ ...interface{}) (sql.Result, error) {
	p.note("exec", query, ctx)
	return nil, p.err
}

func (p *recordingPool) QueryContext(ctx context.Context, query string, _ ...interface{}) (*sql.Rows, error) {
	p.note("query", query, ctx)
	return nil, p.err
}

func (p *recordingPool) QueryRowContext(ctx context.Context, query string, _ ...interface{}) *sql.Row {
	p.note("query-row", query, ctx)
	return queryRowError(p.err)
}

// TestStatementPoolCanceledBoundaryDoesNotDelegate checks that cancellation at
// the statement boundary fails every operation without calling the inner pool.
func TestStatementPoolCanceledBoundaryDoesNotDelegate(t *testing.T) {
	for _, canceled := range []string{"pool context", "statement context"} {
		t.Run(canceled, func(t *testing.T) {
			poolCtx, poolCancel := context.WithCancel(context.Background())
			defer poolCancel()
			stmtCtx, stmtCancel := context.WithCancel(context.Background())
			defer stmtCancel()
			if canceled == "pool context" {
				poolCancel()
			} else {
				stmtCancel()
			}
			inner := &recordingPool{err: errors.New("inner failure")}
			pool := &statementPool{inner: inner, ctx: poolCtx}

			stmt, prepareErr := pool.PrepareContext(stmtCtx, "SELECT 1")
			if stmt != nil {
				defer func() {
					if closeErr := stmt.Close(); closeErr != nil {
						t.Errorf("close prepared statement: %v", closeErr)
					}
				}()
			}
			if !errors.Is(prepareErr, context.Canceled) {
				t.Errorf("PrepareContext error = %v, want context.Canceled", prepareErr)
			}
			if _, execErr := pool.ExecContext(stmtCtx, "SELECT 1"); !errors.Is(execErr, context.Canceled) {
				t.Errorf("ExecContext error = %v, want context.Canceled", execErr)
			}
			rows, queryErr := pool.QueryContext(stmtCtx, "SELECT 1")
			if rows != nil {
				defer func() {
					if closeErr := rows.Close(); closeErr != nil {
						t.Errorf("close rows: %v", closeErr)
					}
				}()
				if rowsErr := rows.Err(); rowsErr != nil {
					t.Errorf("QueryContext rows error = %v", rowsErr)
				}
			}
			if !errors.Is(queryErr, context.Canceled) {
				t.Errorf("QueryContext error = %v, want context.Canceled", queryErr)
			}
			var value int
			if scanErr := pool.QueryRowContext(stmtCtx, "SELECT 1").Scan(&value); !errors.Is(scanErr, context.Canceled) {
				t.Errorf("QueryRowContext Scan error = %v, want context.Canceled", scanErr)
			}
			if calls := inner.recorded(); len(calls) != 0 {
				t.Errorf("canceled statement boundary delegated to inner pool: %+v", calls)
			}
		})
	}
}

// TestStatementPoolPassesUncancellableContext checks that statements that pass
// the boundary reach the inner pool with a non-cancellable context.
func TestStatementPoolPassesUncancellableContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	inner := &recordingPool{err: errors.New("inner failure")}
	pool := &statementPool{inner: inner, ctx: ctx}

	stmt, prepareErr := pool.PrepareContext(ctx, "SELECT 1")
	if stmt != nil {
		defer func() {
			if closeErr := stmt.Close(); closeErr != nil {
				t.Errorf("close prepared statement: %v", closeErr)
			}
		}()
	}
	if prepareErr == nil {
		t.Error("PrepareContext error = nil, want inner failure")
	}
	if _, execErr := pool.ExecContext(ctx, "SELECT 1"); execErr == nil {
		t.Error("ExecContext error = nil, want inner failure")
	}
	rows, queryErr := pool.QueryContext(ctx, "SELECT 1")
	if rows != nil {
		defer func() {
			if closeErr := rows.Close(); closeErr != nil {
				t.Errorf("close rows: %v", closeErr)
			}
		}()
		if rowsErr := rows.Err(); rowsErr != nil {
			t.Errorf("QueryContext rows error = %v", rowsErr)
		}
	}
	if queryErr == nil {
		t.Error("QueryContext error = nil, want inner failure")
	}
	var value int
	if scanErr := pool.QueryRowContext(ctx, "SELECT 1").Scan(&value); scanErr == nil {
		t.Error("QueryRowContext Scan error = nil, want inner failure")
	}
	cancel()

	calls := inner.recorded()
	if len(calls) != 4 {
		t.Fatalf("inner pool calls = %d, want 4", len(calls))
	}
	wantOps := []string{"prepare", "exec", "query", "query-row"}
	for i, call := range calls {
		if call.op != wantOps[i] || call.query != "SELECT 1" {
			t.Errorf("call %d = %s %q, want %s %q", i, call.op, call.query, wantOps[i], "SELECT 1")
		}
		if !call.doneNil || call.ctx.Err() != nil {
			t.Errorf("%s received a cancellable context: doneNil=%v err=%v", call.op, call.doneNil, call.ctx.Err())
		}
	}
}

// TestStatementPoolNilContext checks that a nil pool context does not panic and
// still runs the statement with an uncancellable context.
func TestStatementPoolNilContext(t *testing.T) {
	inner := &recordingPool{err: errors.New("inner failure")}
	pool := &statementPool{inner: inner}
	if _, err := pool.ExecContext(context.Background(), "SELECT 1"); err == nil {
		t.Error("ExecContext error = nil, want inner failure")
	}
	calls := inner.recorded()
	if len(calls) != 1 {
		t.Fatalf("inner pool calls = %d, want 1", len(calls))
	}
	if calls[0].op != "exec" || calls[0].query != "SELECT 1" {
		t.Errorf("call = %s %q, want exec %q", calls[0].op, calls[0].query, "SELECT 1")
	}
	if !calls[0].doneNil || calls[0].ctx.Err() != nil {
		t.Errorf("ExecContext received a cancellable context: doneNil=%v err=%v", calls[0].doneNil, calls[0].ctx.Err())
	}
}
