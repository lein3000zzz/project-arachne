package topicagent

import (
	"context"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/events"
)

func TestEvidenceThatArrivesUpdatesTheEntryAndTheBriefings(t *testing.T) {
	store := newMemStore()
	topic := func(lab string, facts ...FactSnapshot) TopicSnapshot {
		return TopicSnapshot{LabID: lab, OwnerID: "owner-1", Name: lab, Facts: facts, LatestData: time.Now().Add(time.Hour)}
	}
	store.putSnapshot(topic("lab-1"))
	store.putSnapshot(topic("lab-2"))

	svc := NewService(store)
	ctx := context.Background()
	for _, lab := range []string{"lab-1", "lab-2"} {
		if _, err := svc.RefreshEntry(ctx, "owner-1", lab, false); err != nil {
			t.Fatal(err)
		}
	}
	agents := store.entries["lab-2"]
	agents.UpdatedBy, agents.BodyMarkdown = "driver/m", "Written by an agent."
	store.entries["lab-2"] = agents

	contested := []FactSnapshot{
		{ID: "1", Claim: "Entries are ordered.", URL: "https://a.dev/", Agree: 1, Contested: []string{"2"}},
		{ID: "2", Claim: "Entries are not ordered.", URL: "https://b.dev/", Agree: 1, Contested: []string{"1"}},
	}
	store.putSnapshot(topic("lab-1", contested...))
	store.putSnapshot(topic("lab-2", contested...))

	bus := events.NewMemory()
	svc.Follow(bus)
	bus.Publish(events.Event{Kind: events.ResearchCompleted, OwnerID: "owner-1", LabID: "gone"})
	bus.Publish(events.Event{Kind: events.ResearchCompleted, OwnerID: "owner-1", LabID: "lab-1"})
	bus.Publish(events.Event{Kind: events.FactsDigested, OwnerID: "owner-1", LabID: "lab-2"})

	conflicts := func() int {
		list, err := svc.ListBriefings(ctx, "owner-1", BriefingFilter{})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, b := range list {
			if b.Kind == BriefingConflictFound {
				n++
			}
		}
		return n
	}
	for deadline := time.Now().Add(5 * time.Second); conflicts() < 2 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	bus.Close()

	if n := conflicts(); n != 2 {
		t.Errorf("%d conflict briefings, want one a topic", n)
	}
	if e := store.entries["lab-1"]; e.Version != 2 || !strings.Contains(e.BodyMarkdown, "not ordered") {
		t.Errorf("the entry did not follow: v%d\n%s", e.Version, e.BodyMarkdown)
	}
	if e := store.entries["lab-2"]; e.Version != agents.Version || e.BodyMarkdown != "Written by an agent." {
		t.Errorf("an agent's entry was replaced: %+v", e)
	}
}
