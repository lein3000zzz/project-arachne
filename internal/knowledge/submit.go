package knowledge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
)

// SubmitConcept stores a concept an outside agent hands in, and says whether it
// is new. It is agent_verified and rests on facts of the owner's ledger alone:
// their pages are its sources, and what counts for independent texts. An agent
// may bring its own concept up to date, never anyone else's, and asks no
// question the owner closed.
func (s *Service) SubmitConcept(ctx context.Context, ownerID string, in ConceptInput) (Concept, bool, error) {
	ownerID = strings.TrimSpace(ownerID)
	in.Kind = cmp.Or(strings.ToLower(strings.TrimSpace(in.Kind)), KindConcept)
	in.Authorship = AuthorshipAgentVerified
	in.EpistemicStatus = ""
	in.ByAgent = true
	for i, id := range in.FactIDs {
		in.FactIDs[i] = strings.ToLower(id)
	}
	in.FactIDs = normalizeStrings(in.FactIDs)

	if in.Kind == KindUserNote {
		return Concept{}, false, fmt.Errorf("%w: personal notes are for the user to write", ErrInvalid)
	}
	if len(in.FactIDs) == 0 && in.Kind != KindQuestion {
		return Concept{}, false, fmt.Errorf("%w: fact_ids are required", ErrUngrounded)
	}

	_, facts, err := s.liveEvidence(ctx, ownerID, nil, in.FactIDs)
	if err != nil {
		return Concept{}, false, err
	}
	live := make([]string, len(facts))
	in.SourceURLs = nil
	var held []string
	for i, f := range facts {
		live[i] = f.ID
		in.SourceURLs = append(in.SourceURLs, f.URL)
		held = append(held, f.TopicIDs...)
	}
	if missing := without(in.FactIDs, live); len(missing) > 0 {
		return Concept{}, false, &UnknownFactsError{FactIDs: missing}
	}

	if in.TopicIDs = normalizeStrings(in.TopicIDs); len(in.TopicIDs) == 0 {
		in.TopicIDs = held
	} else {
		themes, err := s.themeLabels(ctx, ownerID)
		if err != nil {
			return Concept{}, false, err
		}
		owned := make([]string, len(themes))
		for i, t := range themes {
			owned[i] = t.ID
		}
		if unknown := without(in.TopicIDs, owned); len(unknown) > 0 {
			return Concept{}, false, fmt.Errorf("%w: unknown topic_ids: %s", ErrInvalid, strings.Join(unknown, ", "))
		}
	}

	if !in.Contested {
		if in.Contested, err = s.contradicted(ctx, ownerID, in.FactIDs); err != nil {
			return Concept{}, false, err
		}
	}

	c, err := s.newConcept(ctx, ownerID, in)
	if err != nil {
		return Concept{}, false, err
	}
	saved, err := s.store.CreateConcept(ctx, c)
	if !errors.Is(err, ErrConflict) {
		return saved, err == nil, err
	}

	existing, err := s.store.GetConceptBySlug(ctx, ownerID, c.Slug)
	if err != nil {
		return Concept{}, false, err
	}
	settled, err := s.settled(ctx, ownerID, existing)
	if err != nil {
		return Concept{}, false, err
	}
	if settled || !ownSubmission(existing, c) {
		return Concept{}, false, fmt.Errorf("%w: %q already exists as %s (concept_id %s); relate to it instead", ErrConflict, existing.Title, existing.Authorship, existing.ID)
	}
	c.ID, c.CreatedAt = existing.ID, existing.CreatedAt
	keepAdded(&c, existing)
	saved, err = s.store.UpdateConcept(ctx, c, existing.UpdatedAt)
	return saved, false, err
}

// ownSubmission says whether c is existing again, from the same agent. One that
// gave no name owns nothing, and what a user crystallized rests on no facts.
func ownSubmission(existing, c Concept) bool {
	return existing.Authorship == AuthorshipAgentVerified && c.DriverName != "" && existing.DriverName == c.DriverName &&
		(existing.Kind == KindQuestion) == (c.Kind == KindQuestion) && (existing.Kind == KindQuestion || len(existing.FactIDs) > 0) &&
		// Titles as far apart as "C" and "C++" may share a slug.
		sameSubject(existing.Title, c.Title)
}

// UnknownFactsError lists facts that are missing, stale, or not the owner's to
// use: which of these, an agent is not told.
type UnknownFactsError struct {
	FactIDs []string
}

func (e *UnknownFactsError) Error() string {
	return "fact_ids not found among the current facts of your topics and tagged pages: " + strings.Join(e.FactIDs, ", ")
}

func (e *UnknownFactsError) Unwrap() error { return ErrUngrounded }

// SubmitEdge links concepts on an agent's word. Where CreateEdge would record
// a note, it refuses: an agent has no notes of its own. An edge already there
// stays as it is, and an answer is a proposal until the owner accepts it.
func (s *Service) SubmitEdge(ctx context.Context, ownerID string, in EdgeInput) (Edge, error) {
	ownerID = strings.TrimSpace(ownerID)
	in.Relation = strings.ToLower(strings.TrimSpace(in.Relation))
	if !ValidRelation(in.Relation) {
		return Edge{}, fmt.Errorf("%w: unknown relation %q", ErrInvalid, in.Relation)
	}

	var err error
	if in.FromConceptID, err = questionConcept(in.FromConceptID); err != nil {
		return Edge{}, err
	}
	if in.ToConceptID, err = questionConcept(in.ToConceptID); err != nil {
		return Edge{}, err
	}
	from, err := s.GetConcept(ctx, ownerID, in.FromConceptID)
	if err != nil {
		return Edge{}, fmt.Errorf("from: %w", err)
	}
	to, err := s.GetConcept(ctx, ownerID, in.ToConceptID)
	if err != nil {
		return Edge{}, fmt.Errorf("to: %w", err)
	}
	if in.Relation == RelAnswers && (to.Kind != KindQuestion || from.Kind == KindQuestion) {
		return Edge{}, fmt.Errorf("%w: answers links a concept to a question", ErrInvalid)
	}
	if !edgeHolds(from, to, in.Relation) {
		return Edge{}, fmt.Errorf("%w: a relation needs evidence at both ends, and one is a personal note", ErrUngrounded)
	}

	existing, err := s.existingEdge(ctx, ownerID, from.ID, to.ID, in.Relation)
	if !errors.Is(err, ErrNotFound) {
		return existing, err
	}
	in.Authorship = AuthorshipAgentVerified
	return s.CreateEdge(ctx, ownerID, in)
}
