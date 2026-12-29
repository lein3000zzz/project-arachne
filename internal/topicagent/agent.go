package topicagent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"web-crawler/internal/auth"
	"web-crawler/internal/harness"
	"web-crawler/internal/llm"

	"go.uber.org/zap"
)

const (
	ActionAuto            = "auto"
	ActionCurate          = "curate"
	ActionResearch        = "research"
	ActionCounterEvidence = "counter_evidence"
	ActionScanBriefings   = "scan_briefings"

	MissionRunning = "running"
	MissionDone    = "done"
	MissionFailed  = "failed"

	StepRunning = "running"
	StepDone    = "done"
	StepSkipped = "skipped"
	StepFailed  = "failed"

	defaultMissionTimeout = 2 * time.Minute
	missionSaveTimeout    = 10 * time.Second
	defaultMissionsLimit  = 20
	maxMissionsLimit      = 100
	defaultBriefingsLimit = 50
	maxBriefingsLimit     = 200
	maxInstructionRunes   = 1000

	// Who CompileDeterministic signs entries as, and SynthesizeEntry, which adds
	// ":" and the model's name.
	updatedByCompiler = "deterministic"
	updatedByPolish   = "llm"
)

// MissionStep records one stage of an asynchronous topic agent mission.
type MissionStep struct {
	Name   string    `json:"name"`
	Status string    `json:"status"`
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
}

// Mission tracks one execution of a topic agent for a lab.
type Mission struct {
	ID           string        `json:"id"`
	OwnerID      string        `json:"owner_id"`
	LabID        string        `json:"lab_id"`
	IntentPreset IntentPreset  `json:"intent_preset"`
	CustomIntent string        `json:"custom_intent,omitempty"`
	Instruction  string        `json:"instruction"`
	Status       string        `json:"status"`
	Steps        []MissionStep `json:"steps"`
	Summary      string        `json:"summary,omitempty"`
	Error        string        `json:"error,omitempty"`
	StartedAt    time.Time     `json:"started_at"`
	FinishedAt   *time.Time    `json:"finished_at,omitempty"`
}

func (m Mission) clone() Mission {
	out := m
	if m.Steps != nil {
		out.Steps = slices.Clone(m.Steps)
	} else {
		out.Steps = []MissionStep{}
	}
	if m.FinishedAt != nil {
		t := *m.FinishedAt
		out.FinishedAt = &t
	}
	return out
}

// DispatchRequest describes a topic agent mission submitted by a user or automation.
type DispatchRequest struct {
	Action       string `json:"action,omitempty"`
	Instruction  string `json:"instruction,omitempty"`
	IntentPreset string `json:"intent_preset,omitempty"`
	CustomIntent string `json:"custom_intent,omitempty"`
	UseLLM       bool   `json:"use_llm,omitempty"`
	DriverID     string `json:"driver_id,omitempty"`
}

// ResearchTrigger starts a research sweep for a topic.
type ResearchTrigger interface {
	StartResearch(ctx context.Context, ownerID, labID, instruction string, intent Intent) (string, error)
}

// Store persists encyclopedia entries, intents, missions, briefings, and reads topic snapshots.
type Store interface {
	TopicSnapshot(ctx context.Context, ownerID, labID string) (TopicSnapshot, error)
	ListTopicSnapshots(ctx context.Context, ownerID string) ([]TopicSnapshot, error)
	GetEntry(ctx context.Context, ownerID, labID string) (TopicEntry, error)
	// RefreshEntry replaces the entry only while it is still the one at version,
	// 0 when there is none yet, and never an outside agent's with a deterministic
	// one; otherwise it changes nothing and returns what is there now. The version
	// moves only if the content does.
	RefreshEntry(ctx context.Context, ownerID string, entry TopicEntry, version int) (TopicEntry, error)
	SetIntent(ctx context.Context, ownerID, labID string, intent Intent) (Intent, error)
	CreateMission(ctx context.Context, mission Mission) (Mission, error)
	UpdateMission(ctx context.Context, mission Mission) error
	ListMissions(ctx context.Context, ownerID, labID string, limit int) ([]Mission, error)
	// SaveBriefings keeps the briefings not kept before, and returns those. One of a
	// kind that only tells how a topic stands now dismisses the unread ones that
	// tell otherwise; they may be kept again when the topic stands so again.
	SaveBriefings(ctx context.Context, briefings []Briefing) ([]Briefing, error)
	ListBriefings(ctx context.Context, ownerID string, filter BriefingFilter) ([]Briefing, error)
	SetBriefingStatus(ctx context.Context, ownerID, briefingID, status string) (Briefing, error)
}

// Option customizes a Service instance.
type Option func(*Service)

func WithChat(chat llm.Client) Option {
	return func(s *Service) { s.chat = chat }
}

func WithResearch(r ResearchTrigger) Option {
	return func(s *Service) { s.research = r }
}

func WithCounter(c CounterTrigger) Option {
	return func(s *Service) { s.counter = c }
}

func WithLogger(logger *zap.SugaredLogger) Option {
	return func(s *Service) {
		if logger != nil {
			s.logger = logger
		}
	}
}

func WithMissionTimeout(d time.Duration) Option {
	return func(s *Service) {
		if d > 0 {
			s.missionTimeout = d
		}
	}
}

func WithBaseContext(ctx context.Context) Option {
	return func(s *Service) {
		if ctx != nil {
			s.baseCtx = ctx
		}
	}
}

// Service coordinates parallel topic agents, Living Encyclopedia compilation,
// state-aware suggestions, and proactive briefings.
type Service struct {
	logger         *zap.SugaredLogger
	store          Store
	chat           llm.Client
	research       ResearchTrigger
	counter        CounterTrigger
	missionTimeout time.Duration
	baseCtx        context.Context

	mu      sync.Mutex
	running map[string]string // labID -> active missionID
	wg      sync.WaitGroup
}

// NewService creates a Topic Agent service backed by store.
func NewService(store Store, opts ...Option) *Service {
	s := &Service{
		logger:         zap.NewNop().Sugar(),
		store:          store,
		missionTimeout: defaultMissionTimeout,
		baseCtx:        context.Background(),
		running:        make(map[string]string),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Wait blocks until all active asynchronous topic agent missions finish.
func (s *Service) Wait() {
	s.wg.Wait()
}

// SetIntent validates and saves a topic's steering intent.
func (s *Service) SetIntent(ctx context.Context, ownerID, labID, preset, custom string) (Intent, error) {
	if s.store == nil {
		return Intent{}, ErrUnavailable
	}
	intent, err := NormalizeIntent(preset, custom)
	if err != nil {
		return Intent{}, err
	}
	return s.store.SetIntent(ctx, ownerID, labID, intent)
}

// GetEntry returns the persisted Living Encyclopedia entry for a topic,
// automatically refreshing stale deterministic entries when newer facts or
// frontier works have arrived, or compiling deterministically on the fly when
// no entry is stored yet.
func (s *Service) GetEntry(ctx context.Context, ownerID, labID string) (TopicEntry, error) {
	if s.store == nil {
		return TopicEntry{}, ErrUnavailable
	}
	entry, err := s.store.GetEntry(ctx, ownerID, labID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return TopicEntry{}, err
	}
	hasStored := err == nil

	snap, err := s.store.TopicSnapshot(ctx, ownerID, labID)
	if err != nil {
		return TopicEntry{}, err
	}

	if !hasStored {
		return CompileDeterministic(snap), nil
	}
	if snap.Entry == nil {
		cp := entry
		snap.Entry = &cp
	}

	// Written while the evidence was being read: it rests on evidence at least
	// as new as this snapshot's, or is an agent's own.
	if snap.Entry.Version != entry.Version {
		return *snap.Entry, nil
	}
	if !isDeterministic(entry) {
		return entry, nil
	}

	fresh := CompileDeterministic(snap)
	if shouldAutoRefreshEntry(entry, snap) || contentDiffers(entry, fresh) {
		return s.store.RefreshEntry(ctx, ownerID, fresh, entry.Version)
	}

	return entry, nil
}

func isDeterministic(entry TopicEntry) bool {
	by := strings.TrimSpace(entry.UpdatedBy)
	return by == "" || by == updatedByCompiler
}

// isServers says whether the server wrote the entry, compiled or polished: an
// outside agent cannot sign as either.
func isServers(entry TopicEntry) bool {
	by := strings.TrimSpace(entry.UpdatedBy)
	return isDeterministic(entry) || by == updatedByPolish || strings.HasPrefix(by, updatedByPolish+":")
}

// contentDiffers catches what leaves no newer timestamp behind: a page taken
// out of the topic, a link or a fact deleted, a work judged.
func contentDiffers(entry, fresh TopicEntry) bool {
	return entry.Title != fresh.Title || entry.Summary != fresh.Summary || entry.BodyMarkdown != fresh.BodyMarkdown ||
		!slices.Equal(entry.Frontier, fresh.Frontier) || !slices.Equal(entry.Conflicts, fresh.Conflicts) ||
		!slices.Equal(entry.Wikilinks, fresh.Wikilinks)
}

// RefreshEntry compiles (deterministically or with optional LLM polish) and persists
// the topic's Living Encyclopedia entry. An outside agent's entry gives way to a
// polished one alone, and is returned as it is otherwise.
func (s *Service) RefreshEntry(ctx context.Context, ownerID, labID string, useLLM bool) (TopicEntry, error) {
	if s.store == nil {
		return TopicEntry{}, ErrUnavailable
	}
	snap, err := s.store.TopicSnapshot(ctx, ownerID, labID)
	if err != nil {
		return TopicEntry{}, err
	}
	saved, err := s.compileAndSaveEntry(ctx, ownerID, snap, snap.Intent, useLLM, !useLLM)
	if err == nil {
		err = saved.unpolished()
	}
	return saved.TopicEntry, err
}

// Suggestions returns 4-6 deterministic state-aware prompt suggestions for a topic.
func (s *Service) Suggestions(ctx context.Context, ownerID, labID string) ([]PromptSuggestion, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	snap, err := s.store.TopicSnapshot(ctx, ownerID, labID)
	if err != nil {
		return nil, err
	}
	return BuildSuggestions(StateFromSnapshot(snap)), nil
}

// ListMissions returns recent missions for a topic.
func (s *Service) ListMissions(ctx context.Context, ownerID, labID string, limit int) ([]Mission, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	if limit <= 0 {
		limit = defaultMissionsLimit
	}
	if limit > maxMissionsLimit {
		limit = maxMissionsLimit
	}
	list, err := s.store.ListMissions(ctx, ownerID, labID, limit)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return []Mission{}, nil
	}
	return list, nil
}

// ListBriefings returns briefings for ownerID (unread first).
func (s *Service) ListBriefings(ctx context.Context, ownerID string, filter BriefingFilter) ([]Briefing, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	if filter.Status != "" && !ValidBriefingStatus(filter.Status) {
		return nil, fmt.Errorf("%w: status must be unread, read, or dismissed", ErrInvalid)
	}
	if filter.Limit <= 0 {
		filter.Limit = defaultBriefingsLimit
	}
	if filter.Limit > maxBriefingsLimit {
		filter.Limit = maxBriefingsLimit
	}
	list, err := s.store.ListBriefings(ctx, ownerID, filter)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return []Briefing{}, nil
	}
	return list, nil
}

// SetBriefingStatus marks an owned briefing as unread, read, or dismissed.
func (s *Service) SetBriefingStatus(ctx context.Context, ownerID, briefingID, status string) (Briefing, error) {
	if s.store == nil {
		return Briefing{}, ErrUnavailable
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if !ValidBriefingStatus(status) {
		return Briefing{}, fmt.Errorf("%w: status must be unread, read, or dismissed", ErrInvalid)
	}
	return s.store.SetBriefingStatus(ctx, ownerID, briefingID, status)
}

// ScanAndSaveBriefings runs the deterministic briefing scanner across all of
// ownerID's topics and saves any new deduplicated briefings.
func (s *Service) ScanAndSaveBriefings(ctx context.Context, ownerID string) ([]Briefing, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	snaps, err := s.store.ListTopicSnapshots(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	scanned := ScanBriefings(ownerID, snaps)
	saved, err := s.store.SaveBriefings(ctx, scanned)
	if err != nil {
		return nil, err
	}
	if saved == nil {
		return []Briefing{}, nil
	}
	return saved, nil
}

// Dispatch launches an asynchronous topic agent mission for labID.
// Different topics run concurrently; a second mission on the same labID while
// one is still active returns ErrMissionRunning.
func (s *Service) Dispatch(ctx context.Context, ownerID, labID string, req DispatchRequest) (Mission, error) {
	if s.store == nil {
		return Mission{}, ErrUnavailable
	}

	instruction := strings.TrimSpace(req.Instruction)
	if utf8.RuneCountInString(instruction) > maxInstructionRunes {
		return Mission{}, fmt.Errorf("%w: instruction must be at most %d characters", ErrInvalid, maxInstructionRunes)
	}

	var overrideIntent *Intent
	if strings.TrimSpace(req.IntentPreset) != "" || strings.TrimSpace(req.CustomIntent) != "" {
		norm, err := NormalizeIntent(req.IntentPreset, req.CustomIntent)
		if err != nil {
			return Mission{}, err
		}
		overrideIntent = &norm
	}

	snap, err := s.store.TopicSnapshot(ctx, ownerID, labID)
	if err != nil {
		return Mission{}, err
	}

	intent := snap.Intent
	if intent.Preset == "" {
		intent = Intent{Preset: IntentDefault}
	}
	if overrideIntent != nil {
		intent = *overrideIntent
	}

	resolvedAction, err := classifyAction(req.Action, instruction, intent)
	if err != nil {
		return Mission{}, err
	}

	now := time.Now().UTC()
	missionID := newUUID()

	s.mu.Lock()
	if _, busy := s.running[labID]; busy {
		s.mu.Unlock()
		return Mission{}, ErrMissionRunning
	}
	s.running[labID] = missionID
	s.mu.Unlock()

	release := func() {
		s.mu.Lock()
		if s.running[labID] == missionID {
			delete(s.running, labID)
		}
		s.mu.Unlock()
	}

	mission := Mission{
		ID:           missionID,
		OwnerID:      ownerID,
		LabID:        labID,
		IntentPreset: intent.Preset,
		CustomIntent: intent.Custom,
		Instruction:  instruction,
		Status:       MissionRunning,
		Steps: []MissionStep{
			{
				Name:   "plan",
				Status: StepDone,
				Detail: fmt.Sprintf("Selected action %q under intent %q", resolvedAction, intent.Preset),
				At:     now,
			},
		},
		StartedAt: now,
	}

	created, err := s.store.CreateMission(ctx, mission.clone())
	if err != nil {
		release()
		return Mission{}, err
	}
	if created.ID != "" {
		mission = created
	}

	ret := mission.clone()
	user, hasUser := auth.UserFrom(ctx)
	driverID := strings.TrimSpace(req.DriverID)
	if driverID == "" {
		driverID = harness.DriverIDFrom(ctx)
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer release()
		s.runMission(mission.clone(), snap, intent, resolvedAction, req.UseLLM, user, hasUser, driverID)
	}()

	return ret, nil
}

func (s *Service) runMission(m Mission, initialSnap TopicSnapshot, intent Intent, action string, useLLM bool, user auth.User, hasUser bool, driverID string) {
	baseCtx := s.baseCtx
	if hasUser {
		baseCtx = auth.WithUser(baseCtx, user)
	}
	if driverID != "" {
		baseCtx = harness.WithDriverID(baseCtx, driverID)
	}
	ctx, cancel := context.WithTimeout(baseCtx, s.missionTimeout)
	defer cancel()

	// What a mission did and found is saved even when its time ran out.
	saving := func(save func(ctx context.Context) error) error {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), missionSaveTimeout)
		defer cancel()
		return save(saveCtx)
	}
	update := func() {
		_ = saving(func(ctx context.Context) error { return s.store.UpdateMission(ctx, m.clone()) })
	}

	recordStep := func(name, status, detail string) {
		m.Steps = append(m.Steps, MissionStep{
			Name:   name,
			Status: status,
			Detail: detail,
			At:     time.Now().UTC(),
		})
		update()
	}

	var actionErr error
	var summaryParts []string

	switch action {
	case ActionResearch:
		if s.research == nil {
			recordStep("research", StepSkipped, "research trigger not configured")
		} else {
			detail, err := s.research.StartResearch(ctx, m.OwnerID, m.LabID, m.Instruction, intent)
			if err != nil {
				actionErr = err
				recordStep("research", StepFailed, err.Error())
			} else {
				if detail == "" {
					detail = "research sweep triggered"
				}
				recordStep("research", StepDone, detail)
				summaryParts = append(summaryParts, detail)
			}
		}

	case ActionCounterEvidence:
		claim := pickCounterClaim(m.Instruction, initialSnap)
		if s.counter == nil {
			recordStep("counter_evidence", StepSkipped, "counter-evidence trigger not configured")
		} else if claim == "" {
			recordStep("counter_evidence", StepSkipped, "no claim available to stress-test")
		} else {
			res, err := s.counter.FindCounter(ctx, m.OwnerID, counterRequest(claim, initialSnap))
			if err != nil {
				actionErr = err
				recordStep("counter_evidence", StepFailed, err.Error())
				break
			}

			findings := cleanFindings(res.Findings)
			detail := counterSummary(claim, findings)
			recordStep("counter_evidence", StepDone, detail)
			summaryParts = append(summaryParts, detail)
			if len(findings) == 0 {
				break
			}

			briefing := counterBriefing(m, initialSnap, claim, findings)
			if err := saving(func(ctx context.Context) error {
				_, err := s.store.SaveBriefings(ctx, []Briefing{briefing})
				return err
			}); err != nil {
				actionErr = fmt.Errorf("keeping the findings: %w", err)
				// The trace is then the only place they are left.
				recordStep("keep_findings", StepFailed, err.Error()+"\n"+briefing.Body)
				break
			}

			kept := fmt.Sprintf("%d %s kept as a briefing, %d ready to add to the topic",
				len(findings), plural(len(findings), "finding", "findings"), len(briefing.Action.Sources))
			recordStep("keep_findings", StepDone, kept)
			summaryParts = append(summaryParts, kept)
		}

	case ActionScanBriefings:
		briefings, err := s.ScanAndSaveBriefings(ctx, m.OwnerID)
		if err != nil {
			actionErr = err
			recordStep("scan_briefings", StepFailed, err.Error())
		} else {
			detail := fmt.Sprintf("scanned briefings (%d emitted)", len(briefings))
			recordStep("scan_briefings", StepDone, detail)
			summaryParts = append(summaryParts, detail)
		}

	case ActionCurate:
		recordStep("curate", StepDone, "preparing Living Encyclopedia compilation")
	}

	if actionErr != nil {
		finished := time.Now().UTC()
		m.Status = MissionFailed
		m.Error = actionErr.Error()
		m.Summary = fmt.Sprintf("Mission failed during %s: %s", action, actionErr.Error())
		m.FinishedAt = &finished
		update()
		return
	}

	// Reload snapshot so encyclopedia reflects any updates made during the mission.
	latestSnap, err := s.store.TopicSnapshot(ctx, m.OwnerID, m.LabID)
	if err != nil {
		latestSnap, err = initialSnap, nil
	}

	var entry savedEntry
	if stored := latestSnap.Entry; action != ActionCurate && stored != nil && !isServers(*stored) {
		// Nobody asked for the entry to be written anew.
		entry = savedEntry{TopicEntry: *stored}
	} else {
		entry, err = s.compileAndSaveEntry(ctx, m.OwnerID, latestSnap, intent, useLLM, false)
	}
	if entry.polishErr != nil {
		recordStep("polish", StepFailed, entry.polishErr.Error())
	}
	// Curating is the polish; another mission did its work without.
	if err == nil && action == ActionCurate {
		err = entry.unpolished()
	}
	if err != nil {
		recordStep("refresh_encyclopedia", StepFailed, err.Error())
		finished := time.Now().UTC()
		m.Status = MissionFailed
		m.Error = err.Error()
		m.Summary = "Failed to refresh Living Encyclopedia entry: " + err.Error()
		m.FinishedAt = &finished
		update()
		return
	}

	status, done := StepSkipped, "kept"
	if entry.changed {
		status, done = StepDone, "updated"
	}
	entryDetail := fmt.Sprintf("Living Encyclopedia v%d %s (%s)", entry.Version, done, entry.UpdatedBy)
	recordStep("refresh_encyclopedia", status, entryDetail)
	summaryParts = append(summaryParts, entryDetail)

	if entry.changed {
		_, err = s.store.SaveBriefings(ctx, []Briefing{{
			ID:           newUUID(),
			OwnerID:      m.OwnerID,
			LabID:        m.LabID,
			Kind:         BriefingEntryUpdated,
			Severity:     SeverityInfo,
			Title:        fmt.Sprintf("Living Encyclopedia updated for %s (v%d)", entry.Title, entry.Version),
			Body:         entry.Summary,
			ActionPrompt: fmt.Sprintf("Review the updated Living Encyclopedia entry for %s.", entry.Title),
			Status:       BriefingUnread,
			DedupeKey:    fmt.Sprintf("%s:%s:v%d", BriefingEntryUpdated, m.LabID, entry.Version),
			CreatedAt:    time.Now().UTC(),
		}})
		if err != nil {
			recordStep("emit_briefing", StepFailed, err.Error())
		} else {
			recordStep("emit_briefing", StepDone, "emitted entry_updated briefing")
		}
	}

	finished := time.Now().UTC()
	m.Status = MissionDone
	m.Summary = strings.Join(summaryParts, "; ")
	m.FinishedAt = &finished
	update()
}

// savedEntry is the entry stored after a refresh.
type savedEntry struct {
	TopicEntry
	// The refresh wrote it.
	changed bool
	// Why it is not polished though it was to be.
	polishErr error
}

// unpolished is the failure to polish, unless a compiled entry stands in.
func (e savedEntry) unpolished() error {
	if isDeterministic(e.TopicEntry) {
		return nil
	}
	return e.polishErr
}

// compileAndSaveEntry writes the entry over the one in snap, unless someone wrote
// another meanwhile. A deterministic one replaces no authored one, but the
// server's own polish when a rebuild was asked for.
func (s *Service) compileAndSaveEntry(ctx context.Context, ownerID string, snap TopicSnapshot, intent Intent, useLLM, rebuild bool) (savedEntry, error) {
	var stored TopicEntry
	if snap.Entry != nil {
		stored = *snap.Entry
	}

	entry := CompileDeterministic(snap)
	var polishErr error
	if useLLM && s.chat != nil {
		var polished TopicEntry
		if polished, polishErr = SynthesizeEntry(ctx, s.chat, snap, intent); polishErr == nil {
			entry = polished
		} else {
			var failure *polishError
			errors.As(polishErr, &failure)
			s.logger.Warnw("Topic agent could not polish an entry", "lab", snap.LabID, "error", failure.cause)
		}
	}

	if isDeterministic(entry) && !isDeterministic(stored) && !(rebuild && isServers(stored)) {
		return savedEntry{TopicEntry: stored, polishErr: polishErr}, nil
	}

	saved, err := s.store.RefreshEntry(ctx, ownerID, entry, stored.Version)
	changed := saved.Version == stored.Version+1 && saved.UpdatedBy == entry.UpdatedBy && !contentDiffers(saved, entry)
	return savedEntry{TopicEntry: saved, changed: changed, polishErr: polishErr}, err
}

func classifyAction(action, instruction string, intent Intent) (string, error) {
	a := strings.ToLower(strings.TrimSpace(action))
	if a == "" {
		a = ActionAuto
	}

	switch a {
	case ActionCurate, ActionResearch, ActionCounterEvidence, ActionScanBriefings:
		return a, nil
	case ActionAuto:
		lower := strings.ToLower(instruction)
		switch {
		case containsAny(lower, "counter", "contradict", "challenge", "disprove", "adversarial", "stress-test", "stress test", "conflict"):
			return ActionCounterEvidence, nil
		case containsAny(lower, "briefing", "scan", "alert", "monitor"):
			return ActionScanBriefings, nil
		}
		if opening := strings.TrimLeftFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) }); opening != "" && opening[0] >= utf8.RuneSelf {
			if a := russianAction(opening); a != "" {
				return a, nil
			}
		}
		switch {
		case containsAny(lower, "research", "discover", "find ", "paper", "article", "frontier", "survey", "search"):
			return ActionResearch, nil
		case containsAny(lower, "curate", "encyclopedia", "entry", "compile", "synthesize", "summary", "refresh"):
			return ActionCurate, nil
		}

		switch intent.Preset {
		case IntentContrarian:
			return ActionCounterEvidence, nil
		case IntentFrontier, IntentSurvey, IntentPractical:
			return ActionResearch, nil
		default:
			return ActionCurate, nil
		}
	default:
		return "", fmt.Errorf("%w: unknown action %q", ErrInvalid, action)
	}
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

// russianAction reads the task out of an instruction that opens in Russian, or
// returns "". What argues against something is told by its words alone;
// otherwise the task named first is the task: "сводка по найденным
// исследованиям" sums up, "исследовать тему и дать summary" searches.
func russianAction(lower string) string {
	if wordStarting(lower, "контраргумент", "контрдовод", "контрпример", "контр-", "аргументы против", "аргументов против", "доводы против",
		"возражен", "опроверг", "опроверж", "оспор", "оспар", "противореч", "разноглас", "под сомнение", "критик", "критически оцен",
		"критический разбор", "конфликт", "стресс-тест") >= 0 {
		return ActionCounterEvidence
	}
	if wordStarting(lower, "брифинг", "мониторинг", "оповещ", "уведом", "отслеж", "отслед") >= 0 {
		return ActionScanBriefings
	}

	verbs := []string{"исследуй", "исследуем", "исследовать", "изучи", "найди", "найти", "найдем", "найдём", "поищи", "поиск", "искать", "ищи"}
	sums := []string{"синтез", "сводк", "сводн", "обобщ", "резюм", "суммир", "итог", "подытож", "излож", "конспект", "воедино", "энциклопед", "скомпилир", "обнови"}
	checks := []string{"проверк", "проверь", "проверить", "проверим", "проверя", "перепровер"}

	// "Новые источники", "проверь, нет ли свежих работ": new ones are searched
	// for, and those at hand written from.
	fresh := wordStarting(lower, "новы", "новую", "новая", "новое", "нового", "новей", "свеж", "добав", "дополн") >= 0
	if fresh && wordStarting(lower, sums...) < 0 && wordStarting(lower, "источник", "публикаци", "литератур", "исследовани", "работ", "стать") >= 0 {
		return ActionResearch
	}

	action, first := "", len(lower)
	for _, task := range []struct {
		action string
		stems  []string
	}{
		{ActionResearch, append(verbs, "research", "find", "search", "discover")},
		{ActionCurate, append(sums, "summar", "synthes", "curate")},
		{ActionCounterEvidence, checks},
	} {
		if at := wordStarting(lower, task.stems...); at >= 0 && at < first {
			action, first = task.action, at
		}
	}
	return action
}

// wordStarting is where the first word of haystack beginning with one of the
// stems is, or -1. Russian inflects its endings, and a stem inside a word is
// another word: "синтез" is not in "фотосинтез".
func wordStarting(haystack string, stems ...string) int {
	first := -1
	for _, stem := range stems {
		for from := 0; ; {
			i := strings.Index(haystack[from:], stem)
			if i < 0 {
				break
			}
			i += from
			if r, _ := utf8.DecodeLastRuneInString(haystack[:i]); i == 0 || !unicode.IsLetter(r) {
				if first < 0 || i < first {
					first = i
				}
				break
			}
			from = i + len(stem)
		}
	}
	return first
}
