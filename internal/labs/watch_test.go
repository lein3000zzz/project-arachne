package labs

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

type memoryWatchStore struct {
	Store

	mu      sync.Mutex
	now     time.Time
	labs    map[string]Lab
	owners  map[string]string
	sources map[string][]Source
	marked  []markedWatch
}

type markedWatch struct {
	labID  string
	at     time.Time
	nextAt time.Time
}

func newMemoryWatchStore(now time.Time) *memoryWatchStore {
	return &memoryWatchStore{
		now:     now,
		labs:    map[string]Lab{},
		owners:  map[string]string{},
		sources: map[string][]Source{},
	}
}

func (m *memoryWatchStore) Create(_ context.Context, ownerID, name, topic string, engines []string) (Lab, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	id := "lab-" + name
	lab := Lab{
		ID:        id,
		Name:      name,
		Topic:     topic,
		CreatedAt: m.now,
		UpdatedAt: m.now,
		Engines:   slices.Clone(engines),
	}
	m.labs[id] = lab
	m.owners[id] = ownerID

	return lab, nil
}

func (m *memoryWatchStore) Get(_ context.Context, ownerID, labID string) (Lab, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	lab, ok := m.labs[labID]
	if !ok || m.owners[labID] != ownerID {
		return Lab{}, ErrNotFound
	}

	return lab, nil
}

func (m *memoryWatchStore) Sources(_ context.Context, ownerID, labID string) ([]Source, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.labs[labID]; !ok || m.owners[labID] != ownerID {
		return nil, ErrNotFound
	}

	return slices.Clone(m.sources[labID]), nil
}

func (m *memoryWatchStore) SetWatch(_ context.Context, ownerID, labID string, hours int) (Lab, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	lab, ok := m.labs[labID]
	if !ok || m.owners[labID] != ownerID {
		return Lab{}, ErrNotFound
	}

	lab.WatchHours = hours
	if hours > 0 {
		next := m.now.Add(time.Duration(hours) * time.Hour)
		lab.WatchNextAt = &next
	} else {
		lab.WatchNextAt = nil
	}

	m.labs[labID] = lab

	return lab, nil
}

func (m *memoryWatchStore) DueWatches(_ context.Context, now time.Time, limit int) ([]DueWatch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var due []DueWatch
	for id, lab := range m.labs {
		if lab.WatchHours > 0 && lab.WatchNextAt != nil && !lab.WatchNextAt.After(now) {
			due = append(due, DueWatch{ID: id, OwnerID: m.owners[id], WatchHours: lab.WatchHours})
		}
	}

	slices.SortFunc(due, func(a, b DueWatch) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})

	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}

	return due, nil
}

func (m *memoryWatchStore) MarkWatched(_ context.Context, labID string, at, nextAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.marked = append(m.marked, markedWatch{labID: labID, at: at, nextAt: nextAt})

	if lab, ok := m.labs[labID]; ok {
		last := at
		lab.WatchLastAt = &last
		if lab.WatchHours > 0 {
			next := nextAt
			lab.WatchNextAt = &next
		} else {
			lab.WatchNextAt = nil
		}
		m.labs[labID] = lab
	}

	return nil
}

type fakeRefresher struct {
	mu      sync.Mutex
	calls   []string
	failFor map[string]error
}

func (f *fakeRefresher) Refresh(_ context.Context, ownerID, labID, sourceID string) (SourceStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, ownerID+"/"+labID+"/"+sourceID)
	if err, ok := f.failFor[sourceID]; ok {
		return SourceStatus{}, err
	}

	return SourceStatus{Source: Source{ID: sourceID, LabID: labID}}, nil
}

type fakeLocker struct {
	mu       sync.Mutex
	ok       bool
	err      error
	acquired int
	released int
}

func (l *fakeLocker) TryWatchLock(context.Context) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.err != nil {
		return nil, false, l.err
	}
	if !l.ok {
		return nil, false, nil
	}

	l.acquired++

	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.released++
	}, true, nil
}

func TestLabWatchDefaultsOffOnCreate(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store := newMemoryWatchStore(now)
	svc := NewService(store, nil, nil, Limits{MaxSources: 10})

	detail, err := svc.Create(context.Background(), "u1", "Go", "runtime", nil, []string{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if detail.WatchHours != 0 {
		t.Fatalf("WatchHours = %d, want 0", detail.WatchHours)
	}
	if detail.WatchLastAt != nil || detail.WatchNextAt != nil {
		t.Fatalf("watch timestamps = (%v, %v), want both nil", detail.WatchLastAt, detail.WatchNextAt)
	}

	due, err := store.DueWatches(context.Background(), now.Add(1000*time.Hour), 20)
	if err != nil || len(due) != 0 {
		t.Fatalf("DueWatches = (%v, %v), want empty", due, err)
	}
}

func TestSetWatchValidation(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store := newMemoryWatchStore(now)
	svc := NewService(store, nil, nil, Limits{MaxSources: 10})

	detail, err := svc.Create(context.Background(), "u1", "Go", "runtime", nil, []string{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	for _, bad := range []int{-24, -1, 1, 12, 23, 25, 48, 167, 719, 721, 8760} {
		if _, err := svc.SetWatch(context.Background(), "u1", detail.ID, bad); !errors.Is(err, ErrInvalidWatch) {
			t.Errorf("SetWatch(%d): got %v, want ErrInvalidWatch", bad, err)
		}
	}

	for _, hours := range []int{WatchDaily, WatchWeekly, WatchMonthly} {
		got, err := svc.SetWatch(context.Background(), "u1", detail.ID, hours)
		if err != nil {
			t.Fatalf("SetWatch(%d): %v", hours, err)
		}

		wantNext := now.Add(time.Duration(hours) * time.Hour)
		if got.WatchHours != hours || got.WatchNextAt == nil || !got.WatchNextAt.Equal(wantNext) {
			t.Fatalf("SetWatch(%d): got hours=%d next=%v, want %v", hours, got.WatchHours, got.WatchNextAt, wantNext)
		}
	}

	got, err := svc.SetWatch(context.Background(), "u1", detail.ID, WatchOff)
	if err != nil {
		t.Fatalf("SetWatch(0): %v", err)
	}
	if got.WatchHours != 0 || got.WatchNextAt != nil {
		t.Fatalf("SetWatch(0): got hours=%d next=%v, want 0 and nil", got.WatchHours, got.WatchNextAt)
	}

	if _, err := svc.SetWatch(context.Background(), "other", detail.ID, WatchDaily); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner: got %v, want ErrNotFound", err)
	}
}

func TestWatcherSweepRefreshesNonUploadAndReschedules(t *testing.T) {
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)

	store := newMemoryWatchStore(now)
	store.labs["lab-1"] = Lab{ID: "lab-1", WatchHours: WatchDaily, WatchNextAt: &past}
	store.owners["lab-1"] = "u1"
	store.sources["lab-1"] = []Source{
		{ID: "s-link", LabID: "lab-1", Kind: KindLink, URL: "https://go.dev/"},
		{ID: "s-upload", LabID: "lab-1", Kind: KindUpload, URL: "https://uploads.arachne.invalid/a"},
		{ID: "s-research", LabID: "lab-1", Kind: KindResearch, URL: "https://arxiv.org/abs/1"},
	}

	store.labs["lab-2"] = Lab{ID: "lab-2", WatchHours: WatchWeekly, WatchNextAt: &past}
	store.owners["lab-2"] = "u2"
	store.sources["lab-2"] = []Source{
		{ID: "s-ref", LabID: "lab-2", Kind: KindReference, URL: "https://example.org/ref"},
	}

	store.labs["lab-future"] = Lab{ID: "lab-future", WatchHours: WatchDaily, WatchNextAt: &future}
	store.owners["lab-future"] = "u1"
	store.sources["lab-future"] = []Source{
		{ID: "s-future", LabID: "lab-future", Kind: KindLink, URL: "https://example.org/later"},
	}

	store.labs["lab-off"] = Lab{ID: "lab-off", WatchHours: WatchOff}
	store.owners["lab-off"] = "u1"
	store.sources["lab-off"] = []Source{
		{ID: "s-off", LabID: "lab-off", Kind: KindLink, URL: "https://example.org/off"},
	}

	refresher := &fakeRefresher{failFor: map[string]error{"s-link": errors.New("crawler busy")}}
	locker := &fakeLocker{ok: true}

	watcher := NewWatcher(nil, store, refresher, time.Minute).WithLocker(locker)
	watcher.now = func() time.Time { return now }

	if err := watcher.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}

	wantCalls := []string{"u1/lab-1/s-link", "u1/lab-1/s-research", "u2/lab-2/s-ref"}
	if !slices.Equal(refresher.calls, wantCalls) {
		t.Fatalf("refreshed = %v, want %v", refresher.calls, wantCalls)
	}

	if locker.acquired != 1 || locker.released != 1 {
		t.Fatalf("lock acquired=%d released=%d, want 1/1", locker.acquired, locker.released)
	}

	if len(store.marked) != 2 {
		t.Fatalf("marked = %+v, want 2 entries", store.marked)
	}

	if store.marked[0].labID != "lab-1" || !store.marked[0].at.Equal(now) || !store.marked[0].nextAt.Equal(now.Add(24*time.Hour)) {
		t.Errorf("lab-1 marked = %+v", store.marked[0])
	}
	if store.marked[1].labID != "lab-2" || !store.marked[1].at.Equal(now) || !store.marked[1].nextAt.Equal(now.Add(168*time.Hour)) {
		t.Errorf("lab-2 marked = %+v", store.marked[1])
	}

	// Second sweep at the same timestamp must find nothing due.
	refresher.calls = nil
	if err := watcher.Sweep(context.Background()); err != nil {
		t.Fatalf("second Sweep: %v", err)
	}
	if len(refresher.calls) != 0 {
		t.Fatalf("second Sweep refreshed %v, want none", refresher.calls)
	}
}

func TestWatcherLockContentionAndErrors(t *testing.T) {
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)

	store := newMemoryWatchStore(now)
	store.labs["lab-1"] = Lab{ID: "lab-1", WatchHours: WatchDaily, WatchNextAt: &past}
	store.owners["lab-1"] = "u1"
	store.sources["lab-1"] = []Source{{ID: "s-1", LabID: "lab-1", Kind: KindLink}}

	refresher := &fakeRefresher{}
	w := NewWatcher(nil, store, refresher, time.Minute).WithLocker(&fakeLocker{ok: false})
	w.now = func() time.Time { return now }

	if err := w.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep when lock held: %v", err)
	}
	if len(refresher.calls) != 0 || len(store.marked) != 0 {
		t.Fatalf("expected no work when lock held: calls=%v marked=%v", refresher.calls, store.marked)
	}

	lockErr := errors.New("db unreachable")
	w = NewWatcher(nil, store, refresher, time.Minute).WithLocker(&fakeLocker{err: lockErr})
	if err := w.Sweep(context.Background()); !errors.Is(err, lockErr) {
		t.Fatalf("Sweep with lock error: got %v, want %v", err, lockErr)
	}
}

func TestWatcherRunCancelsCleanly(t *testing.T) {
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)

	store := newMemoryWatchStore(now)
	store.labs["lab-1"] = Lab{ID: "lab-1", WatchHours: WatchDaily, WatchNextAt: &past}
	store.owners["lab-1"] = "u1"
	store.sources["lab-1"] = []Source{{ID: "s-1", LabID: "lab-1", Kind: KindLink}}

	refresher := &fakeRefresher{}
	w := NewWatcher(nil, store, refresher, 10*time.Millisecond)
	w.now = func() time.Time { return now }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()

	deadline := time.After(2 * time.Second)
	for {
		refresher.mu.Lock()
		n := len(refresher.calls)
		refresher.mu.Unlock()
		if n > 0 {
			break
		}
		select {
		case <-deadline:
			cancel()
			t.Fatal("watcher did not run initial sweep in time")
		case <-time.After(5 * time.Millisecond):
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not stop after context cancellation")
	}
}
