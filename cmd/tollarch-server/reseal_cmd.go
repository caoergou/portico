package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"

	"github.com/caoergou/tollarch/internal/gateway"
)

const resealUsage = `usage:
  tollarch-server reseal [-socket <path>] [-json]

Re-encrypts every saved provider and proxy credential onto the running server's
active primary sealing key through the operator socket (TOLLARCH_OPERATOR_SOCKET,
default operator.sock next to the SQLite database).`

// runReseal is `tollarch-server reseal`: re-wrap saved credentials onto the active primary key.
func runReseal(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("reseal", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, resealUsage) }
	socket := fs.String("socket", "", "operator socket path (default from TOLLARCH_OPERATOR_SOCKET or the database)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q\n%s", fs.Arg(0), resealUsage)
	}
	path, err := operatorSocket(*socket)
	if err != nil {
		return err
	}
	var out gateway.OperatorResealResponse
	if err := operatorClient(path).call(http.MethodPost, "/v1/vault/reseal", nil, &out); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	if out.Resealed == 0 {
		fmt.Fprintf(stdout, "all credentials already sealed with key version %s (request %s)\n", out.KeyVersion, out.RequestID)
		return nil
	}
	fmt.Fprintf(stdout, "resealed %d credential(s) to key version %s (request %s)\n", out.Resealed, out.KeyVersion, out.RequestID)
	return nil
}
