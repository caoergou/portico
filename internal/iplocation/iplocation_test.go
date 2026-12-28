package iplocation

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/netip"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDescribePublicAddresses(t *testing.T) {
	t.Parallel()
	for ip, want := range map[string]struct{ country, area string }{
		"114.114.114.114":        {"CN", "南京"},
		"202.96.209.5":           {"CN", "上海"},
		"::ffff:114.114.114.114": {"CN", "南京"},
		"8.8.8.8":                {"US", ""},
	} {
		if got := Describe(ip); got == nil || got.Internal || got.Country != want.country || !strings.Contains(got.Area, want.area) {
			t.Errorf("%s: %+v", ip, got)
		}
	}
	// For a server the network says more than the city.
	if got := Describe("8.8.8.8"); !strings.Contains(got.Operator, "Google") {
		t.Errorf("operator of 8.8.8.8: %+v", got)
	}
}

func TestDescribeAddressesWithoutAPlace(t *testing.T) {
	t.Parallel()
	for _, ip := range []string{"10.0.3.18", "172.16.0.1", "192.168.1.1", "127.0.0.1", "100.64.0.1", "169.254.1.1", "::ffff:10.0.3.18", "::1", "fd00::1", "fe80::1"} {
		if got := Describe(ip); got == nil || *got != (Place{Internal: true}) {
			t.Errorf("%s is internal, got %+v", ip, got)
		}
	}
	for _, ip := range []string{"2001:4860:4860::8888", "203.0.113.7", "240.0.0.1", "0.0.0.0", "224.0.0.1"} {
		if got := Describe(ip); got == nil || *got != (Place{}) {
			t.Errorf("%s has no answer, got %+v", ip, got)
		}
	}
	for _, ip := range []string{"", "nowhere", "8.8.8.8:443"} {
		if got := Describe(ip); got != nil {
			t.Errorf("%q is no address, got %+v", ip, got)
		}
	}
}

// Neither this package nor the reader of the data, the only one outside the standard
// library, opens a connection or asks a name server, and no HTTP client is linked in.
func TestLookupCannotReachTheNetwork(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}|{{.Standard}}|{{.Dir}}", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v %s", err, out)
	}
	checked := 0
	for line := range strings.Lines(string(out)) {
		f := strings.Split(strings.TrimSpace(line), "|")
		if strings.HasPrefix(f[0], "net/http") || f[0] == "crypto/tls" || f[0] == "os/exec" || f[0] == "plugin" {
			t.Errorf("links %s", f[0])
		}
		if f[1] == "true" {
			continue
		}
		files, err := filepath.Glob(filepath.Join(f[2], "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			checked++
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if call, ok := n.(*ast.SelectorExpr); ok {
					// Reading and writing an address is all that either may do with net.
					if from, ok := call.X.(*ast.Ident); ok && (from.Name == "syscall" || from.Name == "net" && !slices.Contains([]string{"IP", "ParseIP"}, call.Sel.Name)) {
						t.Errorf("%s uses %s.%s", filepath.Base(path), from.Name, call.Sel.Name)
					}
				}
				return true
			})
		}
	}
	if checked < 2 {
		t.Fatalf("checked %d files", checked)
	}
}

// Damaged data reads as no location, and says so once in the log, without an address.
func TestDamagedDataIsLoggedOnce(t *testing.T) {
	good, logger := data, slog.Default()
	t.Cleanup(func() { data = good; slog.SetDefault(logger); warned.Store(false) })
	for name, broken := range map[string]func() ([]byte, error){
		"not unpacked": func() ([]byte, error) { return nil, errors.New("gzip: invalid header") },
		"too short":    func() ([]byte, error) { return []byte("x"), nil },
		"unreadable":   func() ([]byte, error) { return bytes.Repeat([]byte{0xff}, 1<<20), nil },
	} {
		var log bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		data = broken
		warned.Store(false)
		for range 3 {
			if got := Describe("8.8.8.8"); got == nil || *got != (Place{}) {
				t.Errorf("%s: %+v", name, got)
			}
		}
		if out := log.String(); strings.Count(out, "level=WARN") != 1 || strings.Contains(out, "8.8.8.8") {
			t.Errorf("%s: logged %q", name, out)
		}
	}
}

// One page of the request list describes 50 addresses.
func BenchmarkDescribePage(b *testing.B) {
	Describe("8.8.8.8")
	for b.Loop() {
		for i := range 50 {
			Describe(netip.AddrFrom4([4]byte{8, 8, byte(i), 8}).String())
		}
	}
}

func TestParse(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]Place{
		"中国|上海|上海市|电信|CN":                        {Country: "CN", Area: "上海市", Operator: "电信"},
		"中国|广东省|深圳市|电信|CN":                       {Country: "CN", Area: "广东省深圳市", Operator: "电信"},
		"中国|广东省|0|0|CN":                          {Country: "CN", Area: "广东省"},
		"中国|0|0|0|CN":                            {Country: "CN"},
		"中国|0|0|360|CN":                          {Country: "CN", Operator: "360"},
		"United States|California|San Jose|0|US": {Country: "US", Area: "San Jose, California"},
		"":                                       {},
		"Reserved|Reserved|Reserved|0|0":         {},
		"a|b|c":                                  {},
	} {
		if got := parse(raw); got != want {
			t.Errorf("%q: %+v", raw, got)
		}
	}
}
