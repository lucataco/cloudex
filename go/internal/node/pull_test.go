package node

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// A first install waited up to a minute after the machine image arrived:
// the self-test at start found it still coming, and tried again a minute
// later. A finished pull tells the agent when it turned a caller away, and
// the agent runs the self-test then.
func TestAFinishedPullTellsWhoeverWaited(t *testing.T) {
	dir, err := os.MkdirTemp("", "cxp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var have, fail atomic.Bool
	started, release := make(chan struct{}, 1), make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/json"):
			if !have.Load() {
				http.Error(w, `{"message":"No such image"}`, http.StatusNotFound)
				return
			}
			w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/images/create"):
			started <- struct{}{}
			<-release
			if fail.Load() {
				http.Error(w, `{"message":"no route to the registry"}`, http.StatusInternalServerError)
				return
			}
			w.Write([]byte(`{"status":"Pull complete"}` + "\n"))
		default:
			http.NotFound(w, r)
		}
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	var pulled atomic.Int32
	r := &Runtime{Docker: &Docker{Socket: sock}, OnPulled: func() { pulled.Add(1) }}
	r.image = DefaultImageRepo + ":v1"
	ctx := context.Background()
	// pull runs one pull; with wait, a second caller asks while it runs.
	pull := func(wait bool) error {
		done := make(chan error, 1)
		go func() { done <- r.EnsureImage(ctx) }()
		<-started
		if wait {
			if err := r.EnsureImage(ctx); err == nil || !strings.Contains(err.Error(), "pulling") {
				t.Fatalf("a caller during the pull: %v", err)
			}
		}
		release <- struct{}{}
		return <-done
	}

	// Nobody waited: no news.
	if err := pull(false); err != nil {
		t.Fatal(err)
	}
	if n := pulled.Load(); n != 0 {
		t.Fatalf("a pull nobody waited for: told %d times", n)
	}
	// Somebody waited, and the pull failed: no news either.
	fail.Store(true)
	if err := pull(true); err == nil {
		t.Fatal("a failed pull returned no error")
	}
	if n := pulled.Load(); n != 0 {
		t.Fatalf("a failed pull: told %d times", n)
	}
	// Somebody waited, and it arrived.
	fail.Store(false)
	if err := pull(true); err != nil {
		t.Fatal(err)
	}
	if n := pulled.Load(); n != 1 {
		t.Fatalf("a pull somebody waited for: told %d times", n)
	}
	// The next pull starts with nobody waiting.
	if err := pull(false); err != nil {
		t.Fatal(err)
	}
	// An image already here is no pull at all.
	have.Store(true)
	if err := r.EnsureImage(ctx); err != nil {
		t.Fatal(err)
	}
	if n := pulled.Load(); n != 1 {
		t.Fatalf("afterwards: told %d times", n)
	}
}
