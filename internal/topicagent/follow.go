package topicagent

import (
	"context"
	"errors"
	"slices"
	"time"
	"web-crawler/internal/events"
	"web-crawler/internal/labs"
)

const followTimeout = time.Minute

// Follow keeps stored entries and briefings up with the evidence background work
// brings in: a mission that starts research ends long before the research does.
func (s *Service) Follow(sub events.Subscriber) (stop func()) {
	if s.store == nil {
		return func() {}
	}
	return sub.Subscribe(s.onEvidence)
}

func (s *Service) onEvidence(batch []events.Event) {
	type topic struct{ owner, lab string }

	var (
		topics []topic
		owners []string
	)
	for _, e := range batch {
		if t := (topic{e.OwnerID, e.LabID}); !slices.Contains(topics, t) {
			topics = append(topics, t)
		}
		if !slices.Contains(owners, e.OwnerID) {
			owners = append(owners, e.OwnerID)
		}
	}

	do := func(what, owner, lab string, fn func(ctx context.Context) error) {
		ctx, cancel := context.WithTimeout(s.baseCtx, followTimeout)
		defer cancel()

		// The topic may be gone by the time its work is done.
		if err := fn(ctx); err != nil && s.baseCtx.Err() == nil && !errors.Is(err, labs.ErrNotFound) {
			s.logger.Warnw("Topic agent could not follow new evidence", "step", what, "owner", owner, "lab", lab, "error", err)
		}
	}

	for _, t := range topics {
		do("entry", t.owner, t.lab, func(ctx context.Context) error {
			_, err := s.GetEntry(ctx, t.owner, t.lab)
			return err
		})
	}

	// Bridges and nested themes reach across topics, so the scan does too.
	for _, owner := range owners {
		do("briefings", owner, "", func(ctx context.Context) error {
			_, err := s.ScanAndSaveBriefings(ctx, owner)
			return err
		})
	}
}
