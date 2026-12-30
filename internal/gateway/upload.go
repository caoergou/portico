package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
)

// The client did not deliver the whole request body, so no model was called.
var (
	errUploadTimeout = errors.New("the request body did not arrive in time")
	errUploadStopped = errors.New("the client stopped sending the request body")
)

type measuredBody struct {
	io.ReadCloser
	meter *meter.UploadMeter
}

func (b measuredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.meter.Add(n, time.Now())
	}
	if err != nil && err != io.EOF {
		b.meter.Fail(err, time.Now())
	}
	return n, err
}

// callsOut reports a path that can call a provider: the API, the trials in the
// console and an administrator's test.
func callsOut(path string) bool {
	return isModelPath(path) || strings.HasPrefix(path, "/portal/api/try") ||
		strings.HasPrefix(path, "/admin/api/channels/") && strings.HasSuffix(path, "/probe")
}

// measureUpload counts the body of a request that calls out while it is read.
func measureUpload(r *http.Request) *http.Request {
	if r.Body == nil || r.Body == http.NoBody || !callsOut(r.URL.Path) {
		return r
	}
	m := meter.NewUploadMeter(time.Now())
	r = r.WithContext(meter.WithUploadMeter(r.Context(), m))
	r.Body = measuredBody{r.Body, m}
	return r
}

// uploadFailure names why a request body did not arrive. It is nil when the body
// arrived and is only malformed or too large.
func uploadFailure(ctx context.Context) error {
	err := meter.UploadMeterFrom(ctx).Err()
	switch {
	case err == nil, isMaxBytesError(err): // the public demo limits the body below the meter
		return nil
	case errors.Is(err, os.ErrDeadlineExceeded):
		return errUploadTimeout
	}
	return errUploadStopped
}

// readToEnd reads what follows the part that was used. That part can be a
// complete request while the rest of the announced body never arrives.
func readToEnd(body io.Reader) error {
	_, err := io.Copy(io.Discard, body)
	return err
}

// failBody answers a request whose body could not be read. A body that did not
// arrive leaves a record: otherwise the member sees a failure nobody can find.
// Without a capability there is none: a token count never leaves one, and an
// administrator's test shows its own result.
func (g *Gateway) failBody(w http.ResponseWriter, r *http.Request, capability string, err error, fail func(http.ResponseWriter, error)) {
	why := uploadFailure(r.Context())
	if why != nil {
		err = why
	}
	if p := principalFrom(r.Context()); why != nil && p != nil && capability != "" {
		call := &Call{RequestID: newID(), Principal: p, Started: time.Now(), Capability: capability, Client: recordedClient(r.Context()), Status: "error", Err: why.Error()}
		w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
		// The connection is gone in one of the cases; the record must stay.
		g.Bus.Emit(context.WithoutCancel(r.Context()), hooks.MeterRecord, call)
	}
	fail(w, err)
}
