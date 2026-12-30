package gateway

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/quota"
)

// countQueries puts a proxy before the server of dsn that counts the statements it is sent.
func countQueries(t *testing.T, dsn string) (string, *atomic.Int64) {
	t.Helper()
	server, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	var sent atomic.Int64
	forward := func(client net.Conn) {
		defer client.Close()
		up, err := net.Dial("tcp", server.Host)
		if err != nil {
			return
		}
		defer up.Close()
		go func() { _, _ = io.Copy(client, up); _ = client.Close() }()
		// Every message but the first starts with its type; then comes its length.
		in, head := bufio.NewReader(client), make([]byte, 0, 5)
		for size := 4; ; size = 5 {
			head = head[:size]
			if _, err := io.ReadFull(in, head); err != nil {
				return
			}
			if head[0] == 'E' || head[0] == 'Q' {
				sent.Add(1)
			}
			if _, err := up.Write(head); err != nil {
				return
			}
			if _, err := io.CopyN(up, in, int64(binary.BigEndian.Uint32(head[size-4:]))-4); err != nil {
				return
			}
		}
	}
	go func() {
		for {
			client, err := proxy.Accept()
			if err != nil {
				return
			}
			go forward(client)
		}
	}()
	through := *server
	through.Host = proxy.Addr().String()
	query := through.Query()
	query.Set("sslmode", "disable")
	through.RawQuery = query.Encode()
	return through.String(), &sent
}

// Each query is a round trip, so the pages that list members must not send more for more of them.
func TestPostgresMemberListsSendTheSameQueriesForMoreMembers(t *testing.T) {
	dsn, sent := countQueries(t, postgresTestDSN(t))
	e := postgresFixture(t, dsn)
	now := time.Now().UTC()
	limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.14}}}`, 200)
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", monthly(0, 5_000_000), 200)
	members := 0
	add := func(n int) {
		t.Helper()
		for range n {
			user := fmt.Sprintf("member-%02d", members)
			members++
			if ok, err := e.g.Access.EnsureUser(user, "", "", []string{"eng"}); !ok || err != nil {
				t.Fatal(ok, err)
			}
			limitsRequest(t, e, "PUT", limitsMember+user, "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":4000},{"period":"weekly","currency":"CNY","amount":40000}]}`, 200)
			seedLimitSpend(t, e, user, now, 500)
			if err := quota.Reserve(t.Context(), e.g.quotaRepo(), "running-"+user, user, "USD", 100, now, time.UTC, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The fewest of some runs, because other work of the gateway may send queries too.
	count := func(path string) int64 {
		t.Helper()
		var fewest int64
		for i := range 5 {
			before := sent.Load()
			limitsRequest(t, e, http.MethodGet, path, "alice", "", "", 200)
			if n := sent.Load() - before; i == 0 || n < fewest {
				fewest = n
			}
		}
		return fewest
	}
	pages := []string{"/admin/api/people", "/admin/api/overview"}
	add(3)
	few := map[string]int64{}
	for _, path := range pages {
		few[path] = count(path)
	}
	add(20)
	for _, path := range pages {
		if many := count(path); few[path] < 5 || many != few[path] {
			t.Errorf("GET %s: %d queries with 3 more members, %d with 23", path, few[path], many)
		} else {
			t.Logf("GET %s: %d queries", path, many)
		}
	}
	people, _ := listMembers(t, e)
	if got := people["member-22"]; len(got.Limits) != 3 || got.Limits[0].Spent == nil || *got.Limits[0].Spent != 500 || *got.Limits[0].Held != 100 {
		t.Fatalf("limits of a member: %+v", got.Limits)
	}
}
