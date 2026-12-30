package gateway

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/plugins/archive"
)

func (g *Gateway) initArchive() {
	if g.Cfg == nil || g.Cfg.Archive == nil || !g.Cfg.Archive.Enabled {
		return
	}
	if dbPath := config.LocalDatabasePath(g.Cfg.Database); dbPath != "" {
		if err := archive.CheckSeparateDir(g.Cfg.Archive.Dir, filepath.Dir(dbPath)); err != nil {
			slog.Warn("archive disabled: overlaps database path", "err", err)
			return
		}
	}
	rules := make([]archive.ScopeRule, 0, len(g.Cfg.Archive.Rules))
	for _, r := range g.Cfg.Archive.Rules {
		rules = append(rules, archive.ScopeRule{
			Group: r.Group,
			KeyID: r.KeyID,
			Tier:  archive.Tier(r.Tier),
		})
	}
	plugin := archive.NewPlugin(archive.Config{
		Enabled:           true,
		DefaultTier:       archive.Tier(g.Cfg.Archive.DefaultTier),
		Rules:             rules,
		RequiredBufferCap: g.Cfg.Archive.RequiredBufferCap,
		Sink:              archive.NewLocalDirSink(g.Cfg.Archive.Dir),
	})
	g.AttachArchive(plugin)
}

// AttachArchive wires an opt-in ARC0 archive plugin into the gateway's pre-egress admission and post-call completion hooks.
func (g *Gateway) AttachArchive(plugin *archive.Plugin) {
	if plugin == nil {
		return
	}
	g.Archive = plugin
	g.Bus.On(hooks.QuotaReserve, "plugin/archive-admit", 50, func(ctx context.Context, payload any) (any, error) {
		c, ok := payload.(*Call)
		if !ok || c == nil || c.Principal == nil {
			return nil, nil
		}
		primaryGroup := ""
		if len(c.Principal.Groups) > 0 {
			primaryGroup = c.Principal.Groups[0]
		}
		keyID := c.Principal.KeyID
		if keyID == "" {
			keyID = "session"
		}
		sess, err := plugin.AdmitBeforeEgress(ctx, archive.AdmissionRequest{
			RequestID: c.RequestID,
			Principal: c.Principal.User,
			Group:     primaryGroup,
			KeyID:     keyID,
			Model:     c.RequestedModel,
		})
		if err != nil {
			return nil, err
		}
		c.archiveSession = sess
		return nil, nil
	})
	g.Bus.On(hooks.MeterRecord, "plugin/archive-complete", 120, func(ctx context.Context, payload any) (any, error) {
		c, ok := payload.(*Call)
		if !ok || c == nil || c.archiveSession == nil {
			return nil, nil
		}
		var inTok, writeTok, outTok int
		var known bool
		for _, d := range c.Dims {
			switch d.Dim {
			case "input_tokens":
				inTok = int(d.Quantity)
				known = true
			case "cache_write_tokens":
				writeTok = int(d.Quantity)
			case "output_tokens":
				outTok = int(d.Quantity)
				known = true
			}
		}
		status := archive.RecordStatusComplete
		reason := ""
		if c.Status != "" && c.Status != "ok" {
			status = archive.RecordStatusIncomplete
			reason = c.Status
		}
		_ = plugin.OnComplete(ctx, c.archiveSession, archive.Completion{
			Status:           status,
			IncompleteReason: reason,
			Usage: archive.Usage{
				InputTokens:  inTok + writeTok,
				OutputTokens: outTok,
				TotalTokens:  inTok + writeTok + outTok,
				Known:        known,
			},
		})
		return nil, nil
	})
}
