package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/upload"
)

type Runner struct {
	db       *store.DB
	shareSvc *share.Service
	tusSvc   *upload.Service
	OnMinute []func(context.Context)
	OnDaily  []func(context.Context)
}

func New(db *store.DB, shareSvc *share.Service, tusSvc *upload.Service) *Runner {
	return &Runner{db: db, shareSvc: shareSvc, tusSvc: tusSvc}
}

// Start runs periodic cleanup (every 1m) and SQLite maintenance (every 24h) until ctx is canceled.
func (r *Runner) Start(ctx context.Context) {
	go func() {
		minuteTick := time.NewTicker(time.Minute)
		dayTick := time.NewTicker(24 * time.Hour)
		defer minuteTick.Stop()
		defer dayTick.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-minuteTick.C:
				r.RunMinuteCleanup(ctx)
			case <-dayTick.C:
				r.RunDailyMaintenance(ctx)
			}
		}
	}()
}

func (r *Runner) RunDailyMaintenance(ctx context.Context) {
	if n, err := r.db.PruneAudit(ctx, 90, 10000); err == nil && n > 0 {
		slog.Info("pruned old audit logs", "count", n)
	}
	for _, fn := range r.OnDaily {
		if fn != nil {
			fn(ctx)
		}
	}
	if err := r.db.Maintenance(ctx); err != nil {
		slog.Warn("sqlite daily maintenance failed", "err", err)
	}
}

func (r *Runner) RunMinuteCleanup(ctx context.Context) {
	now := time.Now().Unix()
	if n, err := r.db.PruneExpiredSessions(ctx, now); err == nil && n > 0 {
		slog.Info("pruned expired sessions", "count", n)
	}
	if r.shareSvc != nil {
		if n, err := r.shareSvc.CleanExpired(ctx); err == nil && n > 0 {
			slog.Info("cleaned expired shares", "count", n)
		}
	}
	if r.tusSvc != nil {
		if n := r.tusSvc.CleanStale(24 * time.Hour); n > 0 {
			slog.Info("cleaned stale tus uploads", "count", n)
		}
	}
	for _, fn := range r.OnMinute {
		if fn != nil {
			fn(ctx)
		}
	}
}
