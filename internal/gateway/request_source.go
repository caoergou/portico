package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

// recordSource notes who sent a request, once, for every record written while
// it is served, refusals included.
func (g *Gateway) recordSource(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := meter.Source{IP: g.Access.ClientIP(r), Origin: meter.OriginClient}
		s.Client, s.Version = access.IdentifyClient(r.UserAgent())
		h.ServeHTTP(w, r.WithContext(meter.WithSource(r.Context(), s)))
	})
}

// trial marks every record written while a try route of the console is served.
// Only the route decides it; nothing in the request does.
func trial(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s := meter.SourceFrom(r.Context())
		s.Origin = meter.OriginTrial
		next(w, r.WithContext(meter.WithSource(r.Context(), s)))
	}
}

// recordedClient is the client that a record of this request names.
func recordedClient(ctx context.Context) string { return meter.SourceFrom(ctx).Client }

// recognizedClient takes a recorded client and is empty for one the gateway
// does not know. Requests of such clients have nothing in common.
func recognizedClient(recorded string) string {
	if !access.KnownClient(recorded) {
		return ""
	}
	return recorded
}

// StartIPRetention removes recorded addresses when their time is over: now and
// then every hour.
func (g *Gateway) StartIPRetention(ctx context.Context) {
	sweep := func() {
		if err := g.forgetIPs(ctx, time.Now()); err != nil && ctx.Err() == nil {
			slog.Error("recorded addresses were not removed", "err", err)
		}
	}
	go func() {
		sweep()
		timer := time.NewTicker(time.Hour)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				sweep()
			}
		}
	}()
}

func (g *Gateway) forgetIPs(ctx context.Context, now time.Time) error {
	before := now.AddDate(0, 0, -g.Cfg.IPRetention())
	// One failure must not keep the others from being removed.
	return errors.Join(g.Ledger.ForgetIPs(ctx, before), g.Access.ForgetKeyIPs(ctx, before), g.Access.ForgetSignIns(ctx, before))
}
