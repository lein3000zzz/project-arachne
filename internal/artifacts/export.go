package artifacts

import (
	"context"
	"slices"
	"time"
)

// Dates gives when pages were last fetched, and when they say they were
// published.
type Dates interface {
	Published(ctx context.Context, urls []string) (map[string]time.Time, error)
	Fetched(ctx context.Context, urls []string) (map[string]time.Time, error)
}

// ShowsDates dates the sources of exported versions, where the index knows.
func (s *Service) ShowsDates(dates Dates) *Service {
	s.dates = dates
	return s
}

// Export is a version to take away: its sources dated, and its Markdown with
// links to the words that bear its claims out. A version still being built
// has no Markdown yet.
func (s *Service) Export(ctx context.Context, ownerID, artifactID string, number int) (Artifact, Version, error) {
	a, err := s.store.Get(ctx, ownerID, artifactID)
	if err != nil {
		return Artifact{}, Version{}, err
	}

	v, err := s.store.Version(ctx, ownerID, artifactID, number)
	if err != nil {
		return Artifact{}, Version{}, err
	}

	v.Sources = slices.Clone(v.Sources)
	s.date(ctx, v.Sources)

	if v.Status != StatusRunning {
		v.Markdown = ExportMarkdown(a, v)
	}

	return a, v, nil
}

// date sets the sources' dates; without them the export still stands.
func (s *Service) date(ctx context.Context, sources []Source) {
	if s.dates == nil || len(sources) == 0 {
		return
	}

	urls := make([]string, len(sources))
	for i, src := range sources {
		urls[i] = src.URL
	}

	published, err := s.dates.Published(ctx, urls)
	if err != nil {
		s.logger.Warnw("Failed to read when cited pages were published", "error", err)
	}

	fetched, err := s.dates.Fetched(ctx, urls)
	if err != nil {
		s.logger.Warnw("Failed to read when cited pages were fetched", "error", err)
	}

	for i, src := range sources {
		if t, ok := published[src.URL]; ok {
			sources[i].Published = &t
		}

		if t, ok := fetched[src.URL]; ok {
			sources[i].Fetched = &t
		}
	}
}
