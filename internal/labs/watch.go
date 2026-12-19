package labs

import (
	"cmp"
	"context"
	"errors"
	"time"

	"go.uber.org/zap"
)

const (
	defaultWatchInterval = 5 * time.Minute
	defaultWatchBatch    = 20
)

type WatchStore interface {
	DueWatches(ctx context.Context, now time.Time, limit int) ([]DueWatch, error)
	Sources(ctx context.Context, ownerID, labID string) ([]Source, error)
	MarkWatched(ctx context.Context, labID string, at, nextAt time.Time) error
}

type SourceRefresher interface {
	Refresh(ctx context.Context, ownerID, labID, sourceID string) (SourceStatus, error)
}

type WatchLocker interface {
	TryWatchLock(ctx context.Context) (release func(), ok bool, err error)
}

type Watcher struct {
	logger    *zap.SugaredLogger
	store     WatchStore
	refresher SourceRefresher
	locker    WatchLocker
	every     time.Duration
	batch     int
	now       func() time.Time
}

func NewWatcher(logger *zap.SugaredLogger, store WatchStore, refresher SourceRefresher, every time.Duration) *Watcher {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}

	w := &Watcher{
		logger:    logger,
		store:     store,
		refresher: refresher,
		every:     cmp.Or(every, defaultWatchInterval),
		batch:     defaultWatchBatch,
		now:       time.Now,
	}

	if locker, ok := store.(WatchLocker); ok {
		w.locker = locker
	}

	return w
}

func (w *Watcher) WithLocker(locker WatchLocker) *Watcher {
	w.locker = locker
	return w
}

func (w *Watcher) Run(ctx context.Context) {
	ticker := time.NewTicker(w.every)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}

		_ = w.Sweep(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *Watcher) Sweep(ctx context.Context) error {
	if w.locker != nil {
		release, ok, err := w.locker.TryWatchLock(ctx)
		if err != nil {
			if ctx.Err() == nil {
				w.logger.Warnw("Failed to take lab watch lock", "error", err)
			}

			return err
		}

		if !ok {
			return nil
		}

		defer release()
	}

	now := w.now().UTC()

	due, err := w.store.DueWatches(ctx, now, w.batch)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Warnw("Failed to list due lab watches", "error", err)
		}

		return err
	}

	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		sources, err := w.store.Sources(ctx, d.OwnerID, d.ID)
		if err != nil {
			if !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
				w.logger.Warnw("Failed to load sources for watched lab", "lab", d.ID, "error", err)
			}

			continue
		}

		for _, src := range sources {
			if src.Kind == KindUpload {
				continue
			}

			if _, err := w.refresher.Refresh(ctx, d.OwnerID, d.ID, src.ID); err != nil && ctx.Err() == nil {
				w.logger.Warnw("Failed to refresh watched lab source", "lab", d.ID, "source", src.ID, "error", err)
			}
		}

		nextAt := now.Add(time.Duration(d.WatchHours) * time.Hour)
		if err := w.store.MarkWatched(ctx, d.ID, now, nextAt); err != nil && ctx.Err() == nil {
			w.logger.Warnw("Failed to mark lab watch complete", "lab", d.ID, "error", err)
		}
	}

	return nil
}
