package codex

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type readyReadHistoryTrap struct{ calls int }

func (p *readyReadHistoryTrap) Request(context.Context, string, any, any) error {
	p.calls++
	return errors.New("unexpected history pool read")
}

func TestReadyReadScopeDoesNotConnectOrMutate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var connections, reads, writes atomic.Int32
	socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
		defer conn.CloseNow()
		connections.Add(1)
		if err := handshake(conn); err != nil {
			return err
		}
		for {
			req, err := readObject(conn)
			if err != nil {
				return nil
			}
			if req["method"] != "thread/read" {
				writes.Add(1)
				return fmt.Errorf("unexpected RPC %v", req["method"])
			}
			reads.Add(1)
			if err := writeObject(conn, map[string]any{"id": req["id"], "result": map[string]any{
				"thread": map[string]any{"id": "thread", "cwd": "/fixture"},
			}}); err != nil {
				return err
			}
		}
	})
	pool := &readyReadHistoryTrap{}
	c := NewWithOptions(socket, ClientOptions{HistoryReader: pool})
	defer c.Close()
	unready := c.ReadyReadContext()
	if err := c.VerifyThread(unready(ctx), "thread", "/fixture"); err == nil || connections.Load() != 0 {
		t.Fatalf("unready lookup: %v, %d connections", err, connections.Load())
	}
	if err := c.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	scope := c.ReadyReadContext()
	if err := c.VerifyThread(scope(ctx), "thread", "/fixture"); err != nil {
		t.Fatal(err)
	}
	if err := c.historyRequest(scope(ctx), "thread/read", nil, nil); err != nil || pool.calls != 0 {
		t.Fatalf("bound History left the ready generation: %v, %d pool requests", err, pool.calls)
	}
	for _, method := range []string{"thread/resume", "turn/start", "turn/steer", "thread/settings/update", "turn/interrupt"} {
		if err := c.Request(scope(ctx), method, nil, nil); err == nil {
			t.Fatalf("allowed %s", method)
		}
	}
	if _, err := c.Send(scope(ctx), "thread", "not a send", "request", ""); err == nil {
		t.Fatal("allowed SDK Send under a read scope")
	}
	c.connectionMu.Lock()
	connection, generation := c.connection, c.generation
	c.connectionMu.Unlock()
	c.markDisconnected(connection, generation, errors.New("fixture connection changed"))
	connection.CloseNow()
	if err := c.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyThread(scope(ctx), "thread", "/fixture"); err == nil {
		t.Fatal("a replacement connection satisfied the old scope")
	}
	if err := c.VerifyThread(c.ReadyReadContext()(ctx), "thread", "/fixture"); err != nil {
		t.Fatal(err)
	}
	if connections.Load() != 2 || reads.Load() != 3 || writes.Load() != 0 {
		t.Fatalf("connections/reads/writes = %d/%d/%d", connections.Load(), reads.Load(), writes.Load())
	}
}

func TestOrdinaryPreparedSteerLedgerCompatibility(t *testing.T) {
	for _, sqlite := range []bool{false, true} {
		t.Run(fmt.Sprint("sqlite=", sqlite), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var mutations, resumes atomic.Int32
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				defer conn.CloseNow()
				if err := handshake(conn); err != nil {
					return err
				}
				for {
					req, err := readObject(conn)
					if err != nil {
						return nil
					}
					result := map[string]any{}
					switch req["method"] {
					case "thread/resume":
						resumes.Add(1)
					case "thread/turns/list":
						result["data"] = []any{map[string]any{"id": "replacement", "status": "inProgress"}}
					case "turn/steer":
						params, _ := req["params"].(map[string]any)
						if params["expectedTurnId"] != "replacement" || params["clientUserMessageId"] != "original" {
							t.Error("legacy issue changed the expected target or identity")
						}
						mutations.Add(1)
						result["turnId"] = "replacement"
					default:
						return fmt.Errorf("unexpected RPC %v", req["method"])
					}
					if err := writeObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
						return err
					}
				}
			})
			dir := t.TempDir()
			options := ClientOptions{SubmissionLedgerPath: filepath.Join(dir, "attempts.json")}
			if sqlite {
				options.SubmissionDatabasePath = filepath.Join(dir, "attempts.sqlite")
			}
			c := NewWithOptions(socket, options)
			t.Cleanup(c.Close)
			if err := c.PrepareSend("thread", "text", "original", "", true); err != nil {
				t.Fatal(err)
			}
			if err := c.PrepareSend("thread", "scoped text", "scoped", "archive:fixture", true); err != nil {
				t.Fatal(err)
			}
			c.Close()
			c = NewWithOptions(socket, options)
			defer c.Close()
			guard := c.ReadyReadContext()
			if receipt, found, err := c.ReconcileSend(guard(ctx), "thread", "text", "original", ""); err != nil || found || receipt.TurnID != "" {
				t.Fatalf("prepared lookup: %+v, %t, %v", receipt, found, err)
			}
			if _, found, err := c.ReconcileSend(guard(ctx), "thread", "scoped text", "scoped", ""); err == nil || found {
				t.Fatalf("scoped ID crossed into an ordinary lookup: %t, %v", found, err)
			}
			if err := c.RequireSubmissionAttemptsResolved(ctx, "thread"); err == nil {
				t.Fatal("prepared attempts did not retain the lifecycle hold")
			}
			if mutations.Load() != 0 || resumes.Load() != 0 {
				t.Fatal("lookups reached an execution path")
			}

			// This is the existing explicit legacy path. The ordinary ledger
			// has a Steer mode but no saved native turn ID.
			receipt, err := c.Send(ctx, "thread", "text", "original", "")
			if err != nil || receipt.TurnID != "replacement" || !receipt.Steered || mutations.Load() != 1 {
				t.Fatalf("legacy control did not reach replacement turn: %+v, %v", receipt, err)
			}
		})
	}
}
