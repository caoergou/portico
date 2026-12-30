package egress

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Everything in the server that can open a connection, with the reason why it
// cannot leave a public demo. "open dial" is a dial function without Dial.
var dialers = map[string][]string{
	// Models, tests, model lists, balances, web search, images and the price catalog: DoChannelRequest.
	"internal/model/egress.go": {"dial", "http.Client", "http.DefaultTransport", "net.Dialer",
		"open dial"}, // RedirectDirectEgressForTest, which panics outside go test
	"internal/model/egress_pool.go": {"http.DefaultTransport"},
	// Tool servers.
	"internal/mcp/upstream.go": {"dial", "http.Client", "http.Transport", "net.Dialer"},
	// The test of a proxy and the lookup of its address.
	"internal/gateway/proxy_probe.go": {"dial", "http.Client", "http.DefaultTransport"},
	// A client in front of DoChannelRequest.
	"internal/gateway/catalog_admin_handlers.go": {"http.Client"},
	// The default transport, which Only guards.
	"internal/catalog/catalog.go": {"http.Client"},
	"internal/auth/session.go":    {"oidc.NewProvider"},
	// Commands of their own: they run beside the server, not in it.
	"cmd/tollarch-server/main.go":        {"http.Client"},                                              // healthcheck
	"cmd/tollarch-server/keys_cmd.go":    {"http.Client", "http.Transport", "net.Dialer", "open dial"}, // the operator socket
	"cmd/tollarch-server/migrate_cmd.go": {"sql.Open"},
	// SQLite files. PostgreSQL has its address from the configuration, and a demo never reads one.
	"internal/access/sqlite_store.go": {"sql.Open"},
	"internal/access/upgrade.go":      {"sql.Open"},
	"internal/db/sqlite.go":           {"sql.Open"},
	"internal/db/postgres_rebind.go":  {"pgx.ParseConfig", "sql.OpenDB"},
}

// Names that open connections, or that make something that does.
var opens = map[string][]string{
	"http":    {"Client", "Transport", "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"},
	"net":     {"Dialer", "Dial", "DialTimeout", "DialTCP", "DialUDP", "DialIP", "DialUnix", "Resolver", "LookupHost", "LookupAddr", "LookupTXT", "LookupCNAME", "LookupMX", "LookupNS", "LookupSRV", "LookupIP", "ListenUDP", "ListenPacket"},
	"tls":     {"Dial", "DialWithDialer", "Dialer", "Client"},
	"smtp":    {"SendMail", "Dial", "NewClient"},
	"rpc":     {"Dial", "DialHTTP"},
	"exec":    {"Command", "CommandContext"},
	"syscall": {"Connect", "Socket", "Exec", "ForkExec", "StartProcess"},
	"os":      {"StartProcess"},
	"sql":     {"Open", "OpenDB"},
	"pgx":     {"Connect", "ConnectConfig", "ParseConfig"},
	"oidc":    {"NewProvider", "NewRemoteKeySet"},
}

func TestEveryDialerIsKnown(t *testing.T) {
	found := map[string]map[string]bool{}
	fset := token.NewFileSet()
	for _, root := range []string{"internal", "plugins", "cmd/tollarch-server"} {
		err := filepath.WalkDir(filepath.Join("../..", root), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "internal/egress/") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel("../..", path)
			note := func(use string) {
				if found[filepath.ToSlash(rel)] == nil {
					found[filepath.ToSlash(rel)] = map[string]bool{}
				}
				found[filepath.ToSlash(rel)][use] = true
			}
			ast.Inspect(f, func(n ast.Node) bool { inspect(n, note); return true })
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for file, uses := range found {
		if got := slices.Sorted(maps.Keys(uses)); !slices.Equal(got, dialers[file]) {
			t.Errorf("%s opens connections with %q, the list has %q", file, got, dialers[file])
		}
	}
	for file := range dialers {
		if found[file] == nil {
			t.Errorf("%s opens no connection any more", file)
		}
	}
}

func inspect(n ast.Node, note func(string)) {
	guarded := func(name, value ast.Expr) {
		var field string
		switch e := name.(type) {
		case *ast.SelectorExpr:
			field = e.Sel.Name
		case *ast.Ident:
			field = e.Name
		}
		if field != "DialContext" && field != "DialTLSContext" && field != "Dial" && field != "DialTLS" {
			return
		}
		if call, ok := value.(*ast.CallExpr); ok {
			if fn, ok := call.Fun.(*ast.SelectorExpr); ok && fn.Sel.Name == "Dial" && isPackage(fn.X, "egress") {
				note("dial")
				return
			}
		}
		note("open dial")
	}
	switch n := n.(type) {
	case *ast.AssignStmt:
		for i, left := range n.Lhs {
			if len(n.Rhs) == len(n.Lhs) {
				guarded(left, n.Rhs[i])
			}
		}
	case *ast.ValueSpec:
		note1(n.Type, note)
	case *ast.CompositeLit:
		if lit, ok := n.Type.(*ast.SelectorExpr); ok && isPackage(lit.X, "http") {
			for _, element := range n.Elts {
				if field, ok := element.(*ast.KeyValueExpr); ok {
					guarded(field.Key, field.Value)
				}
			}
		}
		note1(n.Type, note)
	case *ast.CallExpr:
		note1(n.Fun, note)
		if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "new" {
			note1(n.Args[0], note)
		}
	case *ast.SelectorExpr:
		if isPackage(n.X, "http") && strings.HasPrefix(n.Sel.Name, "Default") {
			note1(n, note)
		}
	}
}

func note1(e ast.Expr, note func(string)) {
	if sel, ok := e.(*ast.SelectorExpr); ok {
		for name, members := range opens {
			if isPackage(sel.X, name) && slices.Contains(members, sel.Sel.Name) {
				note(name + "." + sel.Sel.Name)
			}
		}
	}
}

// isPackage takes a local variable of the same name for the package, which only
// makes the list longer.
func isPackage(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func TestInspectFindsEachWayOut(t *testing.T) {
	for code, want := range map[string]string{
		"http.Get(u)":                                   "http.Get",
		"c := &http.Client{}":                           "http.Client",
		"c := new(http.Client)":                         "http.Client",
		"http.DefaultClient.Do(r)":                      "http.DefaultClient",
		"tr := http.DefaultTransport.(*http.Transport)": "http.DefaultTransport",
		"net.Dial(a, b)":                                "net.Dial",
		"tr.DialContext = d.DialContext":                "open dial",
		"tr.DialContext = egress.Dial(d.DialContext)":   "dial",
		"tr := &http.Transport{DialContext: d}":         "http.Transport,open dial",
		"var d net.Dialer":                              "net.Dialer",
		"exec.Command(a)":                               "exec.Command",
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\nfunc f() {\n"+code+"\n}", 0)
		if err != nil {
			t.Fatal(err)
		}
		uses := map[string]bool{}
		ast.Inspect(f, func(n ast.Node) bool { inspect(n, func(use string) { uses[use] = true }); return true })
		if got := strings.Join(slices.Sorted(maps.Keys(uses)), ","); got != want {
			t.Errorf("%s: found %q, want %q", code, got, want)
		}
	}
}
