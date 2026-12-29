package topicagent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/labs"
	"web-crawler/internal/weblookup"
)

func counterTopic() (*memStore, *fakeCounter) {
	store := newMemStore()
	store.putSnapshot(TopicSnapshot{
		LabID: "lab-1", OwnerID: "owner-1", Name: "Coffee", Topic: "What coffee does to people", PageURLs: []string{"https://held.dev/"},
		Facts: []FactSnapshot{{ID: "1", Claim: "Coffee dehydrates.", URL: "https://a.dev/", Agree: 1}},
	})
	return store, &fakeCounter{findings: []weblookup.CounterFinding{
		{URL: "https://held.dev/", Title: "Held", Stance: weblookup.StanceChallenges, Reason: "says otherwise"},
		{URL: "https://against.dev/", Title: "Against", Snippet: "It does not.", Stance: weblookup.StanceChallenges, Reason: "measured no loss"},
		{URL: "https://limits.dev/", Title: "Limits", Stance: weblookup.StanceNuances, Reason: "only at high doses"},
		{URL: "https://offtopic.dev/", Title: "Off", Stance: weblookup.StanceUnclear, Reason: "about tea"},
		{URL: "https://unjudged.dev/", Title: "Unjudged", Stance: weblookup.StanceUnclear},
		{URL: "https://for.dev/", Title: "For", Stance: weblookup.StanceSupports, Reason: "agrees"},
	}}
}

func runCounter(t *testing.T, svc *Service, instruction string) Mission {
	t.Helper()
	if _, err := svc.Dispatch(context.Background(), "owner-1", "lab-1", DispatchRequest{Action: ActionCounterEvidence, Instruction: instruction}); err != nil {
		t.Fatal(err)
	}
	svc.Wait()
	missions, err := svc.ListMissions(context.Background(), "owner-1", "lab-1", 1)
	if err != nil || len(missions) != 1 {
		t.Fatalf("missions %+v, %v", missions, err)
	}
	return missions[0]
}

func counterBriefings(t *testing.T, svc *Service) []Briefing {
	t.Helper()
	all, err := svc.ListBriefings(context.Background(), "owner-1", BriefingFilter{LabID: "lab-1"})
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(b Briefing) bool { return b.Kind != BriefingCounterEvidence })
}

func TestACounterEvidenceMissionKeepsWhatItFound(t *testing.T) {
	store, counter := counterTopic()
	svc := NewService(store, WithCounter(counter))

	m := runCounter(t, svc, "")
	if m.Status != MissionDone || !strings.Contains(m.Summary, "Coffee dehydrates.") || !strings.Contains(m.Summary, "2 challenging, 1 qualifying") {
		t.Errorf("mission %q: %q", m.Status, m.Summary)
	}

	req := counter.asked[0]
	if req.Claim != "Coffee dehydrates." || req.Context != "Coffee: What coffee does to people" || req.ExcludeURL != "https://a.dev/" {
		t.Errorf("asked for %+v: the claim in its topic, but for the page it is from", req)
	}

	kept := counterBriefings(t, svc)
	if len(kept) != 1 {
		t.Fatalf("%d briefings kept", len(kept))
	}

	b := kept[0]
	want := []labs.SourceRequest{
		{URL: "https://against.dev/", Scope: labs.ScopePage}, {URL: "https://limits.dev/", Scope: labs.ScopePage}, {URL: "https://unjudged.dev/", Scope: labs.ScopePage}}
	if b.Action == nil || b.Action.Kind != BriefingActionAddSources || b.Action.Claim != req.Claim || !slices.Equal(b.Action.Sources, want) {
		t.Fatalf("action %+v, want to add %+v", b.Action, want)
	}
	if len(b.Action.Findings) != len(counter.findings) || b.Severity != SeverityMedium || b.Status != BriefingUnread {
		t.Errorf("briefing %+v", b)
	}
	for _, f := range counter.findings {
		if !strings.Contains(b.Body, f.URL) {
			t.Errorf("%s is not in the body:\n%s", f.URL, b.Body)
		}
	}
	if !strings.Contains(b.ActionPrompt, "https://against.dev/") || len([]rune(b.ActionPrompt)) > maxInstructionRunes {
		t.Errorf("prompt %q", b.ActionPrompt)
	}

	// The same claim tested again is a finding of its own, even once the first
	// was dismissed.
	if _, err := svc.SetBriefingStatus(context.Background(), "owner-1", b.ID, BriefingDismissed); err != nil {
		t.Fatal(err)
	}
	runCounter(t, svc, "")
	if kept := counterBriefings(t, svc); len(kept) != 2 {
		t.Errorf("%d briefings after two missions", len(kept))
	}
}

func TestSourcesTheTopicHasAreNotOfferedAgain(t *testing.T) {
	store, counter := counterTopic()
	snap := store.snapshots["lab-1"]
	snap.SourceURLs = []string{"https://against.dev/"}
	store.putSnapshot(snap)
	svc := NewService(store, WithCounter(counter))

	runCounter(t, svc, "")
	for _, src := range counterBriefings(t, svc)[0].Action.Sources {
		if src.URL == "https://against.dev/" {
			t.Error("a source not read yet is offered again: adding it fails for all")
		}
	}
}

func TestFindingsWithNothingToAddAreKeptToRead(t *testing.T) {
	store, counter := counterTopic()
	counter.findings = counter.findings[5:]
	svc := NewService(store, WithCounter(counter))

	runCounter(t, svc, "")
	if kept := counterBriefings(t, svc); len(kept) != 1 || kept[0].Action.Kind != BriefingActionReview || len(kept[0].Action.Sources) != 0 || kept[0].Severity != SeverityInfo {
		t.Errorf("kept %+v", kept)
	}

	counter.findings = nil
	if m := runCounter(t, svc, ""); m.Status != MissionDone || !strings.Contains(m.Summary, "found nothing") || len(counterBriefings(t, svc)) != 1 {
		t.Errorf("nothing found: %q %q", m.Status, m.Summary)
	}
}

// ctxStore refuses work whose time is up, as a database does.
type ctxStore struct {
	*memStore
	saveErr error
}

func (s *ctxStore) SaveBriefings(ctx context.Context, b []Briefing) ([]Briefing, error) {
	if err := cmpErr(ctx.Err(), s.saveErr); err != nil {
		return nil, err
	}
	return s.memStore.SaveBriefings(ctx, b)
}

func (s *ctxStore) UpdateMission(ctx context.Context, m Mission) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.memStore.UpdateMission(ctx, m)
}

func (s *ctxStore) RefreshEntry(ctx context.Context, owner string, e TopicEntry, version int) (TopicEntry, error) {
	if err := ctx.Err(); err != nil {
		return TopicEntry{}, err
	}
	return s.memStore.RefreshEntry(ctx, owner, e, version)
}

func cmpErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func TestFindingsOutliveTheMissionsTime(t *testing.T) {
	mem, counter := counterTopic()
	counter.slow = true
	svc := NewService(&ctxStore{memStore: mem}, WithCounter(counter), WithMissionTimeout(20*time.Millisecond))

	m := runCounter(t, svc, "")
	if len(counterBriefings(t, svc)) != 1 {
		t.Error("what was found before the time ran out is lost")
	}
	if m.Status != MissionFailed || m.FinishedAt == nil {
		t.Errorf("mission left %q", m.Status)
	}
}

func TestFindingsThatCannotBeSavedStayInTheTrace(t *testing.T) {
	mem, counter := counterTopic()
	svc := NewService(&ctxStore{memStore: mem, saveErr: errors.New("disk full")}, WithCounter(counter))

	m := runCounter(t, svc, "")
	last := m.Steps[len(m.Steps)-1]
	if m.Status != MissionFailed || last.Status != StepFailed || !strings.Contains(last.Detail, "https://against.dev/") || !strings.Contains(last.Detail, "disk full") {
		t.Errorf("mission %q, last step %+v", m.Status, last)
	}
}
