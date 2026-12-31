//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/ext"
	"github.com/caoergou/tollarch/internal/gateway"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/seal"
	"github.com/caoergou/tollarch/internal/setup"
)

func TestSetupComposeZeroEnv(t *testing.T) {
	const compose = "../../deploy/selfhost/compose.yaml"
	b, err := os.ReadFile(compose)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]struct {
			Image       string
			PullPolicy  string `yaml:"pull_policy"`
			ReadOnly    bool   `yaml:"read_only"`
			Environment map[string]string
			Volumes     []string
		}
		Volumes map[string]any
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	service := doc.Services["tollarch"]
	// The source install builds "tollarch" locally. In particular a fresh
	// checkout must never pull an image by an unreleased version tag.
	if service.Image != "${TOLLARCH_IMAGE:-tollarch}" || service.PullPolicy != "never" {
		t.Fatalf("source Compose must use the local build without pulling, got image %q, pull_policy %q", service.Image, service.PullPolicy)
	}
	if !service.ReadOnly || service.Environment["TOLLARCH_KEYS_DIR"] != "/keys" {
		t.Fatal("Compose must use a read-only root and /keys")
	}
	if _, ok := doc.Volumes["tollarch-keys"]; !ok {
		t.Fatal("missing named key volume")
	}
	if !slices.Contains(service.Volumes, "tollarch-keys:/keys") || !slices.Contains(service.Volumes, "tollarch-data:"+service.Environment["TOLLARCH_DATA_DIR"]) {
		t.Fatal("missing distinct key and data mounts")
	}
	for key, value := range service.Environment {
		if strings.Contains(value, ":?") {
			t.Fatalf("Compose requires environment variable %s", key)
		}
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Log("Docker unavailable; Compose CLI check not run")
		return
	}
	if err := exec.Command(docker, "compose", "version").Run(); err != nil {
		t.Log("Compose plugin unavailable; CLI check not run")
		return
	}
	cmd := exec.Command(docker, "compose", "--env-file", "/dev/null", "-f", compose, "config", "--quiet")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compose config: %v: %s", err, output)
	}
}

// The optional override must mount the packages where it tells the gateway to
// look, and must refuse to start without either host setting.
func TestSetupComposeExtensions(t *testing.T) {
	const compose, override = "../../deploy/selfhost/compose.yaml", "../../deploy/selfhost/compose.extensions.yaml"
	b, err := os.ReadFile(override)
	if err != nil {
		t.Fatal(err)
	}
	type mount struct {
		Type, Source, Target string
		ReadOnly             bool `yaml:"read_only"`
		Bind                 struct {
			Create *bool `yaml:"create_host_path"`
		}
	}
	type file struct {
		Services map[string]struct {
			Environment map[string]string
			Volumes     []mount
			ReadOnly    *bool `yaml:"read_only"`
		}
	}
	var doc file
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	service := doc.Services["tollarch"]
	if len(doc.Services) != 1 || len(service.Volumes) != 1 || len(service.Environment) != 2 {
		t.Fatalf("the override must add one mount and two settings to tollarch: %+v", doc)
	}
	m := service.Volumes[0]
	const target = "/etc/tollarch/extensions"
	if m.Type != "bind" || !m.ReadOnly || m.Target != target || service.Environment["TOLLARCH_EXTENSION_DIR"] != target {
		t.Fatalf("packages must be mounted read-only at %s, where the gateway looks: %+v", target, m)
	}
	if service.ReadOnly != nil {
		t.Fatal("the override must leave the read-only root of the base service alone")
	}
	if m.Bind.Create == nil || *m.Bind.Create {
		t.Fatal("a missing host directory must be an error, not an empty directory")
	}
	// The whole value, so that nothing can follow the variable: the host
	// directory itself is mounted, and its name differs from the name inside.
	required := regexp.MustCompile(`^\$\{(\w+):\?[^}]+\}$`)
	source, key := required.FindStringSubmatch(m.Source), required.FindStringSubmatch(service.Environment["TOLLARCH_EXTENSION_PUBLIC_KEY"])
	if source == nil || source[1] != "TOLLARCH_EXTENSION_HOST_DIR" || key == nil || key[1] != "TOLLARCH_EXTENSION_PUBLIC_KEY" {
		t.Fatalf("both host settings must be required and used as they are: %q, %q", m.Source, service.Environment["TOLLARCH_EXTENSION_PUBLIC_KEY"])
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Log("Docker unavailable; Compose CLI check not run")
		return
	}
	if err := exec.Command(docker, "compose", "version").Run(); err != nil {
		t.Log("Compose plugin unavailable; CLI check not run")
		return
	}
	run := func(env ...string) (string, error) {
		cmd := exec.Command(docker, "compose", "--env-file", "/dev/null", "-f", compose, "-f", override, "config")
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	host := t.TempDir()
	dir, keySetting := "TOLLARCH_EXTENSION_HOST_DIR="+host, "TOLLARCH_EXTENSION_PUBLIC_KEY=example"
	for missing, env := range map[string]string{"TOLLARCH_EXTENSION_HOST_DIR": keySetting, "TOLLARCH_EXTENSION_PUBLIC_KEY": dir} {
		if out, err := run(env); err == nil || !strings.Contains(out, missing+" is missing a value: set it in .env") {
			t.Errorf("without %s: err=%v: %s", missing, err, out)
		}
	}
	// The name the gateway reads inside the container must not move the mount.
	out, err := run(dir, keySetting, "TOLLARCH_EXTENSION_DIR=/elsewhere")
	if err != nil {
		t.Fatalf("compose config: %v: %s", err, out)
	}
	var merged file
	if err := yaml.Unmarshal([]byte(out), &merged); err != nil {
		t.Fatal(err)
	}
	got := merged.Services["tollarch"]
	if got.Environment["TOLLARCH_EXTENSION_DIR"] != target || got.Environment["TOLLARCH_EXTENSION_PUBLIC_KEY"] != "example" || len(got.Volumes) != 3 {
		t.Fatalf("merged service: %+v", got)
	}
	if got.ReadOnly == nil || !*got.ReadOnly {
		t.Fatal("the merged service lost its read-only root")
	}
	found := false
	for _, v := range got.Volumes {
		if v.Target == target {
			found = v.Type == "bind" && v.ReadOnly && v.Source == host
		}
	}
	if !found {
		t.Fatalf("the host directory %s must be mounted read-only at %s: %+v", host, target, got.Volumes)
	}
}

func TestValidateUsesSameDefaultConfigAsServe(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"CONFIG", "DATABASE", "DATABASE_URL", "LISTEN", "PUBLIC_URL", "OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET", "ADMIN_SUB", "SESSION_SECRET", "CATALOG_URL", "UPSTREAM_MODEL", "UPSTREAM_BASE_URL", "SECRET_MODEL_UPSTREAM_API_KEY"} {
		t.Setenv("TOLLARCH_"+name, "")
	}
	t.Setenv("DATABASE_URL", "")
	t.Setenv("TOLLARCH_DATA_DIR", filepath.Join(dir, "data"))
	serveConfig, servePlugins, err := load(nil, "serve")
	if err != nil {
		t.Fatal(err)
	}
	validateConfig, validatePlugins, err := load(nil, "validate")
	if err != nil {
		t.Fatal(err)
	}
	if validateConfig.Profile != "selfhost" || validateConfig.Listen != ":8080" || !reflect.DeepEqual(serveConfig, validateConfig) || !reflect.DeepEqual(servePlugins, validatePlugins) {
		t.Fatal("validate and serve resolved different defaults")
	}
	if err := validate(nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"serve", "validate"} {
		if _, _, err := load([]string{"-config", "missing.yaml"}, name); !os.IsNotExist(err) {
			t.Fatalf("%s accepted an explicit missing config: %v", name, err)
		}
	}
}

func TestSetupZeroConfigChild(t *testing.T) {
	if os.Getenv("TOLLARCH_SETUP_TEST_CHILD") != "1" {
		return
	}
	if err := serve(nil); err != nil {
		t.Fatal(err)
	}
}

func TestSetupZeroConfigStart(t *testing.T) {
	dir := t.TempDir()
	data, keys := filepath.Join(dir, "data"), filepath.Join(dir, "keys")
	addr := freeLoopbackAddress(t)
	var previous map[string]string
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSetupZeroConfigChild$")
		child.Dir = dir
		child.Env = []string{"TOLLARCH_SETUP_TEST_CHILD=1", "TOLLARCH_LISTEN=" + addr, "TOLLARCH_DATA_DIR=" + data, "TOLLARCH_KEYS_DIR=" + keys}
		if err := child.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		ready := func() bool {
			defer func() { _ = child.Process.Signal(syscall.SIGTERM); _ = child.Wait(); cancel() }()
			client := http.Client{Timeout: 100 * time.Millisecond}
			for ctx.Err() == nil {
				resp, err := client.Get("http://" + addr + "/v1/models")
				if err == nil {
					resp.Body.Close()
					return resp.StatusCode == 503
				}
				time.Sleep(20 * time.Millisecond)
			}
			return false
		}()
		if !ready {
			t.Fatal("zero-config child did not enter setup mode")
		}
		values := map[string]string{}
		for _, name := range []string{"session-key", "credential-key", "setup-token"} {
			v, err := setup.Read(keys, name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			values[name] = v
			if previous != nil && (v == previous[name]) != (name != "setup-token") {
				t.Fatalf("wrong restart behavior for %s", name)
			}
		}
		previous = values
	}
	if err := filepath.WalkDir(data, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, v := range previous {
			if strings.Contains(string(data), v) {
				return fmt.Errorf("plaintext in %s", d.Name())
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Nothing ran before a new installation, so its list of sign-ins is complete.
	store, err := sql.Open("sqlite", "file:"+filepath.Join(data, "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var started, missed int
	if err := store.QueryRow(`SELECT count(*) FILTER (WHERE name = 'sign_ins_program'), count(*) FILTER (WHERE name = 'sign_ins_since') FROM tollarch_upgrade_metadata`).Scan(&started, &missed); err != nil || started != 1 || missed != 0 {
		t.Fatalf("started %d, sign-ins missed %d: %v", started, missed, err)
	}
}

func TestSetupKeysOutsideData(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "data")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "alias")
	if err := os.Symlink(data, link); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{data, data}, {data, filepath.Join(data, "keys")}, {filepath.Join(data, "nested"), data}, {data, link}} {
		if err := setup.CheckDirs(pair[0], pair[1]); err == nil {
			t.Fatal("accepted overlapping directories")
		}
	}
	cfg, _, err := load(nil, "serve")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database = filepath.Join(data, "tollarch.db")
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvSealKeys, "")
	cfg.Database = data
	if _, _, err := prepareKeys(cfg, data, nil); err == nil || !strings.Contains(err.Error(), "must be separate") {
		t.Fatalf("overlap: %v", err)
	}
	entries, err := os.ReadDir(data)
	if err != nil || len(entries) != 0 {
		t.Fatal("overlap wrote files")
	}
	cfg.Database = filepath.Join(data, "tollarch.db")
	t.Setenv("TOLLARCH_SESSION_SECRET", strings.Repeat("x", 32))
	t.Setenv(seal.EnvSealKey, "fixture-for-precedence")
	keys := filepath.Join(base, "keys")
	session, backup, err := prepareKeys(cfg, keys, nil)
	if err != nil || session != strings.Repeat("x", 32) || backup != "" {
		t.Fatal("explicit keys did not override generated keys")
	}
	if _, err := os.Stat(keys); !os.IsNotExist(err) {
		t.Fatal("generated files despite explicit keys")
	}
}

func TestSetupOIDCDoesNotGenerateKeys(t *testing.T) {
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvSealKeys, "")
	t.Setenv("TOLLARCH_SESSION_SECRET", "")
	dir := t.TempDir()
	cfg := &config.Config{Database: filepath.Join(dir, "data", "tollarch.db"), OIDC: &config.OIDC{Issuer: "https://idp.example.test", SessionSecret: strings.Repeat("s", 32)}}
	keys := filepath.Join(dir, "keys")
	session, backup, err := prepareKeys(cfg, keys, nil)
	if err != nil || session != cfg.OIDC.SessionSecret || backup != "" {
		t.Fatal("OIDC unexpectedly required generated keys")
	}
	if _, err := os.Stat(keys); !os.IsNotExist(err) {
		t.Fatal("OIDC created a keys directory")
	}
}

func TestSetupMissingCredentialKey(t *testing.T) {
	for _, statement := range []string{
		`INSERT INTO installation VALUES (1,'http://localhost')`,
		`INSERT INTO channels (id,name,base_url,sealed_secret,created_at,updated_at) VALUES ('c','channel','https://example.test','fixture-envelope','','')`,
		`INSERT INTO proxies (id,name,scheme,address,sealed_secret,created_at,updated_at) VALUES ('p','proxy','http','example.test','fixture-envelope','','')`,
	} {
		t.Setenv(seal.EnvSealKey, "")
		t.Setenv(seal.EnvSealKeys, "")
		dir := t.TempDir()
		data := filepath.Join(dir, "data")
		keys := filepath.Join(dir, "keys")
		if err := os.Mkdir(data, 0700); err != nil {
			t.Fatal(err)
		}
		store, err := access.OpenSQLiteStore(data)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		if _, err := store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
		cfg := &config.Config{Database: filepath.Join(data, "tollarch.db")}
		if _, _, err := prepareKeys(cfg, keys, store); err == nil || !strings.Contains(err.Error(), "restore the keys backup or set TOLLARCH_CREDENTIAL_SEAL_KEY") {
			t.Fatalf("missing key: %v", err)
		}
		if _, err := os.Stat(keys); !os.IsNotExist(err) {
			t.Fatal("generated replacement keys for existing data")
		}
	}
}

func TestServeShutdownDrainsAndRecordsStream(t *testing.T) {
	const firstFrame = "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"
	const lastFrames = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	release := make(chan struct{})
	releaseStream := sync.OnceFunc(func() { close(release) })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected upstream request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, firstFrame)
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, lastFrames)
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	defer releaseStream()

	dir := t.TempDir()
	addr := freeLoopbackAddress(t)
	dbPath := filepath.Join(dir, "tollarch.db")
	config := filepath.Join(dir, "tollarch.yaml")
	plugins := filepath.Join(dir, "plugins")
	if err := os.Mkdir(plugins, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, config, fmt.Sprintf(`
listen: %q
catalog_url: "off"
plugin_dirs: [%q]
database: %q
users:
  tester: {groups: [testers]}
keys:
  - {key: pk-stream-test, user: tester, name: stream-test}
groups:
  testers: {allow: ["model:fixture/*"]}
`, addr, plugins, dbPath))
	writeFixture(t, filepath.Join(plugins, "model-fixture.yaml"), fmt.Sprintf(`
id: model-fixture
kind: model
name: Stream fixture
models: [slow]
upstream:
  url: %q
  protocol: openai-chat
`, upstream.URL+"/v1"))

	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestServeShutdownChild$")
	child.Env = []string{
		"TOLLARCH_SHUTDOWN_CHILD_CONFIG=" + config,
		"TOLLARCH_ALLOW_LOOPBACK_EGRESS=1",
	}
	log, err := os.Create(filepath.Join(dir, "serve.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	child.Stdout, child.Stderr = log, log
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var childErr error
	go func() {
		childErr = child.Wait()
		close(done)
	}()
	defer func() {
		releaseStream()
		cancel()
		<-done
		if t.Failed() {
			out, _ := os.ReadFile(log.Name())
			t.Logf("serve process: %v\n%s", childErr, out)
		}
	}()

	client := &http.Client{Timeout: 200 * time.Millisecond}
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		resp, err := client.Get("http://" + addr + "/readyz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case <-poll.C:
		case <-done:
			t.Fatalf("serve exited before readiness: %v", childErr)
		case <-ctx.Done():
			t.Fatal("serve did not become ready")
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/v1/chat/completions",
		strings.NewReader(`{"model":"fixture/slow","messages":[{"role":"user","content":"hello"}],"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer pk-stream-test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("unexpected gateway status %d: %s", resp.StatusCode, body)
	}
	requestID := resp.Header.Get("X-Tollarch-Request-Id")
	if requestID == "" {
		t.Fatal("missing gateway request ID")
	}
	stream := bufio.NewReader(resp.Body)
	frame := make([]byte, len(firstFrame))
	if _, err := io.ReadFull(stream, frame); err != nil || string(frame) != firstFrame {
		t.Fatalf("initial SSE frame: %q (%v)", frame, err)
	}

	if err := child.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	// Observe that shutdown stopped accepting connections before letting the active stream finish.
	for {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err != nil {
			break
		}
		conn.Close()
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatal("SIGTERM did not close the gateway listener")
		}
	}
	releaseStream()
	tail, err := io.ReadAll(stream)
	if err != nil || string(tail) != lastFrames {
		t.Fatalf("interrupted SSE trailer: %q (%v)", tail, err)
	}
	<-done
	if childErr != nil {
		t.Fatalf("serve exited with an error: %v", childErr)
	}

	st, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	events, err := st.QueryUsageHistory(ctx, access.UsageFilter{RequestID: requestID})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("expected one usage event for request_id=%s, got %d", requestID, len(events))
	}
	ev := events[0]
	if ev.RequestID != requestID || ev.UserID != "tester" || ev.KeyID != "cfg_mcphhgrglltdfhlg" || ev.KeyName != "stream-test" || ev.Status != "ok" {
		t.Fatalf("wrong usage event: %+v", ev)
	}
	if ev.InputTokens == nil || *ev.InputTokens != 3 || ev.OutputTokens == nil || *ev.OutputTokens != 2 {
		t.Fatalf("wrong settled token counts: in=%v out=%v", ev.InputTokens, ev.OutputTokens)
	}
	var dims []meter.Dim
	if err := json.Unmarshal([]byte(ev.DimsJSON), &dims); err != nil {
		t.Fatalf("unmarshal dims_json %q: %v", ev.DimsJSON, err)
	}
	quantities := map[string]float64{}
	for _, dim := range dims {
		quantities[dim.Dim] = dim.Quantity
	}
	if quantities["input_tokens"] != 3 || quantities["output_tokens"] != 2 {
		t.Fatalf("wrong metered tokens: %v", quantities)
	}
}

func TestServeShutdownChild(t *testing.T) {
	config := os.Getenv("TOLLARCH_SHUTDOWN_CHILD_CONFIG")
	if config == "" {
		t.Skip("serve subprocess only")
	}
	finished := watchMeterEvents(t)
	if err := serve([]string{"-config", config}); err != nil {
		t.Fatal(err)
	}
	events := finished()
	if len(events) != 1 || events[0].Status != "ok" || events[0].InputTokens == nil || *events[0].InputTokens != 3 {
		t.Fatalf("events of one stream: %+v", events)
	}
}

type meterSink func(ext.MeterEvent)

func (meterSink) ID() string { return "test" }
func (f meterSink) Emit(_ context.Context, ev ext.MeterEvent) error {
	f(ev)
	return nil
}

// watchMeterEvents gives the next gateway of a command a sink. Call the result
// when the command has returned: it requires that the command closed the
// dispatcher, which delivers what is queued, and returns the events.
func watchMeterEvents(t *testing.T) func() []ext.MeterEvent {
	t.Helper()
	var events []ext.MeterEvent // by one worker, read after it has ended
	var sinks *ext.MeterDispatcher
	previous := beforeListen
	t.Cleanup(func() { beforeListen = previous })
	beforeListen = func(g *gateway.Gateway) {
		sinks = ext.NewMeterDispatcher(16, 1, meterSink(func(ev ext.MeterEvent) { events = append(events, ev) }))
		g.MeterOut = sinks
	}
	return func() []ext.MeterEvent {
		t.Helper()
		if sinks == nil {
			t.Fatal("the command did not offer its gateway")
		}
		if sinks.Emit(ext.MeterEvent{}) {
			t.Fatal("the command returned with its meter sinks still open")
		}
		return events
	}
}

func freeLoopbackAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func writeFixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorCommandAllowlist(t *testing.T) {
	if err := dispatchOperatorCommand([]string{"version"}); err != nil {
		t.Fatalf("version operator command failed: %v", err)
	}
	if err := dispatchOperatorCommand([]string{"db"}); err == nil || !strings.Contains(err.Error(), "tollarch-server db migrate-to-postgres") {
		t.Fatalf("expected db usage message naming tollarch-server, got %v", err)
	}
	for _, retired := range []string{"sync", "restore", "snippet"} {
		err := dispatchOperatorCommand([]string{retired})
		if err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Fatalf("expected %q to be removed from tollarch-server, got %v", retired, err)
		}
	}
}

func TestSelfhostLoadKeepsUnconfiguredShippedPluginsInactive(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "selfhost.yaml")
	writeFixture(t, cfgPath, fmt.Sprintf(`
profile: selfhost
listen: ":18080"
public_url: "https://tollarch.example.test"
database: %q
catalog_url: "off"
plugin_dirs: [%q]
`, filepath.Join(dir, "tollarch.db"), filepath.Join(repoRoot, "plugins")))

	t.Setenv("TOLLARCH_SECRET_MCP_GITHUB_OAUTH_APP_APP_SECRET", "")
	t.Setenv("TOLLARCH_SECRET_MCP_FEISHU_DOCS_OAUTH_APP_APP_SECRET", "")

	_, plugins, err := load([]string{"-config", cfgPath}, "validate")
	if err != nil {
		t.Fatalf("selfhost load with unconfigured shipped plugins should succeed and keep them inactive, got: %v", err)
	}
	foundGitHub := false
	for _, m := range plugins {
		if m.ID == "mcp-github" {
			foundGitHub = true
			if len(m.MissingSecrets()) == 0 {
				t.Fatal("expected mcp-github to report missing app_secret when unconfigured")
			}
		}
	}
	if !foundGitHub {
		t.Fatal("expected mcp-github manifest to be loaded from plugins/")
	}
}

func TestBootOrderDerivesDeterministicKeysFromKeysDirWithoutEnv(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	keys := filepath.Join(dir, "keys")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	credKey, err := setup.Generate(keys, "credential-key", false)
	if err != nil {
		t.Fatal(err)
	}
	sessKey, err := setup.Generate(keys, "session-key", false)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvSealKeys, "")
	t.Setenv("TOLLARCH_SESSION_SECRET", "")

	cfg := &config.Config{
		Profile:    "selfhost",
		Database:   filepath.Join(data, "tollarch.db"),
		CatalogURL: "off",
	}

	// Simulate two sequential server boots (or two pods mounting the same keys dir)
	// with zero env secrets and zero OIDC configuration.
	buildOnce := func() (string, string) {
		t.Setenv(seal.EnvSealKey, "")
		accessSvc := access.New(cfg)
		if err := accessSvc.UseStore(cfg.Database, access.UpgradeOptions{ProgramVersion: "test"}); err != nil {
			t.Fatal(err)
		}
		defer accessSvc.Close()

		gotSess, gotBackup, err := prepareKeys(cfg, keys, accessSvc.SQLiteStore())
		if err != nil {
			t.Fatal(err)
		}
		if gotSess != sessKey || gotBackup != credKey {
			t.Fatalf("prepareKeys mismatch: sess=%q backup=%q", gotSess, gotBackup)
		}
		kr, err := seal.NewKeyringFromEnv()
		if err != nil {
			t.Fatalf("NewKeyringFromEnv after prepareKeys: %v", err)
		}
		g := gateway.NewWithRuntime(cfg, accessSvc, nil, meter.New(), nil, kr, gotSess)
		defer g.Bus.Wait()

		eg := g.EgressGuard()
		redacted, _, _, _, gerr := eg.GuardOutboundText("token sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGH", []byte("req-1"), false)
		if gerr != nil {
			t.Fatalf("GuardOutboundText: %v", gerr)
		}
		return string(redacted), kr.PrimaryVersion()
	}

	r1, v1 := buildOnce()
	r2, v2 := buildOnce()
	if r1 == "" || r1 == "token sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGH" || r1 != r2 || v1 != v2 {
		t.Fatalf("GUARD1b redaction placeholder or key version drifted across boots: r1=%q r2=%q v1=%q v2=%q", r1, r2, v1, v2)
	}
}

func TestSetupBackupMatchesCredentialKeyFile(t *testing.T) {
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvSealKeys, "")
	t.Setenv("TOLLARCH_SESSION_SECRET", "")

	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	keys := filepath.Join(dir, "keys")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	const origin = "http://localhost:8080"
	cfg := &config.Config{Profile: "selfhost", PublicURL: origin, Database: filepath.Join(data, "tollarch.db"), CatalogURL: "off"}
	accessSvc := access.New(cfg)
	if err := accessSvc.UseStore(cfg.Database, access.UpgradeOptions{ProgramVersion: "test"}); err != nil {
		t.Fatal(err)
	}
	defer accessSvc.Close()

	sessionSecret, backup, err := prepareKeys(cfg, keys, accessSvc.SQLiteStore())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := seal.NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	g := gateway.NewWithRuntime(cfg, accessSvc, nil, meter.New(), nil, kr, sessionSecret)
	defer g.Bus.Wait()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := g.PrepareSetup(ctx, keys, sessionSecret, backup); err != nil {
		t.Fatal(err)
	}
	token, err := setup.ReadToken(keys, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h := g.Handler()

	body, _ := json.Marshal(map[string]string{
		"token": token, "email": "admin@example.test", "password": "fixture-password", "publicURL": origin,
	})
	req := httptest.NewRequest(http.MethodPost, origin+"/setup", strings.NewReader(string(body)))
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/json")
	setupResp := httptest.NewRecorder()
	h.ServeHTTP(setupResp, req)
	if setupResp.Code != http.StatusOK {
		t.Fatalf("POST /setup = %d: %s", setupResp.Code, setupResp.Body.String())
	}
	cookies := setupResp.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("missing session cookie after setup")
	}

	backupReq := httptest.NewRequest(http.MethodPost, origin+"/setup/backup", strings.NewReader("{}"))
	backupReq.Header.Set("Origin", origin)
	backupReq.Header.Set("Content-Type", "application/json")
	backupReq.AddCookie(cookies[0])
	backupResp := httptest.NewRecorder()
	h.ServeHTTP(backupResp, backupReq)
	if backupResp.Code != http.StatusOK {
		t.Fatalf("POST /setup/backup = %d", backupResp.Code)
	}
	fileBytes, err := os.ReadFile(filepath.Join(keys, "credential-key"))
	if err != nil {
		t.Fatal(err)
	}
	if backupResp.Body.String() != string(fileBytes) {
		t.Fatal("POST /setup/backup did not match /keys/credential-key byte for byte")
	}

	// Simulate a restart before download: POST /setup/backup returns 404, while
	// /keys/credential-key on the keys volume still holds the same key.
	cfg2 := &config.Config{Profile: "selfhost", PublicURL: origin, Database: filepath.Join(data, "tollarch.db"), CatalogURL: "off"}
	g2 := gateway.NewWithRuntime(cfg2, accessSvc, nil, meter.New(), nil, kr, sessionSecret)
	defer g2.Bus.Wait()
	if err := g2.PrepareSetup(ctx, keys, sessionSecret, backup); err != nil {
		t.Fatal(err)
	}
	afterRestart := httptest.NewRequest(http.MethodPost, origin+"/setup/backup", strings.NewReader("{}"))
	afterRestart.Header.Set("Origin", origin)
	afterRestart.Header.Set("Content-Type", "application/json")
	afterRestart.AddCookie(cookies[0])
	afterRestartResp := httptest.NewRecorder()
	g2.Handler().ServeHTTP(afterRestartResp, afterRestart)
	if afterRestartResp.Code != http.StatusNotFound {
		t.Fatalf("POST /setup/backup after restart = %d, want 404", afterRestartResp.Code)
	}
	afterFileBytes, err := os.ReadFile(filepath.Join(keys, "credential-key"))
	if err != nil || string(afterFileBytes) != string(fileBytes) {
		t.Fatal("/keys/credential-key changed or disappeared after restart")
	}
}

func TestListeningLogPublicURL(t *testing.T) {
	runStart := func(t *testing.T, extraEnv ...string) string {
		t.Helper()
		dir := t.TempDir()
		addr := freeLoopbackAddress(t)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSetupZeroConfigChild$")
		child.Dir = dir
		child.Env = append([]string{
			"TOLLARCH_SETUP_TEST_CHILD=1",
			"TOLLARCH_LISTEN=" + addr,
			"TOLLARCH_DATA_DIR=" + filepath.Join(dir, "data"),
			"TOLLARCH_KEYS_DIR=" + filepath.Join(dir, "keys"),
		}, extraEnv...)
		var stderr bytes.Buffer
		child.Stderr = &stderr
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		ready := false
		client := http.Client{Timeout: 100 * time.Millisecond}
		for ctx.Err() == nil {
			resp, err := client.Get("http://" + addr + "/v1/models")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusServiceUnavailable {
					ready = true
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		_ = child.Process.Signal(syscall.SIGTERM)
		_ = child.Wait()
		if !ready {
			t.Fatalf("child did not enter setup mode; stderr:\n%s", stderr.String())
		}
		for _, line := range strings.Split(stderr.String(), "\n") {
			if strings.Contains(line, "tollarch listening") {
				return line
			}
		}
		t.Fatalf("missing listening log line; stderr:\n%s", stderr.String())
		return ""
	}

	t.Run("no public address configured before setup", func(t *testing.T) {
		line := runStart(t)
		if strings.Contains(line, "public_url=") {
			t.Fatalf("listening log printed guessed public_url: %s", line)
		}
	})

	t.Run("configured public address is logged", func(t *testing.T) {
		line := runStart(t, "TOLLARCH_PUBLIC_URL=https://tollarch.example.test")
		if !strings.Contains(line, "public_url=https://tollarch.example.test") {
			t.Fatalf("listening log missing configured public_url: %s", line)
		}
	})

	t.Run("fixed setup public address on restart is logged", func(t *testing.T) {
		cfg := &config.Config{Listen: ":8080", PublicURL: "http://localhost:18716"}
		args := listeningLogArgs(cfg, 0, true)
		if !slices.Contains(args, any("public_url")) || !slices.Contains(args, any("http://localhost:18716")) {
			t.Fatalf("expected fixed setup public_url in log args, got %v", args)
		}
		omitted := listeningLogArgs(cfg, 0, false)
		if slices.Contains(omitted, any("public_url")) {
			t.Fatalf("expected unfixed public_url to be omitted, got %v", omitted)
		}
	})
}
