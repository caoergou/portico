package gateway

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// A later release stored an input kind and a feature test that this one does
// not know. The gateway starts without them, never accepts more because of
// them, and leaves them in the database for the later release.
func TestValuesOfALaterReleaseDoNotStopTheGateway(t *testing.T) {
	for _, store := range []string{"sqlite", "postgres"} {
		t.Run(store, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "tollarch.db")
			if store == "postgres" {
				dsn = postgresTestDSN(t)
			}
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			calls := 0
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				replyProbeChat(w, map[string]any{"content": "hi"})
			}))
			defer up.Close()
			open := func() *env {
				e := setup(t)
				if err := e.g.Access.UseStore(dsn); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { e.g.Bus.Wait(); _ = e.g.Access.Close() })
				return e
			}
			e := open()
			if err := e.g.LoadChannels(); err != nil {
				t.Fatal(err)
			}
			c := testChannel(up.URL)
			c.InputModalities = []string{"text", "image"}
			c = savedProbeChannel(t, e.g, c)
			save := func(g *Gateway, c Channel, feature, detail string) {
				t.Helper()
				if _, err := g.saveFeatureProbe(c, featureProbeBinding{g.channels.loadGeneration, g.probeConfigHash(c)}, featureProbeResult{
					ChannelID: c.ID, Revision: c.Revision, Protocol: "openai-chat", Feature: feature, Status: "failed", Detail: detail,
					RequestIDs: []string{"bb00000000000001"}, CheckedAt: time.Now().UTC(),
				}); err != nil {
					t.Fatal(err)
				}
			}
			save(e.g, c, "vision", "image_answer_mismatch")

			db, err := sql.Open(map[string]string{"sqlite": "sqlite", "postgres": "pgx"}[store], dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			read := func(query string) (out string) {
				t.Helper()
				if err := db.QueryRow(query).Scan(&out); err != nil {
					t.Fatal(err)
				}
				return out
			}
			write := func(query, value string) {
				t.Helper()
				if store == "postgres" {
					query = strings.Replace(query, "?", "$1", 1)
				}
				if _, err := db.Exec(query, value); err != nil {
					t.Fatal(err)
				}
			}
			const policies, probes = `SELECT input_modalities_json FROM deployments`, `SELECT probes_json FROM channel_feature_probes`
			later := `{"channel_id":"` + c.ID + `","feature":"hologram","protocol":"openai-chat","status":"passed","detail":"depth_ok","angle":{"x":[1,2]},"config_hash":"new-format"}`
			write(`UPDATE deployments SET input_modalities_json = ?`, `["text","image","hologram"]`)
			write(`UPDATE channel_feature_probes SET probes_json = ?`, strings.TrimSuffix(read(probes), "]")+","+later+"]")

			// A restart, and then the reloads of a running gateway.
			e.g.Bus.Wait()
			if err := e.g.Access.Close(); err != nil {
				t.Fatal(err)
			}
			next := open()
			for range 3 {
				if err := next.g.LoadChannels(); err != nil {
					t.Fatalf("values of a later release stop the gateway: %v", err)
				}
			}
			row := next.g.channels.snapshot()[0]
			if !slices.Equal(row.InputModalities, []string{"text", "image"}) {
				t.Fatalf("policy in effect: %v", row.InputModalities)
			}
			if got := next.g.featureProbeResults(row); len(got) != 1 || got[0].Feature != "vision" {
				t.Fatalf("known tests: %+v", got)
			}
			for _, value := range []string{"input_modalities", "feature_probes"} {
				if n := strings.Count(logs.String(), value); n != 1 {
					t.Errorf("%s logged %d times, want once: %s", value, n, logs.String())
				}
			}

			// Every write keeps them: of the route, of its account and of a test.
			row.Name = "Renamed"
			row, err = next.g.saveChannel(row, false)
			if err != nil {
				t.Fatal(err)
			}
			conn := next.g.listConnections()[0]
			conn.Name = "Renamed account"
			if _, err = next.g.saveConnection(conn, false); err != nil {
				t.Fatal(err)
			}
			save(next.g, next.g.channels.snapshot()[0], "vision", "image_answer_mismatch")
			var policy []string
			if err := json.Unmarshal([]byte(read(policies)), &policy); err != nil || !slices.Equal(policy, []string{"text", "image", "hologram"}) {
				t.Errorf("stored policy after a write: %v %v", policy, err)
			}
			if stored := read(probes); !strings.Contains(stored, later) {
				t.Errorf("the test of the later release is lost: %s", stored)
			}

			// What this release does not know never widens a route.
			for _, stored := range []string{`["text","hologram"]`, `["hologram"]`} {
				write(`UPDATE deployments SET input_modalities_json = ?`, stored)
				if err := next.g.LoadChannels(); err != nil {
					t.Fatalf("%s: %v", stored, err)
				}
				if got := next.g.channels.snapshot()[0].InputModalities; !slices.Equal(got, []string{"text"}) {
					t.Errorf("%s accepts %v, want text only", stored, got)
				}
				before := calls
				w := actionableRequest(next.requestHandler(), "/v1/chat/completions", "kb", "en",
					`{"model":"`+c.PublicModel+`","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,aW1n"}}]}]}`)
				if readActionable(t, w, 400, "image_input_disabled"); calls != before {
					t.Errorf("%s: a picture reached the provider", stored)
				}
			}

			// A damaged value is still an error: nobody knows what it meant.
			for _, stored := range []string{`["image"]`, `["text","text"]`, `["text",""]`, `["text","an image"]`} {
				write(`UPDATE deployments SET input_modalities_json = ?`, stored)
				if err := next.g.LoadChannels(); err == nil {
					t.Errorf("damaged policy %s accepted", stored)
				}
			}
		})
	}
}

// The upgrade guide says how to return to a version from before video input.
// Its statements must work on both databases and leave nothing behind.
func TestRollbackStatementsOfTheGuide(t *testing.T) {
	block := regexp.MustCompile("(?s)```sql\n(.*?)```")
	var statements []string
	for _, guide := range []string{"upgrade-and-backup.md", "upgrade-and-backup.zh-CN.md"} {
		text, err := os.ReadFile(filepath.Join("..", "..", "docs", "guide", guide))
		if err != nil {
			t.Fatal(err)
		}
		found := block.FindStringSubmatch(string(text))
		if found == nil {
			t.Fatalf("%s has no statements", guide)
		}
		lines := strings.Split(strings.TrimSpace(found[1]), "\n")
		if statements != nil && !slices.Equal(statements, lines) {
			t.Fatal("the two languages differ")
		}
		statements = lines
	}
	for _, store := range []string{"sqlite", "postgres"} {
		t.Run(store, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "tollarch.db")
			if store == "postgres" {
				dsn = postgresTestDSN(t)
			}
			e := setup(t)
			if err := e.g.Access.UseStore(dsn); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { e.g.Bus.Wait(); _ = e.g.Access.Close() })
			for id, policy := range map[string][]string{"last": {"text", "image", "video"}, "first": {"video", "text"}, "plain": {"text", "image"}, "open": nil} {
				c := testChannel("https://example.invalid")
				c.ID, c.PublicModel, c.InputModalities = id, id, policy
				c = savedProbeChannel(t, e.g, c)
				feature := map[string]string{"last": "video", "plain": "vision"}[id]
				if feature == "" {
					continue
				}
				if _, err := e.g.saveFeatureProbe(c, featureProbeBinding{0, e.g.probeConfigHash(c)}, featureProbeResult{ChannelID: c.ID, Revision: c.Revision,
					Protocol: "openai-chat", Feature: feature, Status: "unsupported", Detail: "input_blocked", CheckedAt: time.Now().UTC()}); err != nil {
					t.Fatal(err)
				}
			}
			db, err := sql.Open(map[string]string{"sqlite": "sqlite", "postgres": "pgx"}[store], dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, statement := range statements {
				if _, err := db.Exec(statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := e.g.LoadChannels(); err != nil {
				t.Fatal(err)
			}
			for _, c := range e.g.channels.snapshot() {
				want := map[string][]string{"last": {"text", "image"}, "first": {"text"}, "plain": {"text", "image"}}[c.ID]
				if !slices.Equal(c.InputModalities, want) || (c.InputModalities == nil) != (want == nil) {
					t.Errorf("%s: policy %v, want %v", c.ID, c.InputModalities, want)
				}
				if got := e.g.featureProbeResults(c); (len(got) == 1) != (c.ID == "plain") {
					t.Errorf("%s: tests %+v", c.ID, got)
				}
			}
		})
	}
}
