package threads

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"web-crawler/internal/answer"
	"web-crawler/internal/brain"
	"web-crawler/internal/harness"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
)

const (
	EventStage = "stage"
	EventToken = "token"
	EventTurn  = "turn"
	EventError = "error"

	StageContextualizing = "contextualizing"
	StageRetrieving      = "retrieving"
	StageDecomposing     = "decomposing"
	StageAnswering       = "answering"
	StageVerifying       = "verifying"
)

// StreamEvent is emitted incrementally while AskStream executes a research turn.
type StreamEvent struct {
	Type   string        `json:"type"`
	Stage  string        `json:"stage,omitempty"`
	Detail string        `json:"detail,omitempty"`
	Text   string        `json:"text,omitempty"`
	Turn   *Turn         `json:"turn,omitempty"`
	Rail   *EvidenceRail `json:"evidence,omitempty"`
	Error  string        `json:"error,omitempty"`
}

// AskStream appends a new answer or search turn to a thread while emitting
// structured stage updates, live answer token deltas, and the final persisted
// turn plus updated EvidenceRail. Like Ask, it NEVER auto-triggers web lookup
// or topic creation; weak or empty retrieval emits a final turn with
// needs_web_lookup=true and suggested_tags.
func (s *Service) AskStream(ctx context.Context, ownerID string, threadID uuid.UUID, req AskRequest, emit func(StreamEvent)) (Turn, error) {
	return s.ask(ctx, ownerID, threadID, req, emit)
}

func (s *Service) ask(ctx context.Context, ownerID string, threadID uuid.UUID, req AskRequest, emit func(StreamEvent)) (Turn, error) {
	if s.store == nil {
		return Turn{}, ErrUnavailable
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return Turn{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if threadID == uuid.Nil {
		return Turn{}, ErrNotFound
	}

	rawQuestion := strings.TrimSpace(req.Question)
	if rawQuestion == "" {
		return Turn{}, fmt.Errorf("%w: question is required", ErrInvalid)
	}
	if utf8.RuneCountInString(rawQuestion) > maxQuestionRunes {
		return Turn{}, fmt.Errorf("%w: question must be at most %d characters", ErrInvalid, maxQuestionRunes)
	}

	cleanQuestion, inlineInc, inlineExc := ParseInlineTags(rawQuestion)
	if cleanQuestion == "" {
		return Turn{}, fmt.Errorf("%w: question is required", ErrInvalid)
	}

	if driverID := strings.TrimSpace(req.DriverID); driverID != "" {
		ctx = harness.WithDriverID(ctx, driverID)
	}

	thread, err := s.store.GetThread(ctx, ownerID, threadID)
	if err != nil {
		return Turn{}, err
	}

	existingTurns, err := s.store.ListTurns(ctx, thread.ID)
	if err != nil {
		return Turn{}, err
	}

	effInc := brain.NormalizeTags(append(slices.Clone(thread.IncludeTags), inlineInc...))
	effExc := brain.NormalizeTags(append(slices.Clone(thread.ExcludeTags), inlineExc...))

	scope, err := s.resolveScope(ctx, ownerID, thread, effInc, effExc)
	if err != nil {
		return Turn{}, err
	}

	var emitMu sync.Mutex
	safeEmit := func(ev StreamEvent) {
		if emit == nil {
			return
		}
		emitMu.Lock()
		defer emitMu.Unlock()
		emit(ev)
	}

	started := time.Now()
	nextSeq := nextTurnSeq(existingTurns)

	turn := Turn{
		ID:            uuid.New(),
		ThreadID:      thread.ID,
		Seq:           nextSeq,
		Kind:          KindAnswer,
		Question:      rawQuestion,
		ResolvedQuery: cleanQuestion,
		RoutedMode:    ModeAnswer,
		SuggestedTags: []string{},
		Sources:       []answer.Source{},
		Conflicts:     []answer.Conflict{},
		Hops:          []answer.SubHop{},
		Counter:       []weblookup.CounterFinding{},
		ScopeSummary:  scope.Summary,
	}

	// Short-circuit before any LLM call when the selected tag scope has zero pages.
	if !req.SearchOnly && scope.Scoped && scope.MatchingPages == 0 {
		turn.Weak = true
		turn.Abstained = true
		turn.NeedsWebLookup = true
		turn.SuggestedTags = answer.SuggestTagsForQuery(cleanQuestion)
		turn.DurationMs = time.Since(started).Milliseconds()

		saved, err := s.saveTurnAndTitle(ctx, ownerID, thread, cleanQuestion, turn)
		if err != nil {
			return Turn{}, err
		}
		emitFinalTurn(safeEmit, existingTurns, saved)
		return saved, nil
	}

	// Contextualize follow-up queries only when prior turns exist and cues trigger.
	resolvedQuery := cleanQuestion
	prior := buildPriorTurns(existingTurns)
	if len(prior) > 0 && answer.NeedsContextualization(cleanQuestion) {
		safeEmit(StreamEvent{
			Type:   EventStage,
			Stage:  StageContextualizing,
			Detail: "Contextualizing follow-up query",
		})
		rewritten, _ := answer.ContextualizeQuery(ctx, s.chat, cleanQuestion, prior)
		resolvedQuery = rewritten
	}
	turn.ResolvedQuery = resolvedQuery

	switch {
	case req.SearchOnly:
		if s.searcher == nil {
			return Turn{}, fmt.Errorf("%w: search is not configured", ErrUnavailable)
		}
		turn.Kind = KindSearch
		turn.RoutedMode = ModeSearch

		if scope.Scoped && scope.MatchingPages == 0 {
			turn.Weak = true
			turn.NeedsWebLookup = true
			turn.SuggestedTags = answer.SuggestTagsForQuery(resolvedQuery)
		} else {
			safeEmit(StreamEvent{
				Type:   EventStage,
				Stage:  StageRetrieving,
				Detail: retrievingDetail(scope),
			})
			searchReq := retrieval.Request{
				Query: resolvedQuery,
				Mode:  retrieval.ModeHybrid,
				Limit: defaultSearchLim,
				URLs:  scopedURLs(scope),
			}
			results, err := s.searcher.Search(ctx, searchReq)
			if err != nil {
				return Turn{}, err
			}
			sources := make([]answer.Source, len(results))
			for i, r := range results {
				sources[i] = answer.Source{
					N:      i + 1,
					InLab:  scope.Scoped,
					Result: r,
				}
			}
			turn.Sources = sources
			if len(sources) == 0 {
				turn.Weak = true
				turn.NeedsWebLookup = true
				turn.SuggestedTags = answer.SuggestTagsForQuery(resolvedQuery)
			}
		}

	case answer.ShouldDecompose(resolvedQuery):
		if s.answer == nil {
			return Turn{}, fmt.Errorf("%w: answering is not configured", ErrUnavailable)
		}
		turn.RoutedMode = ModeDecompose

		safeEmit(StreamEvent{
			Type:   EventStage,
			Stage:  StageRetrieving,
			Detail: retrievingDetail(scope),
		})
		safeEmit(StreamEvent{
			Type:   EventStage,
			Stage:  StageDecomposing,
			Detail: "Decomposing multi-part question",
		})

		ansReq := answer.Request{
			Query:   resolvedQuery,
			OwnerID: ownerID,
			LabURLs: scopedURLs(scope),
			LabOnly: scope.Scoped,
			Mode:    retrieval.ModeHybrid,
			Note:    s.leadsNote(ctx, ownerID, resolvedQuery, thread.liveTopics(), effInc, effExc, scope),
		}
		dec, err := s.answer.Decompose(ctx, ansReq)
		if errors.Is(err, answer.ErrNoSources) {
			turn.Weak = true
			turn.Abstained = true
			turn.NeedsWebLookup = true
			turn.SuggestedTags = answer.SuggestTagsForQuery(resolvedQuery)
		} else if err != nil {
			return Turn{}, err
		} else {
			turn.AnswerText = dec.Answer
			turn.Sources = nonNilSources(dec.Sources)
			turn.Hops = nonNilHops(dec.Hops)
			turn.Model = dec.Model
			turn.Weak = dec.AllInsufficient || len(dec.Sources) == 0
			turn.Abstained = dec.AllInsufficient || dec.PartialAbstention
			turn.NeedsWebLookup = turn.Weak || turn.Abstained || len(dec.Sources) == 0
			if turn.NeedsWebLookup {
				turn.SuggestedTags = answer.SuggestTagsForQuery(resolvedQuery)
			}
		}

	default:
		if s.answer == nil {
			return Turn{}, fmt.Errorf("%w: answering is not configured", ErrUnavailable)
		}
		turn.RoutedMode = ModeAnswer

		safeEmit(StreamEvent{
			Type:   EventStage,
			Stage:  StageRetrieving,
			Detail: retrievingDetail(scope),
		})

		ansReq := answer.Request{
			Query:   resolvedQuery,
			OwnerID: ownerID,
			LabURLs: scopedURLs(scope),
			LabOnly: scope.Scoped,
			Mode:    retrieval.ModeHybrid,
			Note:    s.leadsNote(ctx, ownerID, resolvedQuery, thread.liveTopics(), effInc, effExc, scope),
		}

		var (
			stageMu          sync.Mutex
			answeringEmitted bool
		)
		emitAnswering := func(detail string) {
			stageMu.Lock()
			already := answeringEmitted
			answeringEmitted = true
			stageMu.Unlock()
			if !already {
				safeEmit(StreamEvent{
					Type:   EventStage,
					Stage:  StageAnswering,
					Detail: detail,
				})
			}
		}

		var events answer.Events
		if emit != nil {
			events = answer.Events{
				Sources: func(sources []answer.Source) error {
					if err := ctx.Err(); err != nil {
						return err
					}
					if len(sources) > 0 {
						emitAnswering(fmt.Sprintf("Reading %d %s", len(sources), pluralWord(len(sources), "source", "sources")))
					}
					return nil
				},
				Delta: func(text string) error {
					if err := ctx.Err(); err != nil {
						return err
					}
					emitAnswering("Writing answer")
					if text != "" {
						safeEmit(StreamEvent{
							Type: EventToken,
							Text: text,
						})
					}
					return nil
				},
			}
		}

		res, err := s.answer.Answer(ctx, ansReq, events)
		if errors.Is(err, answer.ErrNoSources) {
			turn.Weak = true
			turn.Abstained = true
			turn.NeedsWebLookup = true
			turn.SuggestedTags = answer.SuggestTagsForQuery(resolvedQuery)
		} else if err != nil {
			return Turn{}, err
		} else {
			if emit != nil {
				if len(res.Sources) > 0 {
					emitAnswering(fmt.Sprintf("Reading %d %s", len(res.Sources), pluralWord(len(res.Sources), "source", "sources")))
				} else {
					emitAnswering("Writing answer")
				}
			}

			if s.answer.Verifying() {
				safeEmit(StreamEvent{
					Type:   EventStage,
					Stage:  StageVerifying,
					Detail: "Verifying claims against sources",
				})
			}

			v := s.verifyAnswer(ctx, res)
			abstained := v.Abstain != nil && v.Abstain.Recommend
			weak := res.Weak || len(res.Sources) == 0

			turn.AnswerText = res.Answer
			turn.Sources = nonNilSources(res.Sources)
			turn.Verification = &v
			turn.Conflicts = nonNilConflicts(v.Conflicts)
			turn.Model = res.Model
			turn.Weak = weak
			turn.Abstained = abstained
			turn.NeedsWebLookup = weak || abstained || len(res.Sources) == 0
			if turn.NeedsWebLookup {
				turn.SuggestedTags = answer.SuggestTagsForQuery(resolvedQuery)
			}
		}
	}

	if !req.SearchOnly {
		s.stampTurn(ctx, &turn, req.DriverID)
	}

	turn.DurationMs = time.Since(started).Milliseconds()

	saved, err := s.saveTurnAndTitle(ctx, ownerID, thread, cleanQuestion, turn)
	if err != nil {
		return Turn{}, err
	}

	emitFinalTurn(safeEmit, existingTurns, saved)

	return saved, nil
}

func emitFinalTurn(emit func(StreamEvent), existingTurns []Turn, saved Turn) {
	allTurns := make([]Turn, 0, len(existingTurns)+1)
	allTurns = append(allTurns, existingTurns...)
	allTurns = append(allTurns, saved)
	rail := BuildEvidenceRail(allTurns)
	turnCopy := saved
	emit(StreamEvent{
		Type: EventTurn,
		Turn: &turnCopy,
		Rail: &rail,
	})
}

func retrievingDetail(scope brain.ScopeResolution) string {
	if summary := strings.TrimSpace(scope.Summary); summary != "" {
		return "Searching " + summary
	}
	return "Searching knowledge base"
}
