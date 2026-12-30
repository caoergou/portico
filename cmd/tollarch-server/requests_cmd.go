package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/caoergou/tollarch/internal/gateway"
)

const requestsUsage = `usage:
  tollarch-server requests [-user <id>] [-key <name or id>] [-session <hash>] [-status error]
                          [-since 24h] [-until <time>] [-limit 50] [-json]
  tollarch-server requests -id <request id>

Lists recorded requests, newest first, through the operator socket of the running
server. -since and -until take a duration before now or an RFC 3339 time.
UPLOAD MS is the time the client took to send the request. REPLY MS starts after
it. What members sent and received is never shown.`

// runRequests is `tollarch-server requests`: read-only diagnosis without the web console.
func runRequests(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("requests", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, requestsUsage) }
	socket := fs.String("socket", "", "operator socket path (default from TOLLARCH_OPERATOR_SOCKET or the database)")
	asJSON := fs.Bool("json", false, "print every field as JSON")
	query := url.Values{}
	for name, param := range map[string]string{"user": "user", "key": "key", "session": "session", "status": "status",
		"since": "since", "until": "until", "limit": "limit", "id": "request_id"} {
		fs.Func(name, "filter value", func(value string) error {
			// The operator trims filters. A blank ID would widen the search to everyone.
			if strings.TrimSpace(value) == "" {
				return errors.New("filter must not be blank")
			}
			query.Set(param, value)
			return nil
		})
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q\n%s", fs.Arg(0), requestsUsage)
	}
	path, err := operatorSocket(*socket)
	if err != nil {
		return err
	}
	var out struct {
		Requests []gateway.OperatorRequest `json:"requests"`
	}
	if err := operatorClient(path).call(http.MethodGet, "/v1/requests?"+query.Encode(), nil, &out); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out.Requests)
	}
	if len(out.Requests) == 0 {
		fmt.Fprintln(stderr, "no matching requests")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME (UTC)\tREQUEST\tUSER\tKEY\tCLIENT\tIP\tMODEL\tPROVIDER\tSTATUS\tHTTP\tBODY KB\tUPLOAD MS\tFIRST MS\tREPLY MS\tREASON")
	for _, r := range out.Requests {
		size, upload, first, code := "", "", "", ""
		if r.Upload != nil {
			size, upload = strconv.FormatFloat(float64(r.Upload.Bytes)/1024, 'f', 1, 64), strconv.FormatInt(r.Upload.MS, 10)
		}
		if r.FirstByteMS != nil {
			first = strconv.FormatInt(*r.FirstByteMS, 10)
		}
		if r.HTTPStatus != 0 {
			code = strconv.Itoa(r.HTTPStatus)
		}
		cells := []string{r.Time.UTC().Format(time.DateTime), r.RequestID, r.User, r.Key, strings.TrimSpace(r.Client + " " + r.ClientVersion), r.ClientIP, r.Model, r.Provider, r.Status, code,
			size, upload, first, strconv.FormatInt(r.LatencyMS, 10), r.Error}
		for i, c := range cells {
			cells[i] = cell(c)
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	return tw.Flush()
}

// cell keeps text that a client chose from moving the cursor or the columns.
func cell(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	if s == "" {
		return "-"
	}
	return s
}
