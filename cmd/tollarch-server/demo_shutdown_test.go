package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

type demoShutdownLog struct{ failed, finished atomic.Bool }

func (l *demoShutdownLog) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("usage ledger settlement failed")) {
		l.failed.Store(true)
	}
	if bytes.Contains(p, []byte("path=/v1/chat/completions")) {
		// Make the end of the handler observable even on a fast machine.
		time.Sleep(150 * time.Millisecond)
		l.finished.Store(true)
	}
	return len(p), nil
}

func TestDemoShutdownWithUnfinishedBody(t *testing.T) {
	var log demoShutdownLog
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(previous)
	finished := watchMeterEvents(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	// Both uploads are still blocked when shutdown starts. Expire only
	// the two grace periods, keeping the real sockets and handler drain.
	var waits []time.Duration
	expire := func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		waits = append(waits, d)
		return context.WithTimeout(parent, 0)
	}
	done := make(chan error, 1)
	go func() {
		defer writer.Close()
		done <- runDemoWithTask(ctx, []string{"-listen", "127.0.0.1:0"}, writer, (*demoHistory).keepRunning, expire)
	}()
	scanner := bufio.NewScanner(reader)
	var addr string
	re := regexp.MustCompile(`localhost:[0-9]+`)
	for scanner.Scan() {
		if addr = re.FindString(scanner.Text()); addr != "" {
			break
		}
	}
	go io.Copy(io.Discard, reader)
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	fmt.Fprintf(conn, "POST /mock-idp/token HTTP/1.1\r\nHost: %s\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 100\r\nExpect: 100-continue\r\n\r\n", addr)
	if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || line != "HTTP/1.1 100 Continue\r\n" {
		t.Fatalf("server did not start reading: %q %v", line, err)
	}
	model, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer model.Close()
	model.SetDeadline(time.Now().Add(15 * time.Second))
	fmt.Fprintf(model, "POST /v1/chat/completions HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer pk-bob-demo\r\nContent-Type: application/json\r\nContent-Length: 200\r\nExpect: 100-continue\r\n\r\n", addr)
	if line, err := bufio.NewReader(model).ReadString('\n'); err != nil || line != "HTTP/1.1 100 Continue\r\n" {
		t.Fatalf("model request not started: %q %v", line, err)
	}
	fmt.Fprint(model, `{"stream":true,"model":"tollarch/coding","messages":[`)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		if events := finished(); len(events) != 1 || events[0].Status != "error" {
			t.Errorf("events of one unfinished request: %+v", events)
		}
		if !slices.Equal(waits, []time.Duration{5 * time.Second, 2 * time.Second}) {
			t.Errorf("shutdown timeouts = %v, want 5s then 2s", waits)
		}
		if !log.finished.Load() || log.failed.Load() {
			t.Errorf("handler finished: %t, settlement failed: %t", log.finished.Load(), log.failed.Load())
		}
	case <-time.After(10 * time.Second):
		conn.Close()
		model.Close()
		<-done
		t.Fatal("demo still waiting for the client after ten seconds")
	}
}
