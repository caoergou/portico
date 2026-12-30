package gateway

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

type oidcTestGatewayOpts struct {
	Profile               string
	PublicURL             string
	DatabasePath          string
	Users                 map[string]config.User
	Keys                  []config.Key
	Groups                map[string]config.Group
	DefaultGroups         []string
	AdminSubject          string
	SessionSecret         string
	Plugins               []*manifest.Manifest
	Catalog               *catalog.Catalog
	AttachLedger          bool
	EnableExperimentalHub bool
	UseSessionVersions    bool
}

func newOIDCTestGateway(t *testing.T, opts oidcTestGatewayOpts) *Gateway {
	t.Helper()
	dir := t.TempDir()
	publicURL := opts.PublicURL
	if publicURL == "" {
		publicURL = "https://portal.example.test"
	}
	databasePath := opts.DatabasePath
	if databasePath == "" {
		databasePath = filepath.Join(dir, "tollarch.db")
	}
	secret := opts.SessionSecret
	if secret == "" {
		secret = strings.Repeat("s", 32)
	}
	defaultGroups := opts.DefaultGroups
	if len(defaultGroups) == 0 {
		defaultGroups = []string{"eng"}
	}
	adminSubject := opts.AdminSubject
	if adminSubject == "" {
		if _, ok := opts.Users["alice"]; ok {
			adminSubject = "alice"
		}
	}
	cfg := &config.Config{
		Profile:   opts.Profile,
		PublicURL: publicURL,
		Listen:    ":0",
		Database:  databasePath,
		Users:     opts.Users,
		Keys:      opts.Keys,
		Groups:    opts.Groups,
		OIDC: &config.OIDC{
			Issuer:        "mock",
			ClientID:      "tollarch",
			ClientSecret:  "mock",
			UserClaim:     "sub",
			AdminSubject:  adminSubject,
			DefaultGroups: defaultGroups,
			SessionSecret: secret,
		},
	}
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })

	cat := opts.Catalog
	if cat == nil {
		cat = catalog.New()
	}
	g := New(cfg, opts.Plugins, ledger, cat)
	if opts.EnableExperimentalHub {
		g.SetExperimentalCapabilityHubEnabled(true)
	}
	if err := g.Access.UseStore(cfg.Database); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = g.Access.Close() })

	if opts.AttachLedger {
		if err := g.Ledger.AttachStore(g.Access.Store()); err != nil {
			t.Fatalf("AttachStore: %v", err)
		}
	}
	mgr, err := auth.New(context.Background(), auth.Config{
		Issuer:        "mock",
		PublicURL:     publicURL,
		UserClaim:     "sub",
		SessionSecret: secret,
		DefaultGroups: defaultGroups,
	})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	if opts.UseSessionVersions {
		mgr.UseSessions(g.Access.SQLiteStore().Session)
	}
	g.Auth = mgr
	return g
}

func attachTempSQLiteStore(t *testing.T, e *env, attachLedger bool) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.sqlite")
	if err := e.g.Access.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.g.Bus.Wait()
		_ = e.g.Access.Close()
	})
	if attachLedger {
		if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
			t.Fatal(err)
		}
	}
	return dbPath
}
