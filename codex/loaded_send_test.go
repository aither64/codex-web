package codex

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestLoadedSendStaysOnAdmittedConnection(t *testing.T) {
	for _, scenario := range []string{"unloaded", "disconnected", "replaced", "lost reply"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var connections, resumes, writes, received atomic.Int32
			var unloaded atomic.Bool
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
					reply := map[string]any{"id": req["id"]}
					switch req["method"] {
					case "thread/turns/list":
						reply["result"] = map[string]any{"data": []any{}}
					case "thread/read":
						reply["result"] = map[string]any{"thread": map[string]any{
							"id": "warm", "status": map[string]any{"type": "idle"},
						}}
					case "thread/resume":
						resumes.Add(1)
						return errors.New("unexpected loaded send resume")
					case "turn/start":
						writes.Add(1)
						if unloaded.Load() {
							reply["error"] = map[string]any{"code": -32600, "message": "thread not found: warm"}
							break
						}
						received.Add(1)
						if scenario == "lost reply" {
							return nil
						}
						reply["result"] = map[string]any{"turn": map[string]any{"id": "turn"}}
					default:
						return fmt.Errorf("unexpected loaded send RPC %v", req["method"])
					}
					if err := writeObject(conn, reply); err != nil {
						return nil
					}
				}
			})
			var c *Client
			intervened := false
			c = NewWithOptions(socket, ClientOptions{DeliveryObserver: func(event DeliveryEvent) {
				if event.Stage != "rpc:thread/read" || event.ClientUserMessageID != "original" || event.Failed {
					return
				}
				intervened = true
				switch scenario {
				case "unloaded":
					unloaded.Store(true)
				case "disconnected", "replaced":
					c.connectionMu.Lock()
					connection, generation := c.connection, c.generation
					c.connectionMu.Unlock()
					c.markDisconnected(connection, generation, errors.New("fixture disconnected after final loaded read"))
					if scenario == "replaced" {
						// Another authorized operation restored the connection.
						if err := c.Ensure(ctx); err != nil {
							t.Error(err)
						}
					}
				}
			}})
			defer c.Close()
			if err := c.Ensure(ctx); err != nil {
				t.Fatal(err)
			}
			guard := c.LoadedSendContext("warm")
			receipt, err := c.SendWithOptions(guard(ctx), "warm", "original text", "original", "action", TurnOptions{})
			if !intervened || err == nil || receipt.TurnID != "" || resumes.Load() != 0 {
				t.Fatalf("guard escaped after final loaded read: intervened %v, receipt %+v, err %v, resumes %d",
					intervened, receipt, err, resumes.Load())
			}
			var wantConnections, wantWrites, wantReceived int32 = 1, 0, 0
			switch scenario {
			case "replaced":
				wantConnections = 2
			case "unloaded":
				wantWrites = 1 // The native loaded-handle lookup refuses before accepting input.
			case "lost reply":
				wantWrites, wantReceived = 1, 1
				var unknown *UnknownSendOutcomeError
				if !errors.As(err, &unknown) {
					t.Fatalf("lost response was not held: %v", err)
				}
				_, err = c.SendWithOptions(guard(ctx), "warm", "original text", "original", "action", TurnOptions{})
				if err == nil {
					t.Fatal("lost response unexpectedly accepted on disconnected generation")
				}
			}
			if connections.Load() != wantConnections || writes.Load() != wantWrites || received.Load() != wantReceived {
				t.Fatalf("connections/writes/accepted inputs = %d/%d/%d, want %d/%d/%d",
					connections.Load(), writes.Load(), received.Load(), wantConnections, wantWrites, wantReceived)
			}
		})
	}
}
