package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/zyaochen/jarvis/internal/board"
)

// cmdBoard serves the read-only board on a loopback address until ^C.
func cmdBoard(ctx context.Context, args []string) error {
	fs := newFlags("board")
	addr := fs.String("addr", "127.0.0.1:7878", "loopback address to listen on")
	if err := fs.Parse(args); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("the board shows your tasks and memory; it only listens on loopback, not %s", host)
	}
	srv := &http.Server{Addr: *addr, Handler: board.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(shutdown) //nolint:errcheck // exiting anyway
	}()
	fmt.Printf("Jarvis board: http://%s/  (read-only; ^C to stop)\n", *addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
