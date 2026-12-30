package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/gateway"
)

const keysUsage = `usage:
  tollarch-server keys create -user <id> [-name N] [-expires 24h] [-models a,b] [-budget 1.50] [-currency USD]
  tollarch-server keys list   -user <id>
  tollarch-server keys revoke -user <id> -id <key id>

Talks to the running server through its operator socket (TOLLARCH_OPERATOR_SOCKET,
default operator.sock next to the SQLite database). "create" prints only the key
on stdout and the key details on stderr.`

// runKeys is `tollarch-server keys`: operator key management without the web console.
func runKeys(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(keysUsage)
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("keys "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("socket", "", "operator socket path (default from TOLLARCH_OPERATOR_SOCKET or the database)")
	user := fs.String("user", "", "member user ID")
	name := fs.String("name", "", "key name")
	expires := fs.String("expires", "24h", "lifetime, at most 720h")
	models := fs.String("models", "", "comma-separated allowed models")
	budget := fs.String("budget", "", "spending cap for this key, in -currency units")
	currency := fs.String("currency", "USD", "currency of -budget")
	id := fs.String("id", "", "key ID to revoke")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*user) == "" {
		return errors.New("-user is required\n" + keysUsage)
	}
	path, err := operatorSocket(*socket)
	if err != nil {
		return err
	}
	c := operatorClient(path)
	switch sub {
	case "create":
		req := gateway.OperatorKeyRequest{User: *user, Name: *name, ExpiresIn: *expires, SubBudgetCurrency: *currency}
		for _, m := range strings.Split(*models, ",") {
			if m = strings.TrimSpace(m); m != "" {
				req.AllowedModels = append(req.AllowedModels, m)
			}
		}
		if *budget != "" {
			v, err := strconv.ParseFloat(*budget, 64)
			if err != nil || v < 0 || v > 1e9 {
				return errors.New("-budget must be a non-negative amount")
			}
			micros := int64(math.Round(v * 1e6))
			req.SubBudgetMicros = &micros
		}
		var out struct {
			Key  string          `json:"key"`
			Meta json.RawMessage `json:"meta"`
		}
		if err := c.call(http.MethodPost, "/v1/keys", req, &out); err != nil {
			return err
		}
		fmt.Fprintln(stderr, string(out.Meta))
		fmt.Fprintln(stdout, out.Key)
		return nil
	case "list":
		var out json.RawMessage
		if err := c.call(http.MethodGet, "/v1/keys?user="+url.QueryEscape(*user), nil, &out); err != nil {
			return err
		}
		fmt.Fprintln(stdout, string(out))
		return nil
	case "revoke":
		if *id == "" {
			return errors.New("-id is required")
		}
		var out json.RawMessage
		if err := c.call(http.MethodDelete, "/v1/keys/"+url.PathEscape(*id)+"?user="+url.QueryEscape(*user), nil, &out); err != nil {
			return err
		}
		fmt.Fprintln(stdout, string(out))
		return nil
	default:
		return fmt.Errorf("unknown keys subcommand %q\n%s", sub, keysUsage)
	}
}

func operatorSocket(path string) (string, error) {
	if path == "" {
		database := os.Getenv("TOLLARCH_DATABASE")
		if dir := os.Getenv("TOLLARCH_DATA_DIR"); database == "" && dir != "" {
			database = filepath.Join(dir, "tollarch.db")
		}
		path = gateway.OperatorSocketPath(&config.Config{Database: database})
	}
	if path == "" {
		return "", errors.New("no operator socket: set TOLLARCH_OPERATOR_SOCKET or -socket")
	}
	return path, nil
}

type operatorHTTP struct{ hc *http.Client }

func operatorClient(path string) operatorHTTP {
	return operatorHTTP{hc: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}}
}

func (c operatorHTTP) call(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://operator"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "connect:") {
			return fmt.Errorf("cannot reach the operator socket; is the server running? %w", err)
		}
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
			return errors.New(e.Error.Message)
		}
		return fmt.Errorf("operator socket answered %d", resp.StatusCode)
	}
	return json.Unmarshal(raw, out)
}
