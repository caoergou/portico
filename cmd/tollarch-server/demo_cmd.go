package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/egress"
	"github.com/caoergou/tollarch/internal/gateway"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/seal"
)

func demoSearch() *manifest.Manifest {
	return &manifest.Manifest{ID: "search-mock", Kind: manifest.KindTool, Category: "web-search@1", Adapter: "mock-search", Name: "Demo search", Credential: "org",
		Meter: []manifest.MeterDim{{Dim: "call", Quantity: 1, Price: manifest.Price{Currency: "USD", PerUnit: 0.005}}}}
}

func hasDemoFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-demo" || a == "--demo" || strings.HasPrefix(a, "-demo=") || strings.HasPrefix(a, "--demo=") {
			if strings.HasSuffix(a, "=false") || strings.HasSuffix(a, "=0") {
				return false
			}
			return true
		}
	}
	return false
}

func runDemoWithContext(ctx context.Context, args []string, stdout io.Writer) error {
	return runDemoWithTask(ctx, args, stdout, (*demoHistory).keepRunning, context.WithTimeout)
}

type demoWorker func(*demoHistory, context.Context, *meter.Ledger, *access.SQLiteStore) error

// Only the two shutdown stages use this clock. The public demo lifetime,
// connection drain and request deadlines have separate timers.
type demoShutdownTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)

func runDemoWithTask(ctx context.Context, args []string, stdout io.Writer, work demoWorker, timeout demoShutdownTimeout) error {
	if ctx == nil {
		ctx = context.Background()
	}
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	_ = fs.Bool("demo", true, "run the demo with simulated providers")
	listenFlag := fs.String("listen", envOr("TOLLARCH_LISTEN", ":8080"), "listen address")
	configFile := fs.String("config", os.Getenv("TOLLARCH_CONFIG"), "ignored in local demo mode")
	origin := fs.String("public-url", os.Getenv("TOLLARCH_DEMO_PUBLIC_URL"), "HTTPS origin of the shared public demo")
	header := fs.String("client-address-header", os.Getenv("TOLLARCH_DEMO_CLIENT_ADDRESS_HEADER"), "client IP header overwritten by the hosting proxy")
	var fixed time.Time
	fs.Func("demo-time", "fixed RFC3339 time for local screenshots", func(value string) error {
		t, err := time.Parse(time.RFC3339, value)
		if err != nil || t.IsZero() {
			return errors.New("use an RFC3339 date and time")
		}
		fixed = t.UTC()
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}

	listen := strings.TrimSpace(*listenFlag)
	if !fixed.IsZero() {
		host, _, err := net.SplitHostPort(listen)
		if err != nil || !net.ParseIP(host).IsLoopback() || *origin != "" || os.Getenv("TOLLARCH_DEMO_PUBLIC_URL") != "" {
			return errors.New("-demo-time requires a loopback IP in -listen and no public URL")
		}
		if name := realGateway(cmp.Or(*configFile, os.Getenv("TOLLARCH_CONFIG"))); name != "" {
			return fmt.Errorf("-demo-time cannot be used with %s", name)
		}
	}
	if *origin == "" && os.Getenv("TOLLARCH_DEMO_PUBLIC_URL") == "" {
		return runDemoOnce(ctx, listen, "", nil, stdout, work, fixed, timeout)
	}
	if name := realGateway(*configFile); name != "" {
		return fmt.Errorf("remove TOLLARCH_DEMO_PUBLIC_URL for a real gateway or remove %s for the public demo", name)
	}
	base, err := publicDemoURL(*origin)
	if err != nil {
		return err
	}
	commit := cmp.Or(os.Getenv("TOLLARCH_DEMO_COMMIT"), os.Getenv("RENDER_GIT_COMMIT"), "local")
	public := &gateway.PublicDemo{Version: gateway.Version + " (" + commit[:min(len(commit), 8)] + ")", AddressHeader: strings.TrimSpace(*header)}
	for life := 0; ctx.Err() == nil; life++ {
		if life == 7 {
			return errors.New("public demo completed seven 24-hour runs; restart the process to reclaim memory")
		}
		err := runDemoOnce(ctx, listen, base, public, stdout, work, time.Time{}, timeout)
		if err != nil {
			return err
		}
	}
	return nil
}

// realGateway names what belongs to a real gateway. The image sets a path for
// the database on every host, so a path counts when there is a file.
func realGateway(configFile string) string {
	if configFile != "" {
		return "-config and TOLLARCH_CONFIG"
	}
	for _, name := range []string{"TOLLARCH_DATABASE_URL", "DATABASE_URL", "TOLLARCH_DATABASE", "TOLLARCH_DATA_DIR"} {
		value := strings.TrimSpace(os.Getenv(name))
		if value == "" {
			continue
		}
		if name == "TOLLARCH_DATA_DIR" {
			if _, err := os.Lstat(filepath.Join(value, "portico.db")); !errors.Is(err, os.ErrNotExist) {
				return name
			}
			value = filepath.Join(value, "tollarch.db")
		}
		path := config.LocalDatabasePath(value)
		if path == "" { // a database server
			return name
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			return name
		}
	}
	return ""
}

const demoLifetime = 24 * time.Hour

var demoTimer = time.AfterFunc

func publicDemoURL(raw string) (string, error) {
	raw = strings.TrimSuffix(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || raw != "https://"+u.Host {
		return "", errors.New("public demo requires an HTTPS origin without a path")
	}
	return raw, nil
}

func runDemoOnce(ctx context.Context, listen, base string, public *gateway.PublicDemo, stdout io.Writer, work demoWorker, fixed time.Time, timeout demoShutdownTimeout) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	tempDir, err := os.MkdirTemp("", "tollarch-demo-*")
	if err != nil {
		return fmt.Errorf("create demo sandbox directory: %w", err)
	}
	defer os.RemoveAll(tempDir)

	restoreLoopback := setTempEnv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	defer restoreLoopback()

	var sealBytes [32]byte
	_, _ = rand.Read(sealBytes[:])
	restoreSeal := setTempEnvIfEmpty(seal.EnvSealKey, base64.StdEncoding.EncodeToString(sealBytes[:]))
	defer restoreSeal()

	upstream, err := startDemoUpstream()
	if err != nil {
		return fmt.Errorf("start demo upstream: %w", err)
	}
	defer upstream.Close()
	if public != nil {
		defer egress.Only(strings.TrimPrefix(upstream.BaseURL, "http://"))()
		defer model.ResetProxyClients()
	}

	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer listener.Close()

	actualAddr := listener.Addr().String()
	_, actualPort, err := net.SplitHostPort(actualAddr)
	if err != nil {
		return err
	}
	portalURL := cmp.Or(base, "http://localhost:"+actualPort)
	curlHost := "localhost:" + actualPort
	if strings.HasPrefix(actualAddr, "127.0.0.1:") {
		curlHost = actualAddr
	}

	var sessBytes [32]byte
	_, _ = rand.Read(sessBytes[:])
	demoSessionSecret := hex.EncodeToString(sessBytes[:])

	stateDBPath := filepath.Join(tempDir, "data", "tollarch.db")
	if err := os.MkdirAll(filepath.Dir(stateDBPath), 0o700); err != nil {
		return err
	}

	cfg := &config.Config{
		Profile:       "demo",
		Listen:        actualAddr,
		PublicURL:     portalURL,
		Database:      stateDBPath,
		CatalogURL:    "off",
		Timezone:      "UTC",
		ExchangeRates: demoExchangeRates,
		OIDC: &config.OIDC{
			Issuer:        "mock",
			UserClaim:     "preferred_username",
			DefaultGroups: []string{"engineering"},
			SessionSecret: demoSessionSecret,
		},
		Users: demoUsers(),
		Groups: map[string]config.Group{
			"admins": {
				Admin: true,
				Allow: []string{"*"},
				Tools: map[string][]string{"mcp-demo-docs": {"read", "write"}},
			},
			"engineering": {
				Allow: []string{"mcp:mcp-demo-docs"},
				Tools: map[string][]string{"mcp-demo-docs": {"read"}},
			},
			"data":    {Allow: []string{access.WebSearch}},
			"product": {},
		},
		Vault: map[string]map[string]string{
			"mcp-demo-docs": {
				"alex":  "demo-token-alex",
				"alice": "demo-token-alice",
			},
		},
	}

	mcpManifest := &manifest.Manifest{
		ID:         "mcp-demo-docs",
		Kind:       manifest.KindMCP,
		Name:       "Demo Engineering Docs (Embedded MCP)",
		Credential: "per_user_oauth",
		Upstream:   manifest.Upstream{URL: upstream.BaseURL + "/mcp"},
		OAuth: &manifest.OAuth{
			Provider: "demo",
			Inject:   map[string]string{"header": "X-Demo-User-Token"},
		},
		Tools: map[string][]string{
			"read":  {"search_docs", "get_doc"},
			"write": {"create_note"},
		},
	}

	cat := catalog.New()
	startCatalogSync(ctx, cat, "off")
	demoCatalog(cat)
	g := gateway.New(cfg, []*manifest.Manifest{mcpManifest, demoSearch()}, nil, cat)
	g.PublicDemo = public
	g.UseDemoSubscriptionOrigin(upstream.BaseURL)
	now := time.Now
	if !fixed.IsZero() {
		now = func() time.Time { return fixed }
		g.SetRouterClock(now)
		g.DemoTime = fixed
	}
	if err := g.Access.UseStore(cfg.Database); err != nil {
		return err
	}
	defer g.Access.Close()

	ledger, err := meter.NewWithStore(g.Access.Store())
	if err != nil {
		return err
	}
	defer ledger.Close()
	g.Ledger = ledger

	demoKey, history, err := seedDemo(ctx, g.Access.SQLiteStore(), cat, upstream.BaseURL, now())
	if err != nil {
		return err
	}
	if !fixed.IsZero() {
		// Change history breaks timestamp ties by audit ID (two limits start
		// at midnight). This new disposable store contains only our seed
		// events, each with its own repeatable request ID.
		prefix := "aud_" + sha256Hex(fixed.Format(time.RFC3339Nano))[:8]
		if _, err := g.Access.SQLiteStore().DB().ExecContext(ctx, "UPDATE audit_events SET id = ? || request_id", prefix); err != nil {
			return fmt.Errorf("set demo change IDs: %w", err)
		}
	} else {
		// The next simulated request must not advance a frozen timeline.
		stopTask := inBackground(ctx, func(ctx context.Context) {
			if err := work(history, ctx, ledger, g.Access.SQLiteStore()); err != nil && ctx.Err() == nil {
				slog.Warn("the running task of the demo stopped", "error", err)
			}
		})
		defer stopTask()
	}
	if err := g.LoadChannels(); err != nil {
		return err
	}

	mgr, err := auth.New(ctx, auth.Config{
		Issuer:        "mock",
		UserClaim:     "preferred_username",
		DefaultGroups: []string{"engineering"},
		PublicURL:     portalURL,
		InternalURL:   "http://127.0.0.1:" + actualPort,
		SessionSecret: demoSessionSecret,
	})
	if err != nil {
		return err
	}
	if store := g.Access.SQLiteStore(); public == nil && store != nil {
		mgr.UseSessions(store.Session)
	}
	g.Auth = mgr

	if err := g.StartSessionPauses(ctx); err != nil {
		return err
	}
	// The records of a fixed time would soon be too old for the real clock.
	if fixed.IsZero() {
		g.StartIPRetention(ctx)
	}

	mgr.Mock.Intro = map[string]string{
		"en": "Explore a month of requests from a team and its weekly report. The model providers are simulated: no real model answers, and nothing costs money.",
		"zh": "查看团队成员和周报服务账号一个月的请求记录。模型供应商是模拟的，不会调用真实模型，也不产生费用。",
	}
	for i := range mgr.Mock.People {
		if person := &mgr.Mock.People[i]; person.User == "carol" {
			person.About = map[string]string{"en": "Member with a daily spending limit", "zh": "有每日花费上限的成员"}
		}
	}
	if public != nil {
		g.SetExperimentalCapabilityHubEnabled(true)
		g.ConnectBinDir = filepath.Join(tempDir, "no-programs")
	} else {
		g.StartSubscriptionReports(ctx)
		printDemoBanner(stdout, portalURL, "http://"+curlHost, demoKey)
	}

	beforeListen(g)
	requests, cancelRequests := context.WithCancelCause(context.Background())
	defer cancelRequests(nil)
	srv := g.NewHTTPServer(actualAddr)
	if public == nil {
		srv.Handler = demoEntrance(srv.Handler, mgr.SessionUser, now)
	} else {
		srv.WriteTimeout = 20 * time.Second
	}
	// Close unblocks stalled uploads but does not wait for their handlers to settle usage.
	var connections atomic.Int64
	srv.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			connections.Add(1)
		case http.StateClosed, http.StateHijacked:
			connections.Add(-1)
		}
	}
	srv.BaseContext = func(net.Listener) context.Context { return requests }

	drained := make(chan error, 1)
	go func() {
		<-ctx.Done()
		sctx, cancel := timeout(context.Background(), 5*time.Second)
		defer cancel()
		shutErr := srv.Shutdown(sctx)
		if errors.Is(shutErr, context.DeadlineExceeded) {
			cancelRequests(gateway.ErrServerStopping)
			// Canceling the request context cannot unblock a stalled body read.
			grace, stop := timeout(context.Background(), 2*time.Second)
			defer stop()
			shutErr = srv.Shutdown(grace)
			if errors.Is(shutErr, context.DeadlineExceeded) {
				shutErr = srv.Close()
				for until := time.Now().Add(time.Second); connections.Load() > 0 && time.Now().Before(until); {
					time.Sleep(10 * time.Millisecond)
				}
			}
		}
		drained <- shutErr
	}()

	if public != nil {
		timer := demoTimer(demoLifetime, stop)
		defer timer.Stop()
		fmt.Fprintf(stdout, "Shared public demo at %s (listening on %s)\n", base, actualAddr)
	}
	if serveErr := srv.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	err = <-drained
	g.FinishBackground()
	return err
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// demoEntrance takes a visitor who opens the bare address and is not signed in
// to the page that explains the accounts.
func demoEntrance(next http.Handler, sessionUser func(*http.Request) string, clock func() time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.URL.RawQuery == "" {
			switch sessionUser(r) {
			case "alice":
				now := clock().UTC()
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, "/overview?from="+now.AddDate(0, 0, -29).Format(time.DateOnly)+"&to="+now.Format(time.DateOnly), http.StatusFound)
				return
			case "":
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, "/auth/login", http.StatusFound)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// The first call goes to the primary provider.
const demoExample = `  curl -sS %s/v1/chat/completions \
    -H "Authorization: Bearer %s" \
    -H "X-Tollarch-Run-Id: demo-terminal" \
    -H "Content-Type: application/json" \
    -d '{"model":"tollarch/coding","max_tokens":256,"messages":[{"role":"user","content":"Hello"}]}'

`

func printDemoBanner(w io.Writer, portalURL, apiURL, demoKey string) {
	const about = `The team is invented and the model providers are simulated:
no real model answers, and nothing costs money.

  Open     %s
  Sign in  as Alice (administrator) or Bob (member), without a password

`
	const after = `Add [TRIGGER_429] to the message and run it again. The first provider refuses and the second answers.
Then open the request in My usage as Bob, or in Request records as Alice.
`
	_, _ = fmt.Fprintf(w, "The Tollarch demo is running. "+about+
		"Send a request as Bob:\n\n"+demoExample+after+
		"Ctrl+C stops the demo and deletes its data.\n",
		portalURL, apiURL, demoKey)
}

func setTempEnv(key, val string) func() {
	prev, had := os.LookupEnv(key)
	_ = os.Setenv(key, val)
	return func() {
		if had {
			_ = os.Setenv(key, prev)
		} else {
			_ = os.Unsetenv(key)
		}
	}
}

func setTempEnvIfEmpty(key, val string) func() {
	if strings.TrimSpace(os.Getenv(key)) != "" {
		return func() {}
	}
	return setTempEnv(key, val)
}
