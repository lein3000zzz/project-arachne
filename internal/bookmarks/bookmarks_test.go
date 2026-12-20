package bookmarks

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

type memKey struct {
	ownerID  string
	kind     string
	targetID string
}

type memStore struct {
	mu    sync.RWMutex
	byID  map[uuid.UUID]Bookmark
	byKey map[memKey]uuid.UUID
	err   error
}

func newMemStore() *memStore {
	return &memStore{
		byID:  make(map[uuid.UUID]Bookmark),
		byKey: make(map[memKey]uuid.UUID),
	}
}

func (m *memStore) List(_ context.Context, ownerID, kind, collection string) ([]Bookmark, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.err != nil {
		return nil, m.err
	}

	var out []Bookmark
	for _, b := range m.byID {
		if b.OwnerID != ownerID {
			continue
		}
		if kind != "" && b.Kind != kind {
			continue
		}
		if collection != "" && b.Collection != collection {
			continue
		}
		out = append(out, b)
	}

	slices.SortFunc(out, func(a, b Bookmark) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.ID.String(), a.ID.String())
	})

	return out, nil
}

func (m *memStore) Save(_ context.Context, b Bookmark) (Bookmark, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.err != nil {
		return Bookmark{}, m.err
	}

	key := memKey{ownerID: b.OwnerID, kind: b.Kind, targetID: b.TargetID}
	if existingID, ok := m.byKey[key]; ok {
		prev := m.byID[existingID]
		prev.Title = b.Title
		prev.URL = b.URL
		prev.Note = b.Note
		prev.Collection = b.Collection
		m.byID[existingID] = prev
		return prev, nil
	}

	m.byID[b.ID] = b
	m.byKey[key] = b.ID
	return b, nil
}

func (m *memStore) Delete(_ context.Context, ownerID string, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.err != nil {
		return m.err
	}

	b, ok := m.byID[id]
	if !ok || b.OwnerID != ownerID {
		return ErrNotFound
	}

	delete(m.byID, id)
	delete(m.byKey, memKey{ownerID: b.OwnerID, kind: b.Kind, targetID: b.TargetID})
	return nil
}

func (m *memStore) Collections(_ context.Context, ownerID string) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.err != nil {
		return nil, m.err
	}

	seen := make(map[string]struct{})
	var out []string
	for _, b := range m.byID {
		if b.OwnerID != ownerID || b.Collection == "" {
			continue
		}
		if _, dup := seen[b.Collection]; dup {
			continue
		}
		seen[b.Collection] = struct{}{}
		out = append(out, b.Collection)
	}
	slices.Sort(out)
	return out, nil
}

func TestNormalizeCollectionAndKind(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Reading List", "reading-list"},
		{"  #Thesis!!  ", "thesis"},
		{"  ---My__Notes--- ", "my__notes"},
		{"Читалка 2026", "читалка-2026"},
		{"", ""},
		{"   ###   ", ""},
		{strings.Repeat("a", 60), strings.Repeat("a", maxCollectionRunes)},
	}
	for _, tc := range cases {
		if got := NormalizeCollection(tc.in); got != tc.want {
			t.Errorf("NormalizeCollection(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	for _, valid := range []string{"topic", "SOURCE", " Claim ", "thread"} {
		if _, err := NormalizeKind(valid); err != nil {
			t.Errorf("NormalizeKind(%q) unexpected err: %v", valid, err)
		}
	}
	for _, invalid := range []string{"", "tag", "page", "unknown"} {
		if _, err := NormalizeKind(invalid); !errors.Is(err, ErrInvalid) {
			t.Errorf("NormalizeKind(%q) err = %v, want ErrInvalid", invalid, err)
		}
	}
}

func TestServiceSaveUpsertFilterDeleteAndIsolation(t *testing.T) {
	store := newMemStore()
	svc := NewService(store)
	ctx := context.Background()

	// Save initial bookmarks for Alice.
	b1, err := svc.Save(ctx, "alice", SaveRequest{
		Kind:       "Source",
		TargetID:   "https://example.com/paper1",
		Title:      "Solid-State Electrolytes",
		URL:        "https://example.com/paper1",
		Note:       "Read section 3",
		Collection: "Reading List",
	})
	if err != nil {
		t.Fatalf("Save b1: %v", err)
	}
	if b1.ID == uuid.Nil || b1.Kind != KindSource || b1.Collection != "reading-list" {
		t.Fatalf("unexpected b1: %+v", b1)
	}

	// Upsert on (owner_id, kind, target_id) keeps ID and updates metadata.
	b1Updated, err := svc.Save(ctx, "alice", SaveRequest{
		Kind:       "source",
		TargetID:   "https://example.com/paper1",
		Title:      "Solid-State Electrolytes (2026)",
		URL:        "https://example.com/paper1",
		Note:       "Key conductivity table",
		Collection: "Thesis",
	})
	if err != nil {
		t.Fatalf("Upsert b1: %v", err)
	}
	if b1Updated.ID != b1.ID {
		t.Fatalf("upsert created new ID %v, want %v", b1Updated.ID, b1.ID)
	}
	if b1Updated.Collection != "thesis" || b1Updated.Note != "Key conductivity table" {
		t.Fatalf("upsert did not update fields: %+v", b1Updated)
	}

	// Save second bookmark for Alice (topic) and one for Bob (same target_id).
	b2, err := svc.Save(ctx, "alice", SaveRequest{
		Kind:       "topic",
		TargetID:   uuid.NewString(),
		Title:      "Napoleon History",
		Collection: "Reading List",
	})
	if err != nil {
		t.Fatalf("Save b2: %v", err)
	}
	bBob, err := svc.Save(ctx, "bob", SaveRequest{
		Kind:       "source",
		TargetID:   "https://example.com/paper1",
		Title:      "Bob's copy",
		Collection: "Bob Secret",
	})
	if err != nil {
		t.Fatalf("Save bBob: %v", err)
	}
	if bBob.ID == b1.ID {
		t.Fatalf("bob bookmark collided with alice's ID")
	}

	// Collections are owner-isolated and sorted.
	cols, err := svc.Collections(ctx, "alice")
	if err != nil {
		t.Fatalf("Collections alice: %v", err)
	}
	if !slices.Equal(cols, []string{"reading-list", "thesis"}) {
		t.Fatalf("Collections alice = %v, want [reading-list thesis]", cols)
	}

	// List filters by kind and collection.
	allAlice, err := svc.List(ctx, "alice", "", "")
	if err != nil || len(allAlice) != 2 {
		t.Fatalf("List all alice = %d err=%v, want 2", len(allAlice), err)
	}
	onlyThesis, err := svc.List(ctx, "alice", "", "THESIS")
	if err != nil || len(onlyThesis) != 1 || onlyThesis[0].ID != b1.ID {
		t.Fatalf("List thesis = %+v err=%v", onlyThesis, err)
	}
	onlyTopic, err := svc.List(ctx, "alice", "topic", "")
	if err != nil || len(onlyTopic) != 1 || onlyTopic[0].ID != b2.ID {
		t.Fatalf("List topic = %+v err=%v", onlyTopic, err)
	}

	// Cross-user Delete returns ErrNotFound.
	if err := svc.Delete(ctx, "alice", bBob.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("alice delete bob bookmark err = %v, want ErrNotFound", err)
	}

	// Owner Delete succeeds and removes item.
	if err := svc.Delete(ctx, "alice", b2.ID); err != nil {
		t.Fatalf("alice delete own bookmark: %v", err)
	}
	if err := svc.Delete(ctx, "alice", b2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete already deleted bookmark err = %v, want ErrNotFound", err)
	}

	// Empty list for new user returns non-nil empty slice.
	empty, err := svc.List(ctx, "charlie", "", "")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("charlie list = %#v err=%v", empty, err)
	}
}

func TestServiceValidation(t *testing.T) {
	svc := NewService(newMemStore())
	ctx := context.Background()

	if _, err := svc.List(ctx, "  ", "", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty owner List err = %v", err)
	}
	if _, err := svc.List(ctx, "alice", "invalid-kind", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid kind List err = %v", err)
	}
	if _, err := svc.Save(ctx, "", SaveRequest{Kind: "topic", TargetID: "1"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty owner Save err = %v", err)
	}
	if _, err := svc.Save(ctx, "alice", SaveRequest{Kind: "bad", TargetID: "1"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad kind Save err = %v", err)
	}
	if _, err := svc.Save(ctx, "alice", SaveRequest{Kind: "topic", TargetID: "   "}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty target Save err = %v", err)
	}
	if _, err := svc.Save(ctx, "alice", SaveRequest{Kind: "claim", TargetID: "1", Note: strings.Repeat("x", maxNoteRunes+1)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized note Save err = %v", err)
	}
	if err := svc.Delete(ctx, "alice", uuid.Nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil id Delete err = %v", err)
	}
	if _, err := svc.Collections(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty owner Collections err = %v", err)
	}
}

func TestServiceConcurrentAccessRace(t *testing.T) {
	svc := NewService(newMemStore())
	ctx := context.Background()

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			owner := fmt.Sprintf("user-%d", worker%3)
			for i := range 25 {
				target := fmt.Sprintf("target-%d", i%5)
				saved, err := svc.Save(ctx, owner, SaveRequest{
					Kind:       KindSource,
					TargetID:   target,
					Title:      fmt.Sprintf("Title %d-%d", worker, i),
					Collection: fmt.Sprintf("col-%d", i%3),
				})
				if err != nil {
					t.Errorf("Save: %v", err)
					return
				}
				if _, err := svc.List(ctx, owner, KindSource, ""); err != nil {
					t.Errorf("List: %v", err)
					return
				}
				if _, err := svc.Collections(ctx, owner); err != nil {
					t.Errorf("Collections: %v", err)
					return
				}
				if i%4 == 0 {
					// Another goroutine for the same owner may have deleted it concurrently.
					if err := svc.Delete(ctx, owner, saved.ID); err != nil && !errors.Is(err, ErrNotFound) {
						t.Errorf("Delete: %v", err)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
