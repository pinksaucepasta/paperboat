package db

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// restartProxy stands between the server and the test database and plays a database restart: outage drops every
// connection and refuses new ones for a while; cutAfter forwards the next message containing its bytes and then
// cuts that connection before the answer comes back, so the write landed but the client cannot know it. It drops cancel
// requests: pgx sends one on a new connection when the old one breaks, and it would end the cut write if that still ran.
type restartProxy struct {
	target, addr string
	mu           sync.Mutex
	listener     net.Listener
	conns        map[net.Conn]struct{}
	cutAfter     atomic.Pointer[[]byte]
	landed       atomic.Pointer[chan struct{}] // closed once the server has answered the cut message
}

// cancelRequest starts a PostgreSQL CancelRequest: length 16, code 80877102.
var cancelRequest = []byte("\x00\x00\x00\x10\x04\xd2\x16\x2e")

// commitMessage is pgx's COMMIT: a simple-protocol Query message ('Q', length 11, "commit\0").
var commitMessage = []byte("Q\x00\x00\x00\x0bcommit\x00")

func startRestartProxy(t *testing.T, target string) *restartProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &restartProxy{target: target, addr: listener.Addr().String(), listener: listener, conns: map[net.Conn]struct{}{}}
	go p.serve(listener)
	t.Cleanup(func() { p.closeAll(); _ = p.currentListener().Close() })
	return p
}

func (p *restartProxy) currentListener() net.Listener {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.listener
}

func (p *restartProxy) serve(listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		go p.pipe(client)
	}
}

func (p *restartProxy) track(conns ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range conns {
		p.conns[conn] = struct{}{}
	}
}

func (p *restartProxy) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for conn := range p.conns {
		_ = conn.Close()
		delete(p.conns, conn)
	}
}

func (p *restartProxy) pipe(client net.Conn) {
	server, err := net.Dial("tcp", p.target)
	if err != nil {
		_ = client.Close()
		return
	}
	p.track(client, server)
	closeBoth := func() { _ = client.Close(); _ = server.Close() }
	answered := make(chan struct{})
	go func() { defer close(answered); _, _ = io.Copy(client, server); closeBoth() }()
	defer closeBoth()
	buf := make([]byte, 64<<10)
	for {
		n, err := client.Read(buf)
		if bytes.HasPrefix(buf[:n], cancelRequest) {
			return
		}
		if n > 0 {
			marker := p.cutAfter.Load()
			cut := marker != nil && bytes.Contains(buf[:n], *marker) && p.cutAfter.CompareAndSwap(marker, nil)
			if cut {
				_ = client.Close() // before COMMIT goes out, so its answer can never be copied back
			}
			if _, werr := server.Write(buf[:n]); werr != nil {
				return
			}
			if cut {
				<-answered // the copy ends when the server's answer meets the closed client; the server commits before it answers
				close(*p.landed.Load())
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// cutOn cuts the next connection that sends marker: the client loses the connection before the server gets the message.
func (p *restartProxy) cutOn(marker []byte) {
	landed := make(chan struct{})
	p.landed.Store(&landed)
	p.cutAfter.Store(&marker)
}

// awaitLanded waits until the server has answered the message cutOn cut. How long that takes is the database's business: a
// fixed wait read too early when the commit was slow.
func (p *restartProxy) awaitLanded(t *testing.T) {
	t.Helper()
	select {
	case <-*p.landed.Load():
	case <-time.After(30 * time.Second):
		t.Fatal("the server never answered the cut message")
	}
}

// outage drops every connection and refuses new ones (connection refused) for d, as a restarting server does.
func (p *restartProxy) outage(t *testing.T, d time.Duration) {
	p.mu.Lock()
	_ = p.listener.Close()
	p.mu.Unlock()
	p.closeAll()
	time.AfterFunc(d, func() {
		listener, err := net.Listen("tcp", p.addr)
		if err != nil {
			t.Errorf("reopen proxy listener: %v", err)
			return
		}
		p.mu.Lock()
		p.listener = listener
		p.mu.Unlock()
		go p.serve(listener)
	})
}

// openBehindRestartProxy opens a DB whose connections all pass through a restartProxy, and a probe table.
func openBehindRestartProxy(t *testing.T) (*DB, *restartProxy, string) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	proxy := startRestartProxy(t, net.JoinHostPort(u.Hostname(), port))
	u.Host = proxy.addr
	query := u.Query()
	query.Set("sslmode", "disable") // the proxy reads the protocol to find COMMIT
	u.RawQuery = query.Encode()
	store, err := Open(config.Database{Driver: "postgres", DSN: u.String()})
	if err != nil {
		t.Fatalf("open through the proxy: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	table := fmt.Sprintf("public.ride_out_probe_%d", time.Now().UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := store.Pool().Exec(ctx, `CREATE TABLE `+table+` (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, attempt int NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = store.Pool().Exec(context.Background(), `DROP TABLE IF EXISTS `+table) })
	return store, proxy, table
}

func countRows(t *testing.T, store *DB, table string) int {
	t.Helper()
	var n int
	if err := store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// (a) A read waits out a restart: one sent while the server is down succeeds once it is back, through the pool,
// database/sql and a read-only snapshot, and a read whose backend is killed under it is replayed.
func TestReadRidesOutDatabaseRestartOnPostgres(t *testing.T) {
	store, proxy, _ := openBehindRestartProxy(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for name, read := range map[string]func() error{
		"pool": func() error { var one int; return store.Pool().QueryRow(ctx, `SELECT 1`).Scan(&one) },
		"sql":  func() error { var one int; return store.SQL().QueryRowContext(ctx, `SELECT 1`).Scan(&one) },
		"snapshot": func() error {
			return store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *Tx) error {
				var one int
				return tx.QueryRow(ctx, `SELECT 1`).Scan(&one)
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := read(); err != nil {
				t.Fatal(err)
			}
			// Every pooled connection is idle longer than pgx's ping threshold by the time a restarted server answers.
			time.Sleep(1100 * time.Millisecond)
			proxy.outage(t, 1500*time.Millisecond)
			start := time.Now()
			if err := read(); err != nil {
				t.Fatalf("read during a 1.5 s restart: %v", err)
			}
			if waited := time.Since(start); waited < time.Second {
				t.Fatalf("read answered after %v, before the server was back", waited)
			}
		})
	}

	t.Run("backend killed mid-read", func(t *testing.T) {
		attempts := 0
		err := store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *Tx) error {
			attempts++
			var pid int
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				return err
			}
			if attempts == 1 {
				if _, err := store.Direct().Exec(ctx, `SELECT pg_terminate_backend($1)`, pid); err != nil {
					return fmt.Errorf("terminate: %w", err)
				}
			}
			var one int
			return tx.QueryRow(ctx, `SELECT 1`).Scan(&one)
		})
		if err != nil || attempts != 2 {
			t.Fatalf("read whose backend was killed: attempts=%d err=%v, want a replay that succeeds", attempts, err)
		}
	})

	t.Run("stale connections dropped after the first loss", func(t *testing.T) {
		held := make([]func(), 0, 3)
		for range 3 { // three pooled connections, used just now
			conn, err := store.Pool().Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, `SELECT 1`); err != nil {
				t.Fatal(err)
			}
			held = append(held, conn.Release)
		}
		for _, release := range held {
			release()
		}
		proxy.outage(t, time.Second)
		_, _ = store.Pool().Exec(ctx, `SELECT 1`) // may fail: sent on a dead connection, outcome unknown
		var one int
		if err := store.Pool().QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
			t.Fatalf("the next read after a lost connection: %v (stale pooled connections were reused)", err)
		}
	})
}

// (b) A transaction whose connection breaks before COMMIT is replayed from its start and commits exactly once.
func TestTransactionReplayedWholeAfterLostConnectionOnPostgres(t *testing.T) {
	store, proxy, table := openBehindRestartProxy(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for name, run := range map[string]func(func(context.Context, *Tx) error) error{
		"InTx":              func(fn func(context.Context, *Tx) error) error { return store.InTx(ctx, fn) },
		"InReadCommittedTx": func(fn func(context.Context, *Tx) error) error { return store.InReadCommittedTx(ctx, fn) },
		"InTxUnderSessionLock": func(fn func(context.Context, *Tx) error) error {
			return store.InTxUnderSessionLock(ctx, "ride-out-test", 1, fn)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := store.Pool().Exec(ctx, `DELETE FROM `+table); err != nil {
				t.Fatal(err)
			}
			attempts := 0
			err := run(func(ctx context.Context, tx *Tx) error {
				attempts++
				if _, err := tx.Exec(ctx, `INSERT INTO `+table+` (attempt) VALUES ($1)`, attempts); err != nil {
					return err
				}
				if attempts == 1 {
					proxy.outage(t, 700*time.Millisecond)
				}
				_, err := tx.Exec(ctx, `SELECT 1`)
				return err
			})
			if err != nil || attempts != 2 {
				t.Fatalf("transaction across a restart: attempts=%d err=%v, want one replay that commits", attempts, err)
			}
			var n, attempt int
			if err := store.Pool().QueryRow(ctx, `SELECT count(*), max(attempt) FROM `+table).Scan(&n, &attempt); err != nil || n != 1 || attempt != 2 {
				t.Fatalf("rows=%d attempt=%d err=%v, want only the replay's row", n, attempt, err)
			}
		})
	}
}

// (c) A COMMIT, or a single write, whose answer is lost may have committed: it is returned as an error and never
// sent again.
func TestCommitThatMayHaveLandedIsNotReplayedOnPostgres(t *testing.T) {
	store, proxy, table := openBehindRestartProxy(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// A slow write is still running when the client gives up: it lands all the same.
	if _, err := store.Pool().Exec(ctx, `ALTER TABLE `+table+` ADD CHECK (pg_sleep(0.3)::text IS NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	proxy.cutOn(commitMessage)
	err := store.InTx(ctx, func(ctx context.Context, tx *Tx) error {
		attempts++
		_, err := tx.Exec(ctx, `INSERT INTO `+table+` (attempt) VALUES ($1)`, attempts)
		return err
	})
	if !errors.Is(err, errCommitUnknown) || attempts != 1 {
		t.Fatalf("commit with a lost answer: attempts=%d err=%v, want one attempt and errCommitUnknown", attempts, err)
	}
	proxy.awaitLanded(t)
	if n := countRows(t, store, table); n != 1 {
		t.Fatalf("rows=%d, want the one the cut commit wrote", n)
	}

	// A write without arguments goes out as a simple query; pgx then claims "conn closed", safe to retry.
	proxy.cutOn([]byte(`VALUES (77)`))
	if _, err := store.Pool().Exec(ctx, `INSERT INTO `+table+` (attempt) VALUES (77)`); err == nil {
		t.Fatal("a write whose answer was lost reported success")
	}
	proxy.awaitLanded(t)
	var n int
	if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE attempt = 77`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows of the cut write=%d err=%v, want exactly the one that landed", n, err)
	}
}

// A network-looking error from other work inside a transaction, while its connection is still open, is not a lost
// connection: the transaction is not replayed for it.
func TestNetworkErrorOnOpenConnectionIsNotReplayedOnPostgres(t *testing.T) {
	store := openTransactionFailureTestDB(t)
	attempts := 0
	err := store.InTx(context.Background(), func(ctx context.Context, tx *Tx) error {
		attempts++
		return fmt.Errorf("read a request body: %w", io.ErrUnexpectedEOF)
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) || attempts != 1 {
		t.Fatalf("attempts=%d err=%v, want one attempt and the callback's error", attempts, err)
	}
}

// database/sql re-runs a statement on another connection when the driver says driver.ErrBadConn, and pgx says so
// after a no-argument statement was sent: a write whose answer is lost must still exist exactly once.
func TestSQLWriteWithLostAnswerIsNotResentOnPostgres(t *testing.T) {
	store, proxy, table := openBehindRestartProxy(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	proxy.cutOn([]byte(`VALUES (88)`))
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO `+table+` (attempt) VALUES (88)`); err == nil {
		t.Fatal("a database/sql write whose answer was lost reported success")
	}
	proxy.awaitLanded(t)
	var n int
	if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE attempt = 88`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows of the cut database/sql write=%d err=%v, want exactly the one that landed", n, err)
	}
}

// A context that ends between database/sql's own check and pgx's send makes pgx refuse to send and call that safe to
// retry, which its database/sql driver reports as a bad connection. The caller gets the context's error, not a lost
// database. Raw is past database/sql's check, so a cancelled context lands in that window every time.
func TestSQLStatementAfterContextEndedIsNotALostConnectionOnPostgres(t *testing.T) {
	store := openTransactionFailureTestDB(t)
	conn, err := store.SQL().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	const statement = `SELECT $1::bigint`
	args := []driver.NamedValue{{Ordinal: 1, Value: int64(1)}}
	exec := func(ctx context.Context) func(any) error {
		return func(dc any) error {
			_, err := dc.(driver.ExecerContext).ExecContext(ctx, statement, args)
			return err
		}
	}
	query := func(ctx context.Context) func(any) error {
		return func(dc any) error {
			rows, err := dc.(driver.QueryerContext).QueryContext(ctx, statement, args)
			if err != nil {
				return err
			}
			return rows.Close()
		}
	}
	for name, run := range map[string]func(context.Context) func(any) error{"exec": exec, "query": query} {
		t.Run(name, func(t *testing.T) {
			// The statement is described and cached first, as in a loop that has run it before.
			if err := conn.Raw(run(context.Background())); err != nil {
				t.Fatal(err)
			}
			if err := conn.Raw(run(cancelled)); !errors.Is(err, context.Canceled) || errors.Is(err, ErrConnectionLost) {
				t.Fatalf("err=%v, want context.Canceled and no lost connection", err)
			}
		})
	}
}
