package pane

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCompanion is a pane-owning process stand-in speaking the real wire
// protocol over a real unix socket, so the client is exercised end to end
// rather than through a mock of itself.
type fakeCompanion struct {
	t       *testing.T
	socket  string
	ln      net.Listener
	handler func(companionRequest) companionResponse

	mu       sync.Mutex
	requests []companionRequest
}

func newFakeCompanion(t *testing.T, handler func(companionRequest) companionResponse) *fakeCompanion {
	t.Helper()
	// A unix socket path is length-limited, so keep it short rather than nesting
	// under a long test temp dir.
	dir, err := os.MkdirTemp("", "nmpane")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	socket := filepath.Join(dir, "c.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("cannot listen on a unix socket here: %v", err)
	}
	f := &fakeCompanion{t: t, socket: socket, ln: ln, handler: handler}
	t.Cleanup(func() { _ = ln.Close() })

	go f.serve()
	return f
}

func (f *fakeCompanion) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err != nil {
				return
			}
			var req companionRequest
			if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &req); err != nil {
				return
			}
			f.mu.Lock()
			f.requests = append(f.requests, req)
			f.mu.Unlock()

			resp := f.handler(req)
			payload, _ := json.Marshal(resp)
			_, _ = conn.Write(append(payload, '\n'))
		}()
	}
}

func (f *fakeCompanion) seen() []companionRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]companionRequest, len(f.requests))
	copy(out, f.requests)
	return out
}

func TestCompanionOpensAndClosesAPane(t *testing.T) {
	tty := openTestTTY(t)
	fake := newFakeCompanion(t, func(req companionRequest) companionResponse {
		if req.Method == MethodOpenPane {
			return companionResponse{PaneID: "%9", TTY: tty}
		}
		return companionResponse{}
	})

	c := NewCompanion(fake.socket)
	if err := c.Probe(); err != nil {
		t.Fatalf("Probe: %v", err)
	}

	session, err := c.Open(context.Background(), Request{
		RunID: "run-7", Phase: "review", Agent: "codex", Launch: 3,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if session.ID != "%9" || session.TTYPath != tty {
		t.Fatalf("unexpected session %+v", session)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	seen := fake.seen()
	if len(seen) != 2 {
		t.Fatalf("companion saw %d requests, want open then close: %+v", len(seen), seen)
	}
	open := seen[0]
	if open.Method != MethodOpenPane || open.RunID != "run-7" || open.Phase != "review" ||
		open.Agent != "codex" || open.Launch != 3 {
		t.Fatalf("open request = %+v, want the phase label verbatim", open)
	}
	if seen[1].Method != MethodClosePane || seen[1].PaneID != "%9" {
		t.Fatalf("close request = %+v, want the pane it opened", seen[1])
	}
}

// The request must be enough to title a window and nothing more: a companion is
// an external process.
func TestCompanionRequestCarriesNoSensitivePayload(t *testing.T) {
	fake := newFakeCompanion(t, func(companionRequest) companionResponse {
		return companionResponse{Error: "not today"}
	})
	c := NewCompanion(fake.socket)
	_, _ = c.Open(context.Background(), Request{RunID: "run-1", Phase: "review", Agent: "codex"})

	seen := fake.seen()
	if len(seen) != 1 {
		t.Fatalf("want one request, got %+v", seen)
	}
	payload, err := json.Marshal(seen[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"prompt", "diff", "cwd", "token", "path", "secret"} {
		if strings.Contains(strings.ToLower(string(payload)), forbidden) {
			t.Fatalf("request %s must not carry %q", payload, forbidden)
		}
	}
}

func TestCompanionRefusalsAreConcrete(t *testing.T) {
	t.Run("companion says no", func(t *testing.T) {
		fake := newFakeCompanion(t, func(companionRequest) companionResponse {
			return companionResponse{Error: "no display available"}
		})
		_, err := NewCompanion(fake.socket).Open(context.Background(), Request{Phase: "review"})
		if err == nil || !strings.Contains(err.Error(), "no display available") {
			t.Fatalf("the companion's own reason must survive, got %v", err)
		}
	})

	t.Run("companion answers with garbage", func(t *testing.T) {
		dir, err := os.MkdirTemp("", "nmpane")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		socket := filepath.Join(dir, "c.sock")
		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Skipf("cannot listen on a unix socket here: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = conn.Write([]byte("this is not json\n"))
		}()

		_, err = NewCompanion(socket).Open(context.Background(), Request{Phase: "review"})
		if err == nil || !strings.Contains(err.Error(), "not valid JSON") {
			t.Fatalf("a garbage answer must refuse concretely, got %v", err)
		}
	})

	t.Run("companion hangs up without answering", func(t *testing.T) {
		dir, err := os.MkdirTemp("", "nmpane")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		socket := filepath.Join(dir, "c.sock")
		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Skipf("cannot listen on a unix socket here: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}()

		_, err = NewCompanion(socket).Open(context.Background(), Request{Phase: "review"})
		if err == nil || !strings.Contains(err.Error(), "no answer") {
			t.Fatalf("a silent companion must refuse concretely, got %v", err)
		}
	})
}

func TestCompanionProbeRefusesAnAbsentOrWrongSocket(t *testing.T) {
	dir := t.TempDir()

	t.Run("missing", func(t *testing.T) {
		err := NewCompanion(filepath.Join(dir, "absent.sock")).Probe()
		if err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("want a missing-socket refusal, got %v", err)
		}
	})

	t.Run("not a socket", func(t *testing.T) {
		regular := filepath.Join(dir, "regular")
		if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := NewCompanion(regular).Probe()
		if err == nil || !strings.Contains(err.Error(), "not a socket") {
			t.Fatalf("want a not-a-socket refusal, got %v", err)
		}
	})

	t.Run("unconfigured", func(t *testing.T) {
		if err := NewCompanion("").Probe(); err == nil {
			t.Fatal("an unconfigured companion must refuse")
		}
	})
}

// A wedged companion must refuse promptly. With no headless fallback, a hang
// here would be indistinguishable from a hung agent.
func TestCompanionExchangeIsBounded(t *testing.T) {
	dir, err := os.MkdirTemp("", "nmpane")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "c.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("cannot listen on a unix socket here: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		// Accept and never answer.
		time.Sleep(2 * time.Minute)
		_ = conn.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := NewCompanion(socket).Open(ctx, Request{Phase: "review"})
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a wedged companion must refuse")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the companion exchange is unbounded; a wedged companion would stall the pipeline")
	}
}

var _ = errors.New
