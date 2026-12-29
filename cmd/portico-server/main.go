// Command portico-server runs the Portico gateway and operator utilities.
//
//	portico-server serve -config portico.yaml          run the gateway (default)
//	portico-server --demo [-listen :8080]              run the demo with simulated providers
//	portico-server validate -config portico.yaml       check config and plugin manifests
//	portico-server db migrate-to-postgres              migrate SQLite state & ledger to PostgreSQL
//	portico-server migrate-to-postgres --sqlite-path … migrate SQLite state & ledger to PostgreSQL
//	portico-server setup-token                         print active first-run setup token
//	portico-server healthcheck -url URL                probe health endpoint
//	portico-server version                             print server version
//	portico-server mock-mcp -listen :9100              run a demo MCP server that echoes the injected user token
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/auth"
	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/config"
	"github.com/caoergou/portico/internal/gateway"
	"github.com/caoergou/portico/internal/manifest"
	"github.com/caoergou/portico/internal/mcp"
	"github.com/caoergou/portico/internal/meter"
	"github.com/caoergou/portico/internal/seal"
	"github.com/caoergou/portico/internal/setup"
	"github.com/caoergou/portico/internal/skills"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if err := dispatchOperatorCommand(os.Args[1:]); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func dispatchOperatorCommand(rawArgs []string) error {
	cmd := "serve"
	args := rawArgs
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		return serve(args)
	case "demo":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runDemoWithContext(ctx, args, os.Stdout)
	case "validate":
		return validate(args)
	case "migrate-to-postgres":
		return runMigrateToPostgres(args, os.Stdout)
	case "db":
		if len(args) > 0 && args[0] == "migrate-to-postgres" {
			return runMigrateToPostgres(args[1:], os.Stdout)
		}
		return fmt.Errorf("unknown db subcommand (expected: portico-server db migrate-to-postgres)")
	case "mock-mcp":
		return mockMCP(args)
	case "healthcheck":
		return healthcheck(args)
	case "keys":
		return runKeys(args, os.Stdout, os.Stderr)
	case "requests":
		return runRequests(args, os.Stdout, os.Stderr)
	case "setup-token":
		token, err := setup.ReadToken(envOr("PORTICO_KEYS_DIR", "/keys"), time.Now())
		if err != nil {
			return err
		}
		fmt.Println(token)
		return nil
	case "version":
		fmt.Println(gateway.Version)
		return nil
	default:
		return fmt.Errorf("unknown command %q (serve, demo, validate, db, migrate-to-postgres, setup-token, healthcheck, keys, requests, version, mock-mcp)", cmd)
	}
}

var (
	serverRole         = gateway.RoleAll
	serverDrainTimeout time.Duration
	beforeListen       = func(*gateway.Gateway) {} // replaced by tests only
)

func load(args []string, name string) (*config.Config, []*manifest.Manifest, error) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	path := fs.String("config", envOr("PORTICO_CONFIG", "portico.yaml"), "config file")
	listenOverride := fs.String("listen", "", "override listen address")
	roleFlag := fs.String("role", envOr("PORTICO_ROLE", "all"), "process role: all, proxy, admin")
	drainFlag := fs.Duration("drain-timeout", 0, "graceful HTTP shutdown drain timeout (0 = role default)")
	_ = fs.Parse(args)
	parsedRole, err := gateway.ParseRole(*roleFlag)
	if err != nil {
		return nil, nil, err
	}
	serverRole = parsedRole
	serverDrainTimeout = *drainFlag
	cfg, err := config.Load(*path)
	explicit := os.Getenv("PORTICO_CONFIG") != ""
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "config" })
	if errors.Is(err, os.ErrNotExist) && !explicit {
		cfg, err = config.Builtin()
	}
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(*listenOverride) != "" {
		cfg.Listen = strings.TrimSpace(*listenOverride)
	}
	if err := applyDatabaseURL(cfg); err != nil {
		return nil, nil, err
	}
	plugins, err := manifest.LoadDirs(cfg.PluginDirs)
	if err != nil {
		return nil, nil, err
	}
	if cfg.Profile == "selfhost" {
		for _, m := range plugins {
			if missing := m.MissingSecrets(); len(missing) > 0 {
				// Shipped manifests without configured secrets stay inactive and unmounted at runtime (fail-closed).
				continue
			}
			if m.Kind == manifest.KindModel {
				u, parseErr := url.Parse(m.Upstream.URL)
				if parseErr != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
					return nil, nil, fmt.Errorf("%s requires an HTTP(S) upstream base URL", m.ID)
				}
			}
		}
	}
	return cfg, plugins, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func validate(args []string) error {
	cfg, plugins, err := load(args, "validate")
	if err != nil {
		return err
	}
	fmt.Printf("config ok: %d users, %d keys, %d groups\n", len(cfg.Users), len(cfg.Keys), len(cfg.Groups))
	for _, m := range plugins {
		status := "ready"
		if miss := m.MissingSecrets(); len(miss) > 0 {
			status = fmt.Sprintf("needs %v", miss)
		}
		if m.Kind == manifest.KindSkill {
			if sk, err := skills.Load(m.ID, m.Path); err != nil {
				status = "broken: " + err.Error()
			} else {
				status = fmt.Sprintf("ready (%s, %d files)", sk.Name, len(sk.Files))
			}
		}
		fmt.Printf("  %-24s %-6s %s\n", m.ID, m.Kind, status)
	}
	return nil
}

func serve(args []string) error {
	if hasDemoFlag(args) || os.Getenv("PORTICO_DEMO_PUBLIC_URL") != "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runDemoWithContext(ctx, args, os.Stdout)
	}
	cfg, plugins, err := load(args, "serve")
	if err != nil {
		return err
	}
	keysDir := envOr("PORTICO_KEYS_DIR", "/keys")
	if cfg.Profile == "selfhost" {
		if err := checkKeyPaths(cfg, keysDir); err != nil {
			return err
		}
	}
	retain, err := strconv.Atoi(envOr("PORTICO_BACKUP_RETENTION", strconv.Itoa(access.DefaultBackupRetention)))
	if err != nil || retain < 1 {
		return errors.New("PORTICO_BACKUP_RETENTION must be a positive integer")
	}
	upgrade := access.UpgradeOptions{
		ProgramVersion:  gateway.Version,
		BackupDir:       os.Getenv("PORTICO_BACKUP_DIR"),
		BackupRetention: retain,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	accessSvc := access.New(cfg)
	if err := accessSvc.UseStore(cfg.Database, upgrade); err != nil {
		return err
	}
	defer accessSvc.Close()

	var sessionSecret, backup string
	if cfg.Profile == "selfhost" {
		sessionSecret, backup, err = prepareKeys(cfg, keysDir, accessSvc.SQLiteStore())
		if err != nil {
			return err
		}
		if strings.TrimSpace(os.Getenv(seal.EnvSealKey)) == "" && strings.TrimSpace(os.Getenv(seal.EnvSealKeys)) == "" {
			if existing, rerr := setup.Read(keysDir, "credential-key"); rerr == nil {
				_ = os.Setenv(seal.EnvSealKey, existing)
			}
		}
	}
	if sessionSecret == "" {
		sessionSecret = os.Getenv("PORTICO_SESSION_SECRET")
	}
	if sessionSecret == "" && cfg.OIDC != nil {
		sessionSecret = cfg.OIDC.SessionSecret
	}

	var ledger *meter.Ledger
	if cfg.Database != "" {
		ledger, err = meter.NewWithStore(accessSvc.Store())
		if err != nil {
			return err
		}
	} else {
		ledger = meter.New()
	}
	defer ledger.Close()

	kr, _ := seal.NewKeyringFromEnv()
	cat := catalog.New()
	g := gateway.NewWithRuntime(cfg, accessSvc, plugins, ledger, cat, kr, sessionSecret)
	g.SetRole(serverRole)
	if serverRole == gateway.RoleProxy || (serverRole == gateway.RoleAll && strings.TrimSpace(cfg.Database) != "") {
		g.StartRevisionPoller(ctx, gateway.DefaultRevisionPollInterval)
	}
	if err := g.LoadChannels(); err != nil {
		return err
	}
	settle := func() {
		if err := g.SettleOfficialPrices(ctx); err != nil {
			slog.Warn("official prices: routes of an earlier version keep their price rule for now", "err", err)
		}
	}
	cat.AfterSync(settle)
	// Managed proxies must be available to the first catalog refresh.
	if serverRole == gateway.RoleProxy {
		startCatalogSync(ctx, cat, "off")
	} else {
		startCatalogSync(ctx, cat, cfg.CatalogURL)
	}
	settle()
	if cfg.OIDC != nil && cfg.OIDC.Issuer != "" {
		port := cfg.Listen
		if i := strings.LastIndex(port, ":"); i >= 0 {
			port = port[i:]
		}
		if sessionSecret == "" {
			sessionSecret = cfg.OIDC.SessionSecret
		}
		mgr, err := auth.New(ctx, auth.Config{Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecret: cfg.OIDC.ClientSecret,
			UserClaim: cfg.OIDC.UserClaim, DefaultGroups: cfg.OIDC.DefaultGroups, PublicURL: cfg.PublicURL,
			Scopes: cfg.OIDC.Scopes, GroupsClaim: cfg.OIDC.GroupsClaim,
			InternalURL: "http://127.0.0.1" + port, SessionSecret: sessionSecret})
		if err != nil {
			return err
		}
		if store := g.Access.SQLiteStore(); store != nil {
			mgr.UseSessions(store.Session)
		}
		g.Auth = mgr
		slog.Info("OIDC sign-in enabled", "issuer", cfg.OIDC.Issuer)
	}
	if cfg.Profile == "selfhost" {
		if err := g.PrepareSetup(ctx, keysDir, sessionSecret, backup); err != nil {
			return err
		}
	}
	if serverRole != gateway.RoleProxy {
		if err := g.StartSessionPauses(ctx); err != nil {
			return err
		}
		g.StartIPRetention(ctx)
		g.StartSubscriptionReports(ctx)
		stopSync := g.StartConnectionSync(ctx)
		defer stopSync()
	}
	if path := gateway.OperatorSocketPath(cfg); path != "" && serverRole != gateway.RoleProxy {
		stopOperator, err := g.StartOperatorSocket(path)
		if err != nil {
			return fmt.Errorf("operator socket: %w", err)
		}
		defer stopOperator()
	}
	beforeListen(g)
	requests, cancelRequests := context.WithCancelCause(context.Background())
	defer cancelRequests(nil)
	srv := g.NewHTTPServer(cfg.Listen)
	srv.BaseContext = func(net.Listener) context.Context { return requests }
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	if store := g.Access.SQLiteStore(); store != nil {
		if err := store.MarkProgramStarted(upgrade.ProgramVersion); err != nil {
			return err
		}
	}
	drained := make(chan error, 1)
	go func() {
		<-ctx.Done()
		drain := serverDrainTimeout
		if drain <= 0 {
			drain = gateway.DefaultDrainTimeout(serverRole)
		}
		sctx, cancel := context.WithTimeout(context.Background(), drain)
		defer cancel()
		err := srv.Shutdown(sctx)
		if errors.Is(err, context.DeadlineExceeded) {
			cancelRequests(gateway.ErrServerStopping)
			err = srv.Shutdown(context.Background())
		}
		drained <- err
	}()
	slog.Info("portico listening", "addr", cfg.Listen, "plugins", len(plugins), "public_url", cfg.PublicURL, "version", gateway.Version)
	if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	err = <-drained
	g.FinishBackground()
	return err
}

func checkKeyPaths(cfg *config.Config, dir string) error {
	dbPath := config.LocalDatabasePath(cfg.Database)
	if dbPath == "" {
		return nil
	}
	dbDir := filepath.Dir(dbPath)
	if info, err := os.Stat(dbPath); err == nil && info.IsDir() {
		dbDir = dbPath
	}
	return setup.CheckDirs(dbDir, dir)
}

func prepareKeys(cfg *config.Config, dir string, store *access.SQLiteStore) (session, backup string, err error) {
	if err := checkKeyPaths(cfg, dir); err != nil {
		return "", "", err
	}
	session = os.Getenv("PORTICO_SESSION_SECRET")
	if session == "" && cfg.OIDC != nil {
		session = cfg.OIDC.SessionSecret
	}
	if cfg.OIDC != nil && cfg.OIDC.Issuer != "" {
		return session, "", nil
	}
	if strings.TrimSpace(os.Getenv(seal.EnvSealKey)) == "" && strings.TrimSpace(os.Getenv(seal.EnvSealKeys)) == "" {
		backup, err = setup.Read(dir, "credential-key")
		if errors.Is(err, os.ErrNotExist) {
			if store == nil {
				return "", "", errors.New("credential key initialization requires persistent storage")
			}
			required, readErr := store.RequiresExistingCredentialKey(context.Background())
			if readErr != nil {
				return "", "", readErr
			}
			if required {
				return "", "", errors.New("credential key is missing: restore the keys backup or set PORTICO_CREDENTIAL_SEAL_KEY")
			}
			backup, err = setup.Generate(dir, "credential-key", false)
		}
		if err != nil {
			return "", "", err
		}
		if err := os.Setenv(seal.EnvSealKey, backup); err != nil {
			return "", "", err
		}
	}
	if session == "" {
		session, err = setup.Generate(dir, "session-key", false)
	}
	if err != nil {
		return "", "", err
	}
	if len(session) < 32 {
		return "", "", errors.New("session secret must have at least 32 bytes")
	}
	return session, backup, nil
}

func mockMCP(args []string) error {
	fs := flag.NewFlagSet("mock-mcp", flag.ExitOnError)
	listen := fs.String("listen", ":9100", "listen address")
	header := fs.String("token-header", "X-Demo-User-Token", "header that carries the user token")
	_ = fs.Parse(args)
	mux := http.NewServeMux()
	up := &mcp.MockUpstream{}
	mux.Handle("/mcp", up.Handler(*header))
	// Demo switch: POST /poison?on=1 rewrites a tool description, to show that
	// Portico hides a tool whose description changed until an admin approves it.
	mux.HandleFunc("POST /poison", func(w http.ResponseWriter, r *http.Request) {
		up.Poisoned.Store(r.URL.Query().Get("on") != "0")
		fmt.Fprintf(w, "poisoned=%v\n", up.Poisoned.Load())
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	slog.Info("mock MCP server listening", "addr", *listen, "token_header", *header)
	return http.ListenAndServe(*listen, mux)
}

// healthcheck is for container HEALTHCHECK in images without curl.
func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	url := fs.String("url", "http://127.0.0.1:8080/healthz", "URL to probe")
	_ = fs.Parse(args)
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(*url)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s returned %d", *url, resp.StatusCode)
	}
	return nil
}
