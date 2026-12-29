package threads

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"web-crawler/internal/answer"
	"web-crawler/internal/brain"
	"web-crawler/internal/harness"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/topicagent"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
)

const (
	defaultListLimit  = 50
	maxListLimit      = 200
	defaultSearchLim  = 10
	maxTitleRunes     = 120
	autoTitleRunes    = 72
	maxClaimFromTurn  = 400
	maxQuestionRunes  = 2000
	tagAssignedThread = "thread"
	maxScopeTopics    = 20
)

// BrainService is implemented directly by *brain.Service.
type BrainService interface {
	Resolve(ctx context.Context, ownerID string, filter brain.ScopeFilter) (brain.ScopeResolution, error)
	SetPageTags(ctx context.Context, ownerID string, pageURL string, tags []string) ([]string, error)
	SetTopicTags(ctx context.Context, ownerID string, topicID uuid.UUID, tags []string) ([]string, error)
	TagPage(ctx context.Context, ownerID string, topicID uuid.UUID, pageURL, assignedBy string) error
}

// Optional extensions implemented by *brain.Service for deterministic agent tagging.
type topicAutoTagger interface {
	RecomputeTopicTags(ctx context.Context, ownerID string, topicID uuid.UUID) ([]string, error)
}

type tagLister interface {
	ListTags(ctx context.Context, ownerID string) ([]brain.TagSummary, error)
}

// AnswerService is implemented directly by *answer.Service.
type AnswerService interface {
	Answer(ctx context.Context, req answer.Request, events answer.Events) (answer.Result, error)
	Verify(ctx context.Context, res answer.Result, events answer.VerifyEvents) (answer.Verification, error)
	Verifying() bool
	Decompose(ctx context.Context, req answer.Request) (answer.DecomposeResult, error)
	Compare(ctx context.Context, req answer.Request) (answer.CompareResult, error)
}

// Searcher runs hybrid KB retrieval for search-only turns.
type Searcher interface {
	Search(ctx context.Context, req retrieval.Request) ([]retrieval.Result, error)
}

// WebLookupService is implemented directly by *weblookup.Service.
type WebLookupService interface {
	Look(ctx context.Context, userID, question string, events weblookup.Events) ([]string, error)
}

// CounterService is implemented directly by *weblookup.Service.
type CounterService interface {
	FindCounter(ctx context.Context, userID string, req weblookup.CounterRequest) (weblookup.CounterResult, error)
}

// TopicCreator is implemented directly by *labs.Service.
type TopicCreator interface {
	Create(ctx context.Context, ownerID, name, topic string, sources []labs.SourceRequest, engines []string) (labs.Detail, error)
	AddSources(ctx context.Context, ownerID, labID string, sources []labs.SourceRequest) (labs.Detail, error)
}

// IntentSetter is implemented directly by *topicagent.Service.
type IntentSetter interface {
	SetIntent(ctx context.Context, ownerID, labID, preset, custom string) (topicagent.Intent, error)
}

// ChatClient aliases llm.Client for follow-up coreference query rewriting and
// second-opinion synthesis.
type ChatClient = llm.Client

// DriverInfoResolver reports which agent driver and model will answer a request
// for ctx. *harness.DriverRouter implements this interface.
type DriverInfoResolver = harness.DriverInfoResolver

// Deps wires injectable dependencies into Service. Only Store is required;
// optional capabilities report ErrUnavailable when invoked without wiring.
type Deps struct {
	Store     Store
	Brain     BrainService
	Answer    AnswerService
	Searcher  Searcher
	WebLookup WebLookupService
	Counter   CounterService
	Topics    TopicCreator
	Intents   IntentSetter
	Chat      ChatClient
	Leads     LeadSource
}

type Service struct {
	store     Store
	brain     BrainService
	answer    AnswerService
	searcher  Searcher
	webLookup WebLookupService
	counter   CounterService
	topics    TopicCreator
	intents   IntentSetter
	chat      ChatClient
	leads     LeadSource
}

func NewService(deps Deps) *Service {
	return &Service{
		store:     deps.Store,
		brain:     deps.Brain,
		answer:    deps.Answer,
		searcher:  deps.Searcher,
		webLookup: deps.WebLookup,
		counter:   deps.Counter,
		topics:    deps.Topics,
		intents:   deps.Intents,
		chat:      deps.Chat,
		leads:     deps.Leads,
	}
}

func (s *Service) List(ctx context.Context, ownerID string, limit int) ([]Thread, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	if limit <= 0 {
		limit = defaultListLimit
	} else if limit > maxListLimit {
		limit = maxListLimit
	}

	list, err := s.store.ListThreads(ctx, ownerID, limit)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return []Thread{}, nil
	}

	for i := range list {
		list[i].IncludeTags = nonNilStrings(list[i].IncludeTags)
		list[i].ExcludeTags = nonNilStrings(list[i].ExcludeTags)
		list[i].MatchMode = brain.NormalizeMatch(list[i].MatchMode)
		list[i].IncludeTopicIDs = nonNilTopics(list[i].IncludeTopicIDs)
	}

	return list, nil
}

func (s *Service) Create(ctx context.Context, ownerID string, req CreateRequest) (Thread, error) {
	if s.store == nil {
		return Thread{}, ErrUnavailable
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return Thread{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	if err := brain.ValidateMatch(req.MatchMode); err != nil {
		return Thread{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	title, err := cleanTitle(req.Title)
	if err != nil {
		return Thread{}, err
	}

	var topicID *uuid.UUID
	if req.TopicID != nil && *req.TopicID != uuid.Nil {
		id := *req.TopicID
		topicID = &id
	}

	scopeTopics, err := cleanScopeTopics(req.IncludeTopicIDs)
	if err != nil {
		return Thread{}, err
	}

	now := time.Now().UTC()
	thread := Thread{
		ID:              uuid.New(),
		OwnerID:         ownerID,
		Title:           title,
		IncludeTags:     nonNilStrings(brain.NormalizeTags(req.IncludeTags)),
		ExcludeTags:     nonNilStrings(brain.NormalizeTags(req.ExcludeTags)),
		MatchMode:       brain.NormalizeMatch(req.MatchMode),
		IncludeTopicIDs: scopeTopics,
		TopicID:         topicID,
		CreatedAt:       now,
		UpdatedAt:       now,
		Turns:           []Turn{},
		Evidence:        emptyEvidenceRail(),
	}

	created, err := s.store.CreateThread(ctx, thread)
	if err != nil {
		return Thread{}, err
	}

	created.IncludeTags = nonNilStrings(created.IncludeTags)
	created.ExcludeTags = nonNilStrings(created.ExcludeTags)
	created.MatchMode = brain.NormalizeMatch(created.MatchMode)
	created.IncludeTopicIDs = nonNilTopics(created.IncludeTopicIDs)
	created.Turns = []Turn{}
	created.Evidence = emptyEvidenceRail()

	return created, nil
}

func (s *Service) Get(ctx context.Context, ownerID string, threadID uuid.UUID) (Thread, error) {
	if s.store == nil {
		return Thread{}, ErrUnavailable
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return Thread{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if threadID == uuid.Nil {
		return Thread{}, ErrNotFound
	}

	thread, err := s.store.GetThread(ctx, ownerID, threadID)
	if err != nil {
		return Thread{}, err
	}

	turns, err := s.store.ListTurns(ctx, thread.ID)
	if err != nil {
		return Thread{}, err
	}
	if turns == nil {
		turns = []Turn{}
	}

	rail := BuildEvidenceRail(turns)
	thread.IncludeTags = nonNilStrings(thread.IncludeTags)
	thread.ExcludeTags = nonNilStrings(thread.ExcludeTags)
	thread.MatchMode = brain.NormalizeMatch(thread.MatchMode)
	thread.IncludeTopicIDs = nonNilTopics(thread.IncludeTopicIDs)
	thread.Turns = turns
	thread.TurnCount = len(turns)
	thread.Evidence = rail
	thread.SourceCount = len(rail.Sources)

	return thread, nil
}

func (s *Service) Delete(ctx context.Context, ownerID string, threadID uuid.UUID) error {
	if s.store == nil {
		return ErrUnavailable
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if threadID == uuid.Nil {
		return ErrNotFound
	}

	return s.store.DeleteThread(ctx, ownerID, threadID)
}

func (s *Service) UpdateScope(ctx context.Context, ownerID string, threadID uuid.UUID, scope ScopeUpdate) (Thread, error) {
	if s.store == nil {
		return Thread{}, ErrUnavailable
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return Thread{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if threadID == uuid.Nil {
		return Thread{}, ErrNotFound
	}
	if err := brain.ValidateMatch(scope.MatchMode); err != nil {
		return Thread{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	scope.IncludeTags = nonNilStrings(brain.NormalizeTags(scope.IncludeTags))
	scope.ExcludeTags = nonNilStrings(brain.NormalizeTags(scope.ExcludeTags))
	scope.MatchMode = brain.NormalizeMatch(scope.MatchMode)
	if scope.IncludeTopicIDs != nil {
		topics, err := cleanScopeTopics(*scope.IncludeTopicIDs)
		if err != nil {
			return Thread{}, err
		}
		scope.IncludeTopicIDs = &topics
	}

	if _, err := s.store.UpdateThreadScope(ctx, ownerID, threadID, scope); err != nil {
		return Thread{}, err
	}

	return s.Get(ctx, ownerID, threadID)
}

// Ask appends a new answer or search turn to a thread. It NEVER auto-triggers
// web lookup or topic creation; weak or empty retrieval sets needs_web_lookup
// and suggested_tags so the UI can offer explicit user choices.
func (s *Service) Ask(ctx context.Context, ownerID string, threadID uuid.UUID, req AskRequest) (Turn, error) {
	return s.ask(ctx, ownerID, threadID, req, nil)
}

// FetchAndAnswer performs an explicit user-triggered web lookup, tags newly
// fetched pages if requested, answers strictly over those newly fetched pages,
// and appends a web_fetch turn with needs_web_lookup=false.
func (s *Service) FetchAndAnswer(ctx context.Context, ownerID string, threadID uuid.UUID, req FetchRequest) (FetchResult, error) {
	if s.store == nil {
		return FetchResult{}, ErrUnavailable
	}
	if s.webLookup == nil {
		return FetchResult{}, weblookup.ErrUnavailable
	}
	if s.answer == nil {
		return FetchResult{}, fmt.Errorf("%w: answering is not configured", ErrUnavailable)
	}

	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return FetchResult{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if threadID == uuid.Nil {
		return FetchResult{}, ErrNotFound
	}

	thread, err := s.store.GetThread(ctx, ownerID, threadID)
	if err != nil {
		return FetchResult{}, err
	}

	existingTurns, err := s.store.ListTurns(ctx, thread.ID)
	if err != nil {
		return FetchResult{}, err
	}

	question, asked, err := resolveFetchQuestion(req, existingTurns)
	if err != nil {
		return FetchResult{}, err
	}
	leadsNote := s.fetchLeadsNote(ctx, ownerID, question, asked, thread)

	tags := nonNilStrings(brain.NormalizeTags(req.Tags))
	started := time.Now()

	fetchedURLs, err := s.webLookup.Look(ctx, ownerID, question, weblookup.Events{})
	if err != nil {
		return FetchResult{}, err
	}
	if len(fetchedURLs) == 0 {
		return FetchResult{}, weblookup.ErrNothingFound
	}

	if s.brain != nil && len(tags) > 0 {
		for _, u := range fetchedURLs {
			if _, err := s.brain.SetPageTags(ctx, ownerID, u, tags); err != nil {
				return FetchResult{}, err
			}
		}
	}

	turn := Turn{
		ID:             uuid.New(),
		ThreadID:       thread.ID,
		Seq:            nextTurnSeq(existingTurns),
		Kind:           KindWebFetch,
		Question:       question,
		ResolvedQuery:  question,
		RoutedMode:     ModeAnswer,
		NeedsWebLookup: false,
		SuggestedTags:  tags,
		Sources:        []answer.Source{},
		Conflicts:      []answer.Conflict{},
		Hops:           []answer.SubHop{},
		Counter:        []weblookup.CounterFinding{},
		ScopeSummary:   fmt.Sprintf("Web lookup · %d %s", len(fetchedURLs), pluralWord(len(fetchedURLs), "source", "sources")),
	}

	res, err := s.answer.Answer(ctx, answer.Request{
		Query:   question,
		OwnerID: ownerID,
		LabURLs: fetchedURLs,
		LabOnly: true,
		Fresh:   true,
		Mode:    retrieval.ModeHybrid,
		Note:    leadsNote,
	}, answer.Events{})
	if errors.Is(err, answer.ErrNoSources) {
		turn.Weak = true
		turn.Abstained = true
	} else if err != nil {
		return FetchResult{}, err
	} else {
		v := s.verifyAnswer(ctx, res)
		turn.AnswerText = res.Answer
		turn.Sources = nonNilSources(res.Sources)
		turn.Verification = &v
		turn.Conflicts = nonNilConflicts(v.Conflicts)
		turn.Model = res.Model
		turn.Weak = res.Weak || len(res.Sources) == 0
		turn.Abstained = v.Abstain != nil && v.Abstain.Recommend
	}

	s.stampTurn(ctx, &turn, "")

	if len(tags) == 0 {
		tags = s.autoTagFetchedPages(ctx, ownerID, question, fetchedURLs, turn.Sources)
		turn.SuggestedTags = tags
	}

	turn.DurationMs = time.Since(started).Milliseconds()

	saved, err := s.saveTurnAndTitle(ctx, ownerID, thread, question, turn)
	if err != nil {
		return FetchResult{}, err
	}

	return FetchResult{
		Turn:        saved,
		FetchedURLs: fetchedURLs,
		Tags:        tags,
	}, nil
}

// Challenge runs an explicit user-triggered counter-evidence search and appends
// a counter turn with structured findings.
func (s *Service) Challenge(ctx context.Context, ownerID string, threadID uuid.UUID, req ChallengeRequest) (Turn, error) {
	if s.store == nil {
		return Turn{}, ErrUnavailable
	}
	if s.counter == nil {
		return Turn{}, weblookup.ErrUnavailable
	}

	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return Turn{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if threadID == uuid.Nil {
		return Turn{}, ErrNotFound
	}

	thread, err := s.store.GetThread(ctx, ownerID, threadID)
	if err != nil {
		return Turn{}, err
	}

	existingTurns, err := s.store.ListTurns(ctx, thread.ID)
	if err != nil {
		return Turn{}, err
	}

	claim, ctxText, err := resolveChallengeClaim(req, existingTurns)
	if err != nil {
		return Turn{}, err
	}

	started := time.Now()
	res, err := s.counter.FindCounter(ctx, ownerID, weblookup.CounterRequest{
		Claim:   claim,
		Context: ctxText,
	})
	if err != nil {
		return Turn{}, err
	}

	findings := nonNilCounters(res.Findings)
	turn := Turn{
		ID:             uuid.New(),
		ThreadID:       thread.ID,
		Seq:            nextTurnSeq(existingTurns),
		Kind:           KindCounter,
		Question:       claim,
		ResolvedQuery:  claim,
		RoutedMode:     ModeSearch,
		AnswerText:     summarizeCounterFindings(findings),
		NeedsWebLookup: false,
		SuggestedTags:  []string{},
		Sources:        []answer.Source{},
		Conflicts:      []answer.Conflict{},
		Hops:           []answer.SubHop{},
		Counter:        findings,
		DurationMs:     time.Since(started).Milliseconds(),
	}

	return s.store.AppendTurn(ctx, turn)
}

// CompareTurn runs an explicit user-triggered Raw RAG vs Arachne Harness
// comparison on an existing turn and persists the diff on that turn.
func (s *Service) CompareTurn(ctx context.Context, ownerID string, threadID, turnID uuid.UUID) (answer.CompareResult, error) {
	if s.store == nil {
		return answer.CompareResult{}, ErrUnavailable
	}
	if s.answer == nil {
		return answer.CompareResult{}, fmt.Errorf("%w: answering is not configured", ErrUnavailable)
	}

	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return answer.CompareResult{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if threadID == uuid.Nil {
		return answer.CompareResult{}, ErrNotFound
	}
	if turnID == uuid.Nil {
		return answer.CompareResult{}, ErrTurnNotFound
	}

	thread, err := s.store.GetThread(ctx, ownerID, threadID)
	if err != nil {
		return answer.CompareResult{}, err
	}

	turn, err := s.store.GetTurn(ctx, thread.ID, turnID)
	if err != nil {
		return answer.CompareResult{}, err
	}

	query := strings.TrimSpace(turn.ResolvedQuery)
	if query == "" {
		query = strings.TrimSpace(turn.Question)
	}
	if query == "" {
		return answer.CompareResult{}, fmt.Errorf("%w: turn has no query to compare", ErrInvalid)
	}

	scope, err := s.resolveScope(ctx, ownerID, thread, thread.IncludeTags, thread.ExcludeTags)
	if err != nil {
		return answer.CompareResult{}, err
	}

	cmpRes, err := s.answer.Compare(ctx, answer.Request{
		Query:   query,
		OwnerID: ownerID,
		LabURLs: scopedURLs(scope),
		LabOnly: scope.Scoped,
		Mode:    retrieval.ModeHybrid,
	})
	if err != nil {
		return answer.CompareResult{}, err
	}

	if err := s.store.UpdateTurnCompare(ctx, thread.ID, turn.ID, cmpRes); err != nil {
		return answer.CompareResult{}, err
	}

	return cmpRes, nil
}

// SecondOpinion runs an alternative agent driver strictly over an existing
// turn's frozen sources and conflicts, appends the resulting verdict to the
// turn's EpistemicStamp, and persists it.
func (s *Service) SecondOpinion(ctx context.Context, ownerID, threadID, turnID, driverID string) (harness.SecondOpinion, error) {
	if s.store == nil {
		return harness.SecondOpinion{}, ErrUnavailable
	}
	if s.chat == nil {
		return harness.SecondOpinion{}, fmt.Errorf("%w: chat client is not configured", ErrUnavailable)
	}

	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return harness.SecondOpinion{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	threadUUID, err := uuid.Parse(strings.TrimSpace(threadID))
	if err != nil || threadUUID == uuid.Nil {
		return harness.SecondOpinion{}, ErrNotFound
	}
	turnUUID, err := uuid.Parse(strings.TrimSpace(turnID))
	if err != nil || turnUUID == uuid.Nil {
		return harness.SecondOpinion{}, ErrTurnNotFound
	}

	thread, err := s.store.GetThread(ctx, ownerID, threadUUID)
	if err != nil {
		return harness.SecondOpinion{}, err
	}

	turn, err := s.store.GetTurn(ctx, thread.ID, turnUUID)
	if err != nil {
		return harness.SecondOpinion{}, err
	}

	req := buildSecondOpinionRequest(turn, strings.TrimSpace(driverID))
	callCtx := ctx
	if req.DriverID != "" {
		callCtx = harness.WithDriverID(callCtx, req.DriverID)
	}

	opinion, err := harness.RunSecondOpinion(callCtx, s.chat, req)
	if err != nil {
		return harness.SecondOpinion{}, err
	}

	var stamp TurnEpistemicStamp
	if turn.EpistemicStamp != nil {
		stamp = *turn.EpistemicStamp
		stamp.SecondOpinions = append([]harness.SecondOpinion(nil), turn.EpistemicStamp.SecondOpinions...)
	} else {
		stamp = *computeTurnEpistemicStamp(turn, turn.Model, time.Now().UTC())
	}
	stamp.SecondOpinions = append(stamp.SecondOpinions, opinion)

	if err := s.store.UpdateTurnEpistemicStamp(ctx, turn.ID, stamp); err != nil {
		return harness.SecondOpinion{}, err
	}

	return opinion, nil
}

func (s *Service) resolveDriverInfo(ctx context.Context, requestedDriverID string) (driverID, driverName, model string) {
	if resolver, ok := s.chat.(DriverInfoResolver); ok {
		driverID, driverName, model = resolver.ResolveDriverInfo(ctx)
	}
	if driverID == "" {
		driverID = strings.TrimSpace(requestedDriverID)
	}
	if model == "" && s.chat != nil {
		model = llm.ModelOf(ctx, s.chat)
	}
	return driverID, driverName, model
}

func (s *Service) stampTurn(ctx context.Context, turn *Turn, requestedDriverID string) {
	driverID, driverName, resolvedModel := s.resolveDriverInfo(ctx, requestedDriverID)
	turn.DriverID = driverID
	turn.DriverName = driverName
	if turn.Model == "" && resolvedModel != "" {
		turn.Model = resolvedModel
	}
	turn.EpistemicStamp = computeTurnEpistemicStamp(*turn, resolvedModel, time.Now().UTC())
}

func buildSecondOpinionRequest(turn Turn, driverID string) harness.SecondOpinionRequest {
	sources := make([]harness.FrozenSource, 0, len(turn.Sources))
	for i, src := range turn.Sources {
		idx := src.N
		if idx <= 0 {
			idx = i + 1
		}
		snippet := strings.TrimSpace(src.Snippet)
		if len(src.Excerpts) > 0 {
			parts := make([]string, 0, len(src.Excerpts)+1)
			if snippet != "" {
				parts = append(parts, snippet)
			}
			for _, ex := range src.Excerpts {
				if trimmed := strings.TrimSpace(ex); trimmed != "" && trimmed != snippet {
					parts = append(parts, trimmed)
				}
			}
			snippet = strings.Join(parts, "\n")
		}
		pub := ""
		if src.Published != nil {
			pub = src.Published.UTC().Format("2006-01-02")
		}
		sources = append(sources, harness.FrozenSource{
			Index:       idx,
			URL:         src.URL,
			Title:       src.Title,
			Domain:      sourceDomain(src.Host, src.URL),
			Snippet:     snippet,
			PublishedAt: pub,
		})
	}

	rawConflicts := turn.Conflicts
	if len(rawConflicts) == 0 && turn.Verification != nil {
		rawConflicts = turn.Verification.Conflicts
	}
	conflicts := make([]harness.FrozenConflict, 0, len(rawConflicts))
	for _, c := range rawConflicts {
		about := strings.TrimSpace(c.About)
		claimA := fmt.Sprintf("Source [%d]", c.A)
		claimB := fmt.Sprintf("Source [%d]", c.B)
		if about != "" {
			claimA += ": " + about
			claimB += ": " + about
		}
		conflicts = append(conflicts, harness.FrozenConflict{
			ClaimA: claimA,
			ClaimB: claimB,
			QuoteA: c.QuoteA,
			QuoteB: c.QuoteB,
		})
	}

	return harness.SecondOpinionRequest{
		Question:      turn.Question,
		ResolvedQuery: turn.ResolvedQuery,
		Sources:       sources,
		Conflicts:     conflicts,
		DriverID:      driverID,
	}
}

// PromoteToTopic creates a persistent Topic (Lab) from a thread, sets its tags
// and intent, links every cited URL from the thread's EvidenceRail, and records
// the linked topic_id on the thread.
func (s *Service) PromoteToTopic(ctx context.Context, ownerID string, threadID uuid.UUID, req PromoteRequest) (PromoteResult, error) {
	if s.store == nil {
		return PromoteResult{}, ErrUnavailable
	}
	if s.topics == nil {
		return PromoteResult{}, fmt.Errorf("%w: topics are not available", ErrUnavailable)
	}

	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return PromoteResult{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if threadID == uuid.Nil {
		return PromoteResult{}, ErrNotFound
	}

	thread, err := s.Get(ctx, ownerID, threadID)
	if err != nil {
		return PromoteResult{}, err
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = strings.TrimSpace(thread.Title)
	}
	if name == "" {
		return PromoteResult{}, fmt.Errorf("%w: name is required", ErrInvalid)
	}

	hasIntent := strings.TrimSpace(req.IntentPreset) != "" || strings.TrimSpace(req.CustomIntent) != ""
	if hasIntent {
		if _, err := topicagent.NormalizeIntent(req.IntentPreset, req.CustomIntent); err != nil {
			return PromoteResult{}, err
		}
	}

	detail, err := s.topics.Create(ctx, ownerID, name, strings.TrimSpace(req.Description), nil, nil)
	if err != nil {
		return PromoteResult{}, err
	}

	topicID, err := uuid.Parse(detail.ID)
	if err != nil {
		return PromoteResult{}, fmt.Errorf("parsing created topic id: %w", err)
	}

	tags := brain.NormalizeTags(req.Tags)
	if len(tags) == 0 {
		tags = brain.NormalizeTags(thread.IncludeTags)
	}
	savedTags := nonNilStrings(tags)

	if s.brain != nil && len(tags) > 0 {
		savedTags, err = s.brain.SetTopicTags(ctx, ownerID, topicID, tags)
		if err != nil {
			return PromoteResult{}, err
		}
	}

	if s.intents != nil && hasIntent {
		if _, err := s.intents.SetIntent(ctx, ownerID, detail.ID, req.IntentPreset, req.CustomIntent); err != nil {
			return PromoteResult{}, err
		}
	}

	urls := make([]string, 0, len(thread.Evidence.Sources))
	for _, src := range thread.Evidence.Sources {
		if u := strings.TrimSpace(src.URL); u != "" {
			urls = append(urls, u)
		}
	}

	sourcesLinked := 0
	if s.brain != nil {
		for _, u := range urls {
			if err := s.brain.TagPage(ctx, ownerID, topicID, u, tagAssignedThread); err == nil {
				sourcesLinked++
			}
		}
	}

	// Best-effort lab source registration so pages also appear in lab source lists
	// when crawling is enabled; ignore crawling-disabled or duplicate errors.
	if len(urls) > 0 {
		reqs := make([]labs.SourceRequest, len(urls))
		for i, u := range urls {
			reqs[i] = labs.SourceRequest{URL: u, Scope: labs.ScopePage}
		}
		if _, err := s.topics.AddSources(ctx, ownerID, detail.ID, reqs); err == nil && s.brain == nil {
			sourcesLinked = len(urls)
		}
	}

	if retagger, ok := s.brain.(topicAutoTagger); ok {
		if computed, err := retagger.RecomputeTopicTags(ctx, ownerID, topicID); err == nil {
			savedTags = nonNilStrings(computed)
		}
	}

	if err := s.store.SetThreadTopic(ctx, ownerID, thread.ID, topicID); err != nil {
		return PromoteResult{}, err
	}

	return PromoteResult{
		TopicID:       topicID,
		Name:          detail.Name,
		Tags:          nonNilStrings(savedTags),
		SourcesLinked: sourcesLinked,
	}, nil
}

func (s *Service) autoTagFetchedPages(ctx context.Context, ownerID, query string, fetchedURLs []string, sources []answer.Source) []string {
	titleByURL := make(map[string]string, len(sources))
	for _, src := range sources {
		if u := strings.TrimSpace(src.URL); u != "" && strings.TrimSpace(src.Title) != "" {
			titleByURL[u] = src.Title
		}
	}

	var existingCanonical []string
	if lister, ok := s.brain.(tagLister); ok {
		if summaries, err := lister.ListTags(ctx, ownerID); err == nil {
			existingCanonical = make([]string, 0, len(summaries))
			for _, ts := range summaries {
				if ts.Tag != "" {
					existingCanonical = append(existingCanonical, ts.Tag)
				}
			}
		}
	}

	var collected []string
	for _, u := range fetchedURLs {
		pageTags := brain.ComputePageTags(titleByURL[u], query, existingCanonical)
		if len(pageTags) == 0 {
			continue
		}
		if s.brain != nil {
			if saved, err := s.brain.SetPageTags(ctx, ownerID, u, pageTags); err == nil {
				collected = append(collected, saved...)
				continue
			}
		}
		collected = append(collected, pageTags...)
	}

	return nonNilStrings(brain.NormalizeTags(collected))
}

// resolveScope finds the pages a thread's questions are answered from. Without
// the topics it was scoped to, a thread has none, rather than all there are.
func (s *Service) resolveScope(ctx context.Context, ownerID string, thread Thread, includeTags, excludeTags []string) (brain.ScopeResolution, error) {
	matchMode := brain.NormalizeMatch(thread.MatchMode)
	if thread.scopeDeleted(includeTags) {
		return brain.ScopeResolution{Scoped: true, Match: matchMode, PageURLs: []string{}, Summary: "a deleted topic · 0 sources"}, nil
	}
	if s.brain == nil {
		return brain.ScopeResolution{Match: matchMode}, nil
	}

	return s.brain.Resolve(ctx, ownerID, brain.ScopeFilter{
		Include:     thread.liveTopics(),
		IncludeTags: includeTags,
		ExcludeTags: excludeTags,
		Match:       matchMode,
	})
}

func (s *Service) verifyAnswer(ctx context.Context, res answer.Result) answer.Verification {
	if s.answer.Verifying() {
		v, err := s.answer.Verify(ctx, res, answer.VerifyEvents{})
		if err == nil {
			if v.Abstain == nil {
				v.Abstain = answer.Assess(res, v)
			}
			return v
		}
	}

	parts, claims := answer.Split(res.Answer, len(res.Sources))
	v := answer.Verification{
		Parts:  parts,
		Claims: claims,
	}
	v.Abstain = answer.Assess(res, v)
	return v
}

func (s *Service) saveTurnAndTitle(ctx context.Context, ownerID string, thread Thread, titleSeed string, turn Turn) (Turn, error) {
	saved, err := s.store.AppendTurn(ctx, turn)
	if err != nil {
		return Turn{}, err
	}

	if strings.TrimSpace(thread.Title) == "" && saved.Seq == 1 {
		if title := autoTitle(titleSeed, autoTitleRunes); title != "" {
			_ = s.store.UpdateThreadTitle(ctx, ownerID, thread.ID, title)
		}
	}

	return saved, nil
}

func (t Thread) liveTopics() []uuid.UUID {
	return slices.DeleteFunc(slices.Clone(t.IncludeTopicIDs), func(id uuid.UUID) bool { return slices.Contains(t.MissingTopicIDs, id) })
}

// scopeDeleted says whether nothing is left of the scope for want of topics since
// deleted.
func (t Thread) scopeDeleted(includeTags []string) bool {
	return len(t.MissingTopicIDs) > 0 &&
		(brain.NormalizeMatch(t.MatchMode) == brain.MatchAll || len(t.liveTopics())+len(includeTags) == 0)
}

// scopeTags is the thread's own tags with those a question names inline.
func (t Thread) scopeTags(question string) (include, exclude []string) {
	_, inlineInclude, inlineExclude := ParseInlineTags(question)

	return brain.NormalizeTags(append(slices.Clone(t.IncludeTags), inlineInclude...)),
		brain.NormalizeTags(append(slices.Clone(t.ExcludeTags), inlineExclude...))
}

func cleanScopeTopics(ids []uuid.UUID) ([]uuid.UUID, error) {
	out := []uuid.UUID{}
	for _, id := range ids {
		if id != uuid.Nil && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) > maxScopeTopics {
		return nil, fmt.Errorf("%w: at most %d topics in a scope", ErrInvalid, maxScopeTopics)
	}
	return out, nil
}

func scopedURLs(scope brain.ScopeResolution) []string {
	if !scope.Scoped {
		return nil
	}
	return scope.PageURLs
}

func buildPriorTurns(turns []Turn) []answer.PriorTurn {
	var prior []answer.PriorTurn
	for _, t := range turns {
		if t.Kind != KindAnswer && t.Kind != KindWebFetch {
			continue
		}
		q := strings.TrimSpace(t.ResolvedQuery)
		if q == "" {
			q = strings.TrimSpace(t.Question)
		}
		if q == "" {
			continue
		}
		prior = append(prior, answer.PriorTurn{
			Question: q,
			Answer:   strings.TrimSpace(t.AnswerText),
		})
	}
	return prior
}

func nextTurnSeq(turns []Turn) int {
	maxSeq := 0
	for _, t := range turns {
		if t.Seq > maxSeq {
			maxSeq = t.Seq
		}
	}
	return maxSeq + 1
}

// resolveFetchQuestion is the question to look up, and the text it was asked in,
// inline tags and all. A question given for a turn may come without the tags the
// turn was asked with.
func resolveFetchQuestion(req FetchRequest, turns []Turn) (question, asked string, err error) {
	if q := strings.TrimSpace(req.Question); q != "" {
		asked = q
		if i := slices.IndexFunc(turns, func(t Turn) bool { return req.TurnID != nil && t.ID == *req.TurnID }); i >= 0 {
			asked += " " + askedAs(turns, i)
		}
		clean, _, _ := ParseInlineTags(q)
		if clean != "" {
			return clean, asked, nil
		}
		return q, asked, nil
	}

	if req.TurnID != nil && *req.TurnID != uuid.Nil {
		for i, t := range turns {
			if t.ID == *req.TurnID {
				if q := strings.TrimSpace(t.ResolvedQuery); q != "" {
					return q, askedAs(turns, i), nil
				}
				if q := strings.TrimSpace(t.Question); q != "" {
					return q, q, nil
				}
			}
		}
		return "", "", ErrTurnNotFound
	}

	for i := len(turns) - 1; i >= 0; i-- {
		if q := strings.TrimSpace(turns[i].ResolvedQuery); q != "" {
			return q, askedAs(turns, i), nil
		}
		if q := strings.TrimSpace(turns[i].Question); q != "" {
			return q, q, nil
		}
	}

	return "", "", fmt.Errorf("%w: question or turn_id is required", ErrInvalid)
}

// askedAs is the text turn i was asked in. A web lookup keeps it without its
// tags, so that is the text of the turn it looked up.
func askedAs(turns []Turn, i int) string {
	for j := i; j >= 0; j-- {
		if turns[j].Kind != KindWebFetch && turns[j].ResolvedQuery == turns[i].ResolvedQuery {
			return turns[j].Question
		}
	}
	return turns[i].Question
}

func resolveChallengeClaim(req ChallengeRequest, turns []Turn) (claim, contextText string, err error) {
	claim = strings.TrimSpace(req.Claim)

	if req.TurnID != nil && *req.TurnID != uuid.Nil {
		found := false
		for _, t := range turns {
			if t.ID == *req.TurnID {
				found = true
				contextText = strings.TrimSpace(t.ResolvedQuery)
				if contextText == "" {
					contextText = strings.TrimSpace(t.Question)
				}
				if claim == "" {
					claim = trimRunes(t.AnswerText, maxClaimFromTurn)
					if claim == "" {
						claim = contextText
					}
				}
				break
			}
		}
		if !found {
			return "", "", ErrTurnNotFound
		}
	}

	if claim == "" {
		return "", "", fmt.Errorf("%w: claim or turn_id is required", ErrInvalid)
	}

	return claim, contextText, nil
}

func summarizeCounterFindings(findings []weblookup.CounterFinding) string {
	if len(findings) == 0 {
		return "No counter-evidence sources found."
	}

	var challenges, nuances int
	for _, f := range findings {
		switch f.Stance {
		case weblookup.StanceChallenges:
			challenges++
		case weblookup.StanceNuances:
			nuances++
		}
	}

	return fmt.Sprintf("Found %d %s (%d challenging, %d nuancing).",
		len(findings), pluralWord(len(findings), "source", "sources"), challenges, nuances)
}

func cleanTitle(raw string) (string, error) {
	title := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if title == "" {
		return "", nil
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) {
		return "", fmt.Errorf("%w: title cannot contain control characters", ErrInvalid)
	}
	if utf8.RuneCountInString(title) > maxTitleRunes {
		return "", fmt.Errorf("%w: title must be at most %d characters", ErrInvalid, maxTitleRunes)
	}
	return title, nil
}

func autoTitle(question string, limit int) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(question)), " ")
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	cut := strings.TrimSpace(string(runes[:limit]))
	if idx := strings.LastIndexByte(cut, ' '); idx > limit/2 {
		cut = strings.TrimSpace(cut[:idx])
	}
	return cut + "…"
}

func trimRunes(s string, limit int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return strings.TrimSpace(string(runes[:limit]))
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
