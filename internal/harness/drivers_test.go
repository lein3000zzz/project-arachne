package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/endpoints"
	"web-crawler/internal/llm"
)

var testSealKey = []byte("0123456789abcdef0123456789abcdef")

type memoryDriverStore struct {
	mu      sync.Mutex
	seq     int
	records map[string]DriverRecord
}

func newMemoryDriverStore() *memoryDriverStore {
	return &memoryDriverStore{records: make(map[string]DriverRecord)}
}

func (m *memoryDriverStore) List(_ context.Context, userID string) ([]DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []DriverRecord
	for _, rec := range m.records {
		if rec.Driver.OwnerID == userID || rec.Driver.Shared {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (m *memoryDriverStore) Get(_ context.Context, id string) (DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.records[id]
	if !ok {
		return DriverRecord{}, ErrDriverNotFound
	}
	return rec, nil
}

func (m *memoryDriverStore) GetDefault(_ context.Context, userID string) (DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var sharedDefault *DriverRecord
	for _, rec := range m.records {
		if !rec.Driver.IsDefault {
			continue
		}
		if rec.Driver.OwnerID == userID {
			return rec, nil
		}
		if rec.Driver.Shared {
			cp := rec
			sharedDefault = &cp
		}
	}
	if sharedDefault != nil {
		return *sharedDefault, nil
	}
	return DriverRecord{}, ErrDriverNotFound
}

func (m *memoryDriverStore) Create(_ context.Context, d Driver, sealedKey []byte) (DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.seq++
	d.ID = fmt.Sprintf("00000000-0000-7000-8000-%012d", m.seq)
	now := time.Now().UTC()
	d.CreatedAt = now
	d.UpdatedAt = now
	d.KeySet = len(sealedKey) > 0

	rec := DriverRecord{Driver: d, SealedKey: append([]byte(nil), sealedKey...)}
	m.records[d.ID] = rec
	return rec, nil
}

func (m *memoryDriverStore) Update(_ context.Context, d Driver, sealedKey []byte) (DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.records[d.ID]; !ok {
		return DriverRecord{}, ErrDriverNotFound
	}
	d.UpdatedAt = time.Now().UTC()
	d.KeySet = len(sealedKey) > 0
	rec := DriverRecord{Driver: d, SealedKey: append([]byte(nil), sealedKey...)}
	m.records[d.ID] = rec
	return rec, nil
}

func (m *memoryDriverStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.records[id]; !ok {
		return ErrDriverNotFound
	}
	delete(m.records, id)
	return nil
}

func (m *memoryDriverStore) SetDefault(_ context.Context, ownerID, driverID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	target, ok := m.records[driverID]
	if !ok {
		return ErrDriverNotFound
	}
	for id, rec := range m.records {
		if rec.Driver.OwnerID == ownerID && rec.Driver.IsDefault {
			rec.Driver.IsDefault = false
			m.records[id] = rec
		}
	}
	target.Driver.IsDefault = true
	m.records[driverID] = target
	return nil
}

func (m *memoryDriverStore) TouchLastSeen(_ context.Context, id, status string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.records[id]
	if !ok {
		return ErrDriverNotFound
	}
	ts := at
	rec.Driver.LastSeenAt = &ts
	if status != "" {
		rec.Driver.Status = status
	}
	m.records[id] = rec
	return nil
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

func staticLookup(addrs map[string][]string) func(context.Context, string, string) ([]netip.Addr, error) {
	return func(_ context.Context, _, host string) ([]netip.Addr, error) {
		raw, ok := addrs[strings.ToLower(host)]
		if !ok {
			return nil, fmt.Errorf("unknown host %s", host)
		}
		out := make([]netip.Addr, 0, len(raw))
		for _, ip := range raw {
			out = append(out, netip.MustParseAddr(ip))
		}
		return out, nil
	}
}

func fakeOpenAIServer(t *testing.T, reply string) (*httptest.Server, *string) {
	t.Helper()
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", reply)
	}))
	t.Cleanup(srv.Close)
	return srv, &gotAuth
}

func fakeAnthropicServer(t *testing.T, reply string) (*httptest.Server, *string, *string) {
	t.Helper()
	var gotKey, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-Api-Key")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n")
		fmt.Fprintf(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", reply)
		fmt.Fprintf(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
		fmt.Fprintf(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv, &gotKey, &gotPath
}

func mustHost(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Hostname()
}

type stubLLM struct {
	name  string
	reply string
	calls int
}

func (s *stubLLM) Model() string { return s.name }
func (s *stubLLM) Stream(_ context.Context, _ llm.Request, onDelta func(string) error) (llm.Response, error) {
	s.calls++
	if onDelta != nil {
		_ = onDelta(s.reply)
	}
	return llm.Response{Text: s.reply}, nil
}

type stubWorkerExec struct {
	calls  int
	driver Driver
	reply  string
	err    error
}

func (w *stubWorkerExec) ExecuteChat(_ context.Context, _ string, driver Driver, _ llm.Request, onDelta func(string) error) (llm.Response, error) {
	w.calls++
	w.driver = driver
	if w.err != nil {
		return llm.Response{}, w.err
	}
	if onDelta != nil {
		_ = onDelta(w.reply)
	}
	return llm.Response{Text: w.reply}, nil
}

func TestDriverKeySealer(t *testing.T) {
	s, err := newKeySealer(testSealKey)
	if err != nil {
		t.Fatal(err)
	}

	sealed, err := s.seal("xai-secret-key-9999", "owner-1")
	if err != nil {
		t.Fatal(err)
	}

	if got, err := s.open(sealed, "owner-1"); err != nil || got != "xai-secret-key-9999" {
		t.Fatalf("open = %q, %v", got, err)
	}

	if _, err := s.open(sealed, "owner-2"); !errors.Is(err, ErrKeyUnopenable) {
		t.Errorf("wrong owner opened key: %v", err)
	}

	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := s.open(tampered, "owner-1"); !errors.Is(err, ErrKeyUnopenable) {
		t.Errorf("tampered key opened: %v", err)
	}

	nilSealer, err := newKeySealer(nil)
	if err != nil || nilSealer != nil {
		t.Fatalf("nil key should yield nil sealer without error: %v, %v", nilSealer, err)
	}
	if _, err := nilSealer.seal("secret", "owner-1"); !errors.Is(err, ErrSealUnavailable) {
		t.Errorf("nil sealer seal = %v, want ErrSealUnavailable", err)
	}

	if _, err := newKeySealer([]byte("short")); !errors.Is(err, ErrSealUnavailable) {
		t.Errorf("short key = %v, want ErrSealUnavailable", err)
	}
}

func TestDriverDefaultsValidationAndKeylessMode(t *testing.T) {
	store := newMemoryDriverStore()
	lookup := staticLookup(map[string][]string{
		"api.x.ai":          {"104.18.26.170"},
		"api.anthropic.com": {"160.79.104.10"},
		"internal.corp":     {"10.0.0.5"},
		"cgnat.example":     {"100.64.1.2"},
	})

	svc, err := NewDriverService(store, testSealKey, DriverServiceConfig{
		AllowedHosts: []string{"ollama.lan"},
		LookupIP:     lookup,
	})
	if err != nil {
		t.Fatal(err)
	}

	user := auth.User{ID: "user-1", Username: "alice"}
	ctx := context.Background()

	xai, err := svc.CreateDriver(ctx, user, DriverInput{
		Name:   "Grok Fast",
		Kind:   KindHTTPXAI,
		APIKey: strPtr("xai-1234567890abcd"),
	})
	if err != nil {
		t.Fatalf("create xai: %v", err)
	}
	if xai.BaseURL != DefaultXAIBaseURL || xai.Model != DefaultXAIModel || xai.Provider != llm.ProviderOpenAICompatible || !xai.KeySet || xai.KeyHint != "…abcd" {
		t.Errorf("unexpected xai defaults: %+v", xai)
	}

	rawJSON, _ := json.Marshal(xai)
	if strings.Contains(string(rawJSON), "xai-1234567890abcd") {
		t.Error("API key leaked in Driver JSON")
	}

	anth, err := svc.CreateDriver(ctx, user, DriverInput{
		Name:   "Anthropic Direct",
		Kind:   KindHTTPAnthropic,
		Model:  "sonnet-latest",
		APIKey: strPtr("sk-ant-1234567890wxyz"),
	})
	if err != nil {
		t.Fatalf("create anthropic: %v", err)
	}
	if anth.BaseURL != DefaultAnthropicBaseURL || anth.Provider != llm.ProviderAnthropic || anth.KeyHint != "…wxyz" {
		t.Errorf("unexpected anthropic defaults: %+v", anth)
	}

	// Anthropic without key must fail.
	if _, err := svc.CreateDriver(ctx, user, DriverInput{
		Name:  "Anthropic No Key",
		Kind:  KindHTTPAnthropic,
		Model: "sonnet-latest",
	}); !errors.Is(err, ErrDriverInvalid) {
		t.Errorf("anthropic without key = %v, want ErrDriverInvalid", err)
	}

	// Allowed private host with plain http works for ollama.
	ollama, err := svc.CreateDriver(ctx, user, DriverInput{
		Name:    "Local Ollama",
		Kind:    KindHTTPOllama,
		BaseURL: "http://ollama.lan:11434/v1/",
		Model:   "qwen3:8b",
	})
	if err != nil {
		t.Fatalf("create ollama: %v", err)
	}
	if ollama.BaseURL != "http://ollama.lan:11434/v1" || ollama.KeySet {
		t.Errorf("unexpected ollama: %+v", ollama)
	}

	// SSRF rejections.
	for _, bad := range []DriverInput{
		{Name: "Bad Private", Kind: KindHTTPOpenAI, BaseURL: "https://internal.corp/v1", Model: "m"},
		{Name: "Bad CGNAT", Kind: KindHTTPOpenAI, BaseURL: "https://cgnat.example/v1", Model: "m"},
		{Name: "Bad Plain HTTP", Kind: KindHTTPOpenAI, BaseURL: "http://api.x.ai/v1", Model: "m"},
		{Name: "Bad Userinfo", Kind: KindHTTPOpenAI, BaseURL: "https://u:p@api.x.ai/v1", Model: "m"},
		{Name: "Bad Query", Kind: KindHTTPOpenAI, BaseURL: "https://api.x.ai/v1?x=1", Model: "m"},
		{Name: "Bad Kind", Kind: DriverKind("magic"), BaseURL: "https://api.x.ai/v1", Model: "m"},
		{Name: "Missing Model", Kind: KindHTTPOpenAI, BaseURL: "https://api.x.ai/v1"},
	} {
		if _, err := svc.CreateDriver(ctx, user, bad); !errors.Is(err, ErrDriverInvalid) {
			t.Errorf("%s: got %v, want ErrDriverInvalid", bad.Name, err)
		}
	}

	// Service without seal key still allows worker & keyless drivers, and errors clearly on keyed drivers.
	noKeySvc, err := NewDriverService(newMemoryDriverStore(), nil, DriverServiceConfig{AllowPrivate: true})
	if err != nil {
		t.Fatalf("service without seal key failed: %v", err)
	}
	if _, err := noKeySvc.CreateDriver(ctx, user, DriverInput{Name: "ACP Local", Kind: KindWorkerACP}); err != nil {
		t.Errorf("worker without seal key failed: %v", err)
	}
	if _, err := noKeySvc.CreateDriver(ctx, user, DriverInput{Name: "Keyed XAI", Kind: KindHTTPXAI, APIKey: strPtr("xai-secret-123456")}); !errors.Is(err, ErrSealUnavailable) {
		t.Errorf("keyed driver without seal key = %v, want ErrSealUnavailable", err)
	}
}

func TestMultiUserIsolationAndAdminShared(t *testing.T) {
	store := newMemoryDriverStore()
	svc, err := NewDriverService(store, testSealKey, DriverServiceConfig{
		AllowPrivate:   true,
		ServerProvider: llm.ProviderOpenAICompatible,
		ServerModel:    "server-qwen",
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	admin := auth.User{ID: "admin-1", Username: "root", Admin: true}
	alice := auth.User{ID: "user-1", Username: "alice", Admin: false}
	bob := auth.User{ID: "user-2", Username: "bob", Admin: false}

	// Non-admin cannot create shared driver.
	if _, err := svc.CreateDriver(ctx, alice, DriverInput{
		Name:   "Sneaky Shared",
		Kind:   KindWorkerCLI,
		Shared: boolPtr(true),
	}); !errors.Is(err, ErrDriverForbidden) {
		t.Errorf("non-admin shared create = %v, want ErrDriverForbidden", err)
	}

	// Admin creates shared driver.
	shared, err := svc.CreateDriver(ctx, admin, DriverInput{
		Name:   "Lab Shared Worker",
		Kind:   KindWorkerACP,
		Shared: boolPtr(true),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Alice creates private driver.
	aliceDriver, err := svc.CreateDriver(ctx, alice, DriverInput{
		Name:    "Alice Private",
		Kind:    KindHTTPOpenAI,
		BaseURL: "http://127.0.0.1:9999/v1",
		Model:   "m1",
		APIKey:  strPtr("sk-alice-1234567890"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Bob lists drivers: sees shared + synthetic server-default, never Alice's private driver.
	bobList, err := svc.ListDrivers(ctx, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bobList) != 2 {
		t.Fatalf("bob list len = %d, want 2: %+v", len(bobList), bobList)
	}
	for _, d := range bobList {
		if d.ID == aliceDriver.ID {
			t.Error("bob saw alice's private driver")
		}
	}
	foundSynth := false
	for _, d := range bobList {
		if d.ID == ServerDefaultDriverID && d.Synthetic && d.Model == "server-qwen" && d.IsDefault {
			foundSynth = true
		}
	}
	if !foundSynth {
		t.Errorf("synthetic server-default missing from list: %+v", bobList)
	}

	// Bob cannot update, delete, test, or set-default Alice's driver or admin's shared driver.
	for _, id := range []string{aliceDriver.ID, shared.ID} {
		if _, err := svc.UpdateDriver(ctx, bob, id, DriverInput{Name: "Hijack"}); !errors.Is(err, ErrDriverForbidden) {
			t.Errorf("bob update %s = %v, want ErrDriverForbidden", id, err)
		}
		if err := svc.DeleteDriver(ctx, bob, id); !errors.Is(err, ErrDriverForbidden) {
			t.Errorf("bob delete %s = %v, want ErrDriverForbidden", id, err)
		}
		if _, err := svc.TestDriver(ctx, bob, id); !errors.Is(err, ErrDriverForbidden) {
			t.Errorf("bob test %s = %v, want ErrDriverForbidden", id, err)
		}
		if _, err := svc.SetDefaultDriver(ctx, bob, id); !errors.Is(err, ErrDriverForbidden) {
			t.Errorf("bob default %s = %v, want ErrDriverForbidden", id, err)
		}
	}

	// Admin cannot modify Alice's private driver, but CAN modify shared drivers.
	if _, err := svc.UpdateDriver(ctx, admin, aliceDriver.ID, DriverInput{Name: "Admin Edit"}); !errors.Is(err, ErrDriverForbidden) {
		t.Errorf("admin edit private driver = %v, want ErrDriverForbidden", err)
	}
	if updated, err := svc.UpdateDriver(ctx, admin, shared.ID, DriverInput{Name: "Shared Updated"}); err != nil || updated.Name != "Shared Updated" {
		t.Errorf("admin edit shared = %+v, %v", updated, err)
	}

	// Alice updates model without key -> key preserved; empty key -> key removed.
	upd, err := svc.UpdateDriver(ctx, alice, aliceDriver.ID, DriverInput{Model: "m2"})
	if err != nil || !upd.KeySet || upd.KeyHint != "…7890" || upd.Model != "m2" {
		t.Errorf("preserve key on update: %+v, %v", upd, err)
	}
	upd, err = svc.UpdateDriver(ctx, alice, aliceDriver.ID, DriverInput{APIKey: strPtr("")})
	if err != nil || upd.KeySet || upd.KeyHint != "" {
		t.Errorf("clear key on update: %+v, %v", upd, err)
	}
}

func TestWorkerOnlineComputationAndTestDriver(t *testing.T) {
	store := newMemoryDriverStore()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	openAISrv, gotAuth := fakeOpenAIServer(t, "OK")
	anthSrv, gotAnthKey, gotAnthPath := fakeAnthropicServer(t, "OK")

	svc, err := NewDriverService(store, testSealKey, DriverServiceConfig{
		AllowedHosts: []string{mustHost(t, openAISrv.URL)},
		TestTimeout:  5 * time.Second,
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	user := auth.User{ID: "user-1", Username: "alice"}

	// Worker driver: offline before heartbeat, online within 90s, offline after 90s.
	w, err := svc.CreateDriver(ctx, user, DriverInput{Name: "Local ACP", Kind: KindWorkerACP})
	if err != nil {
		t.Fatal(err)
	}
	if w.Online {
		t.Error("new worker without last_seen_at should be offline")
	}

	_ = store.TouchLastSeen(ctx, w.ID, "online", now.Add(-30*time.Second))
	got, err := svc.GetDriver(ctx, user, w.ID)
	if err != nil || !got.Online {
		t.Fatalf("worker seen 30s ago should be online: %+v, %v", got, err)
	}
	testRes, err := svc.TestDriver(ctx, user, w.ID)
	if err != nil || !testRes.Online {
		t.Errorf("test online worker: %+v, %v", testRes, err)
	}

	_ = store.TouchLastSeen(ctx, w.ID, "online", now.Add(-120*time.Second))
	got, err = svc.GetDriver(ctx, user, w.ID)
	if err != nil || got.Online {
		t.Fatalf("worker seen 120s ago should be offline: %+v, %v", got, err)
	}

	// OpenAI-compatible HTTP test.
	dOpenAI, err := svc.CreateDriver(ctx, user, DriverInput{
		Name:    "OpenAI Test",
		Kind:    KindHTTPOpenAI,
		BaseURL: openAISrv.URL + "/v1",
		Model:   "test-model",
		APIKey:  strPtr("sk-openai-1234567890"),
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.TestDriver(ctx, user, dOpenAI.ID)
	if err != nil || res.Reply != "OK" || !res.Online || *gotAuth != "Bearer sk-openai-1234567890" {
		t.Errorf("test openai driver: %+v, %v, auth=%q", res, err, *gotAuth)
	}

	// Anthropic HTTP test with bare origin (verifies /v1/messages normalization).
	dAnth, err := svc.CreateDriver(ctx, user, DriverInput{
		Name:    "Anthropic Test",
		Kind:    KindHTTPAnthropic,
		BaseURL: anthSrv.URL,
		Model:   "anth-test-model",
		APIKey:  strPtr("sk-ant-1234567890"),
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err = svc.TestDriver(ctx, user, dAnth.ID)
	if err != nil || res.Reply != "OK" || *gotAnthKey != "sk-ant-1234567890" || *gotAnthPath != "/v1/messages" {
		t.Errorf("test anthropic driver: %+v, %v, key=%q, path=%q", res, err, *gotAnthKey, *gotAnthPath)
	}

	// Guarded transport blocks loopback when host is not allowed.
	blockedClient := &http.Client{Transport: guardedTransport(false, nil), Timeout: 5 * time.Second}
	if _, err := blockedClient.Get(openAISrv.URL); err == nil || !strings.Contains(err.Error(), "inside the server's network") {
		t.Errorf("guardedTransport dialled loopback: %v", err)
	}
}

func TestDriverRouterPriorityAndFallback(t *testing.T) {
	store := newMemoryDriverStore()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	srv1, _ := fakeOpenAIServer(t, "from-alice-http")
	srvShared, _ := fakeOpenAIServer(t, "from-shared-http")

	svc, err := NewDriverService(store, testSealKey, DriverServiceConfig{
		AllowPrivate: true,
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	admin := auth.User{ID: "admin-1", Username: "root", Admin: true}
	alice := auth.User{ID: "user-1", Username: "alice"}
	bob := auth.User{ID: "user-2", Username: "bob"}

	aliceHTTP, err := svc.CreateDriver(ctx, alice, DriverInput{
		Name:    "Alice HTTP",
		Kind:    KindHTTPOpenAI,
		BaseURL: srv1.URL + "/v1",
		Model:   "alice-model",
	})
	if err != nil {
		t.Fatal(err)
	}

	sharedHTTP, err := svc.CreateDriver(ctx, admin, DriverInput{
		Name:    "Shared HTTP",
		Kind:    KindHTTPOpenAI,
		BaseURL: srvShared.URL + "/v1",
		Model:   "shared-model",
		Shared:  boolPtr(true),
	})
	if err != nil {
		t.Fatal(err)
	}

	aliceWorker, err := svc.CreateDriver(ctx, alice, DriverInput{
		Name:      "Alice Worker",
		Kind:      KindWorkerACP,
		Model:     "acp-agent",
		IsDefault: boolPtr(true),
	})
	if err != nil {
		t.Fatal(err)
	}

	fallback := &stubLLM{name: "server-fallback", reply: "from-fallback"}
	workerExec := &stubWorkerExec{reply: "from-worker"}
	router := NewDriverRouter(svc, fallback).WithWorkerExecutor(workerExec)

	aliceCtx := auth.WithUser(ctx, alice)
	bobCtx := auth.WithUser(ctx, bob)

	// 1. Default worker is offline -> falls back cleanly to fallback so Web Chat is never broken.
	resp, err := router.Stream(aliceCtx, llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}, nil)
	if err != nil || resp.Text != "from-fallback" {
		t.Fatalf("offline default worker should fall back: resp=%+v err=%v", resp, err)
	}
	if !router.UsesServer(aliceCtx) {
		t.Error("expected UsesServer=true when offline worker falls back")
	}

	// 2. Explicit offline worker returns ErrWorkerOffline.
	if _, err := router.Stream(WithDriverID(aliceCtx, aliceWorker.ID), llm.Request{}, nil); !errors.Is(err, ErrWorkerOffline) {
		t.Errorf("explicit offline worker = %v, want ErrWorkerOffline", err)
	}

	// 3. Bring worker online -> default route now uses WorkerExecutor!
	_ = store.TouchLastSeen(ctx, aliceWorker.ID, "online", now.Add(-10*time.Second))
	resp, err = router.Stream(aliceCtx, llm.Request{}, nil)
	if err != nil || resp.Text != "from-worker" || workerExec.driver.ID != aliceWorker.ID {
		t.Fatalf("online default worker: resp=%+v err=%v", resp, err)
	}
	id, name, model := router.ResolveDriverInfo(aliceCtx)
	if id != aliceWorker.ID || name != "Alice Worker" || model != "acp-agent" {
		t.Errorf("ResolveDriverInfo = (%q, %q, %q)", id, name, model)
	}
	if router.UsesServer(aliceCtx) {
		t.Error("expected UsesServer=false when worker answers")
	}

	// 4. Explicit "server-default" bypasses user's default driver.
	resp, err = router.Stream(WithDriverID(aliceCtx, ServerDefaultDriverID), llm.Request{}, nil)
	if err != nil || resp.Text != "from-fallback" {
		t.Fatalf("explicit server-default: resp=%+v err=%v", resp, err)
	}

	// 5. Explicit own HTTP driver.
	resp, err = router.Stream(WithDriverID(aliceCtx, aliceHTTP.ID), llm.Request{}, nil)
	if err != nil || resp.Text != "from-alice-http" || router.ModelFor(WithDriverID(aliceCtx, aliceHTTP.ID)) != "alice-model" {
		t.Fatalf("explicit alice HTTP: resp=%+v err=%v", resp, err)
	}

	// 6. Bob can use shared HTTP driver, cannot use Alice's private driver.
	resp, err = router.Stream(WithDriverID(bobCtx, sharedHTTP.ID), llm.Request{}, nil)
	if err != nil || resp.Text != "from-shared-http" {
		t.Fatalf("bob shared HTTP: resp=%+v err=%v", resp, err)
	}
	if _, err := router.Stream(WithDriverID(bobCtx, aliceHTTP.ID), llm.Request{}, nil); !errors.Is(err, ErrDriverNotFound) {
		t.Errorf("bob accessing alice private driver = %v, want ErrDriverNotFound", err)
	}

	// 7. No fallback and no user driver returns llm.ErrNoModel.
	noFallbackRouter := NewDriverRouter(svc, nil)
	if _, err := noFallbackRouter.Stream(bobCtx, llm.Request{}, nil); !errors.Is(err, llm.ErrNoModel) {
		t.Errorf("no fallback, no driver = %v, want llm.ErrNoModel", err)
	}
}

type ownEndpoints map[string]llm.Client

func (o ownEndpoints) Client(_ context.Context, userID string) (llm.Client, bool, error) {
	c, ok := o[userID]
	return c, ok, nil
}

func TestAUsersOwnEndpointIsNotStampedAsTheServers(t *testing.T) {
	svc, err := NewDriverService(newMemoryDriverStore(), testSealKey, DriverServiceConfig{ServerModel: "server-model"})
	if err != nil {
		t.Fatal(err)
	}

	server := &stubLLM{name: "server-model", reply: "from-server"}
	router := NewDriverRouter(svc, endpoints.NewRouter(ownEndpoints{"alice": &stubLLM{name: "alices-model", reply: "from-alices"}}, server))

	for _, c := range []struct {
		user, driver         string
		id, name, model, got string
		server               bool
	}{
		{"alice", "", PersonalEndpointDriverID, "Personal Endpoint", "alices-model", "from-alices", false},
		// Asking for the server's does not take a user off their own endpoint, so
		// the stamp must not say it did.
		{"alice", ServerDefaultDriverID, PersonalEndpointDriverID, "Personal Endpoint", "alices-model", "from-alices", false},
		{"bob", "", ServerDefaultDriverID, "Server Default", "server-model", "from-server", true},
		{"bob", ServerDefaultDriverID, ServerDefaultDriverID, "Server Default", "server-model", "from-server", true},
	} {
		ctx := WithDriverID(auth.WithUser(context.Background(), auth.User{ID: c.user}), c.driver)

		id, name, model := router.ResolveDriverInfo(ctx)
		if id != c.id || name != c.name || model != c.model || router.UsesServer(ctx) != c.server {
			t.Errorf("%s asking for %q: (%q, %q, %q), server %v", c.user, c.driver, id, name, model, router.UsesServer(ctx))
		}

		if resp, err := router.Stream(ctx, llm.Request{}, nil); err != nil || resp.Text != c.got {
			t.Errorf("%s asking for %q was answered %q, %v", c.user, c.driver, resp.Text, err)
		}
	}
}

type failingDefaults struct{ DriverStore }

func (failingDefaults) GetDefault(context.Context, string) (DriverRecord, error) {
	return DriverRecord{}, errors.New("connection reset")
}

func TestAnAnswerAWorkerMayHaveWrittenIsNotStampedAsTheServers(t *testing.T) {
	store, now := newMemoryDriverStore(), time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	svc, err := NewDriverService(store, testSealKey, DriverServiceConfig{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}

	alice := auth.User{ID: "alice"}
	worker, err := svc.CreateDriver(context.Background(), alice, DriverInput{Name: "Alice Worker", Kind: KindWorkerACP, Model: "acp", IsDefault: boolPtr(true)})
	if err != nil {
		t.Fatal(err)
	}

	ctx := auth.WithUser(context.Background(), alice)
	router := NewDriverRouter(svc, &stubLLM{name: "server-model", reply: "from-server"}).WithWorkerExecutor(&stubWorkerExec{reply: "from-worker"})
	stamp := func() string {
		id, name, _ := router.ResolveDriverInfo(ctx)
		return id + "|" + name
	}

	if got := stamp(); got != ServerDefaultDriverID+"|Server Default" {
		t.Errorf("a worker never seen wrote nothing: stamped %q", got)
	}

	_ = store.TouchLastSeen(context.Background(), worker.ID, "online", now)
	if resp, err := router.Stream(ctx, llm.Request{}, nil); err != nil || resp.Text != "from-worker" || stamp() != worker.ID+"|Alice Worker" {
		t.Fatalf("answered %q, %v, stamped %q", resp.Text, err, stamp())
	}

	// It leaves while its answer is being checked.
	now = now.Add(2 * WorkerOnlineWindow)
	if got := stamp(); got != "|" {
		t.Errorf("the worker's answer is stamped %q", got)
	}
	if !router.UsesServer(ctx) || router.ModelFor(ctx) != "server-model" {
		t.Error("the next request goes to the server's model all the same")
	}

	// Nor as written by the endpoint that would answer now.
	router.fallback = endpoints.NewRouter(ownEndpoints{"alice": &stubLLM{name: "alices-model"}}, nil)
	if got := stamp(); got != "|" {
		t.Errorf("the worker's answer is stamped %q", got)
	}
	router.fallback = &stubLLM{name: "server-model"}

	now = now.Add(workerDoubtWindow)
	if got := stamp(); got != ServerDefaultDriverID+"|Server Default" {
		t.Errorf("long after the worker left, stamped %q", got)
	}

	svc.store = failingDefaults{store}
	if got := stamp(); got != "|" || router.UsesServer(ctx) {
		t.Errorf("with no telling whose driver it is, stamped %q", got)
	}
}
