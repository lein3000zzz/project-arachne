package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func testUUID(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
}

type memStore struct {
	mu      sync.Mutex
	nextID  int
	now     time.Time
	entries []Detail
}

func newMemStore() *memStore {
	return &memStore{now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
}

func (m *memStore) Add(_ context.Context, d Detail) (Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.nextID++
	m.now = m.now.Add(time.Second)

	d.ID = testUUID(1000 + m.nextID)
	d.CreatedAt = m.now
	if d.LabIDs == nil {
		d.LabIDs = []string{}
	} else {
		d.LabIDs = slices.Clone(d.LabIDs)
	}
	if d.Result != nil {
		d.Result = slices.Clone(d.Result)
	}

	m.entries = append(m.entries, d)

	return d.Entry, nil
}

func (m *memStore) UpdateResult(_ context.Context, ownerID, id string, result json.RawMessage, abstain bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i := range m.entries {
		if m.entries[i].OwnerID == ownerID && m.entries[i].ID == id {
			m.entries[i].Result = slices.Clone(result)
			m.entries[i].Abstain = abstain
			return nil
		}
	}

	return ErrNotFound
}

func (m *memStore) List(_ context.Context, ownerID string, filter Filter) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	q := strings.ToLower(filter.Query)
	out := make([]Entry, 0)

	for i := len(m.entries) - 1; i >= 0; i-- {
		d := m.entries[i]
		if d.OwnerID != ownerID {
			continue
		}
		if filter.Kind != "" && d.Kind != filter.Kind {
			continue
		}
		if filter.LabID != "" && !slices.Contains(d.LabIDs, filter.LabID) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(d.Query), q) && !strings.Contains(strings.ToLower(d.AnswerPreview), q) {
			continue
		}

		out = append(out, d.Entry)
		if len(out) >= filter.Limit {
			break
		}
	}

	return out, nil
}

func (m *memStore) Get(_ context.Context, ownerID, id string) (Detail, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, d := range m.entries {
		if d.OwnerID == ownerID && d.ID == id {
			return d, nil
		}
	}

	return Detail{}, ErrNotFound
}

func (m *memStore) Delete(_ context.Context, ownerID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, d := range m.entries {
		if d.OwnerID == ownerID && d.ID == id {
			m.entries = append(m.entries[:i], m.entries[i+1:]...)
			return nil
		}
	}

	return ErrNotFound
}

func (m *memStore) Clear(_ context.Context, ownerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	kept := m.entries[:0]
	for _, d := range m.entries {
		if d.OwnerID != ownerID {
			kept = append(kept, d)
		}
	}
	m.entries = kept

	return nil
}

func (m *memStore) Prune(_ context.Context, ownerID string, keep int) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	seen := 0
	var kept []Detail
	for i := len(m.entries) - 1; i >= 0; i-- {
		d := m.entries[i]
		if d.OwnerID == ownerID {
			seen++
			if seen > keep {
				continue
			}
		}
		kept = append(kept, d)
	}
	slices.Reverse(kept)
	m.entries = kept

	return nil
}

func TestAddGetUpdateAndDelete(t *testing.T) {
	ctx := context.Background()
	svc := NewService(newMemStore())
	ownerA := testUUID(1)
	ownerB := testUUID(2)
	lab1 := testUUID(10)

	entry, err := svc.Add(ctx, Detail{
		Entry: Entry{
			OwnerID:       ownerA,
			Kind:          KindAnswer,
			Query:         "  How do   goroutines leak? ",
			LabIDs:        []string{strings.ToUpper(lab1), lab1, "not-a-uuid"},
			Mode:          "hybrid",
			Host:          "go.dev",
			Scope:         "labs",
			AnswerPreview: "## Summary\nUse [context cancellation](https://go.dev) to stop leaks [1][2].",
			SourcesCount:  3,
			CitedCount:    2,
		},
		Result: json.RawMessage(`{"answer":"Use context cancellation [1]."}`),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	if entry.Query != "How do goroutines leak?" {
		t.Errorf("Query = %q", entry.Query)
	}
	if !slices.Equal(entry.LabIDs, []string{lab1}) {
		t.Errorf("LabIDs = %v, want [%s]", entry.LabIDs, lab1)
	}
	if entry.AnswerPreview != "Summary Use context cancellation to stop leaks." {
		t.Errorf("AnswerPreview = %q", entry.AnswerPreview)
	}

	if _, err := svc.Get(ctx, ownerB, entry.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other user Get err = %v, want ErrNotFound", err)
	}
	if _, err := svc.Get(ctx, ownerA, "bad-uuid"); !errors.Is(err, ErrNotFound) {
		t.Errorf("bad uuid Get err = %v, want ErrNotFound", err)
	}

	updated := json.RawMessage(`{"answer":"Use context cancellation [1].","verification":{"abstain":{"recommend":true}}}`)
	if err := svc.UpdateResult(ctx, ownerA, entry.ID, updated, true); err != nil {
		t.Fatalf("UpdateResult: %v", err)
	}

	got, err := svc.Get(ctx, ownerA, entry.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !got.Abstain || string(got.Result) != string(updated) {
		t.Errorf("Get after update = %+v", got)
	}

	if err := svc.Delete(ctx, ownerB, entry.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other user Delete err = %v, want ErrNotFound", err)
	}
	if err := svc.Delete(ctx, ownerA, entry.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := svc.Get(ctx, ownerA, entry.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete err = %v, want ErrNotFound", err)
	}
}

func TestListFiltersAndClear(t *testing.T) {
	ctx := context.Background()
	svc := NewService(newMemStore())
	ownerA := testUUID(1)
	ownerB := testUUID(2)
	lab1 := testUUID(11)
	lab2 := testUUID(12)

	add := func(owner string, kind Kind, q, preview string, labs []string) Entry {
		t.Helper()
		e, err := svc.Add(ctx, Detail{
			Entry: Entry{OwnerID: owner, Kind: kind, Query: q, AnswerPreview: preview, LabIDs: labs},
		})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}

	e1 := add(ownerA, KindAnswer, "raft consensus", "Leaders replicate logs", []string{lab1})
	e2 := add(ownerA, KindWeb, "zig release notes", "New compiler backend", nil)
	e3 := add(ownerA, KindSearch, "milvus hnsw", "Vector index tuning", []string{lab1, lab2})
	_ = add(ownerB, KindAnswer, "raft consensus", "Other user entry", []string{lab1})

	all, err := svc.List(ctx, ownerA, Filter{})
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	if len(all) != 3 || all[0].ID != e3.ID || all[1].ID != e2.ID || all[2].ID != e1.ID {
		t.Errorf("List order = %+v", all)
	}

	byKind, err := svc.List(ctx, ownerA, Filter{Kind: KindWeb})
	if err != nil || len(byKind) != 1 || byKind[0].ID != e2.ID {
		t.Errorf("List kind=web = %+v, %v", byKind, err)
	}

	byLab, err := svc.List(ctx, ownerA, Filter{LabID: lab2})
	if err != nil || len(byLab) != 1 || byLab[0].ID != e3.ID {
		t.Errorf("List lab2 = %+v, %v", byLab, err)
	}

	badLab, err := svc.List(ctx, ownerA, Filter{LabID: "not-a-uuid"})
	if err != nil || len(badLab) != 0 {
		t.Errorf("List bad lab = %+v, %v", badLab, err)
	}

	byPreview, err := svc.List(ctx, ownerA, Filter{Query: "compiler"})
	if err != nil || len(byPreview) != 1 || byPreview[0].ID != e2.ID {
		t.Errorf("List query=compiler = %+v, %v", byPreview, err)
	}

	limited, err := svc.List(ctx, ownerA, Filter{Limit: 2})
	if err != nil || len(limited) != 2 {
		t.Errorf("List limit=2 = %d, %v", len(limited), err)
	}

	if err := svc.Clear(ctx, ownerA); err != nil {
		t.Fatalf("Clear: %v", err)
	}

	afterClear, err := svc.List(ctx, ownerA, Filter{})
	if err != nil || len(afterClear) != 0 {
		t.Errorf("ownerA after clear = %d, %v", len(afterClear), err)
	}
	otherAfter, err := svc.List(ctx, ownerB, Filter{})
	if err != nil || len(otherAfter) != 1 {
		t.Errorf("ownerB must stay intact after ownerA clear: %d, %v", len(otherAfter), err)
	}
}

func TestRetentionCap(t *testing.T) {
	ctx := context.Background()
	svc := NewService(newMemStore()).WithRetention(5)
	owner := testUUID(1)

	for i := range 8 {
		if _, err := svc.Add(ctx, Detail{
			Entry: Entry{OwnerID: owner, Kind: KindSearch, Query: fmt.Sprintf("query %d", i)},
		}); err != nil {
			t.Fatalf("Add %d: %v", i, err)
		}
	}

	entries, err := svc.List(ctx, owner, Filter{Limit: 20})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 5 {
		t.Fatalf("len = %d, want 5", len(entries))
	}
	if entries[0].Query != "query 7" || entries[4].Query != "query 3" {
		t.Errorf("kept queries = %q .. %q", entries[0].Query, entries[4].Query)
	}
}

func TestValidationErrors(t *testing.T) {
	ctx := context.Background()
	svc := NewService(newMemStore())
	owner := testUUID(1)

	cases := []struct {
		name string
		fn   func() error
	}{
		{"bad owner", func() error {
			_, err := svc.Add(ctx, Detail{Entry: Entry{OwnerID: "bad", Kind: KindAnswer, Query: "x"}})
			return err
		}},
		{"bad kind", func() error {
			_, err := svc.Add(ctx, Detail{Entry: Entry{OwnerID: owner, Kind: "bogus", Query: "x"}})
			return err
		}},
		{"empty query", func() error {
			_, err := svc.Add(ctx, Detail{Entry: Entry{OwnerID: owner, Kind: KindAnswer, Query: "   "}})
			return err
		}},
		{"bad json", func() error {
			_, err := svc.Add(ctx, Detail{Entry: Entry{OwnerID: owner, Kind: KindAnswer, Query: "x"}, Result: json.RawMessage(`{bad`)})
			return err
		}},
		{"list bad kind", func() error {
			_, err := svc.List(ctx, owner, Filter{Kind: "bogus"})
			return err
		}},
		{"update bad json", func() error {
			return svc.UpdateResult(ctx, owner, testUUID(9), json.RawMessage(`{bad`), false)
		}},
	}

	for _, tc := range cases {
		if err := tc.fn(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", tc.name, err)
		}
	}
}

func TestPreviewFormattingAndTruncation(t *testing.T) {
	md := "# Title\n- **Bold** [Go spec](https://go.dev/ref/spec) says `defer` runs last [1, 2].\n> Quoted line [3]"
	got := Preview(md)
	want := "Title Bold Go spec says defer runs last. Quoted line"
	if got != want {
		t.Errorf("Preview = %q, want %q", got, want)
	}

	long := strings.Repeat("слово ", 80)
	trunc := Preview(long)
	if !strings.HasSuffix(trunc, "…") {
		t.Errorf("expected ellipsis: %q", trunc)
	}
	if n := utf8.RuneCountInString(trunc); n > maxPreviewRunes {
		t.Errorf("rune count = %d > %d", n, maxPreviewRunes)
	}
}
