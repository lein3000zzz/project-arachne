package harness

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"web-crawler/internal/auth"
	"web-crawler/internal/llm"
)

type DriverKind string

const (
	KindHTTPOpenAI    DriverKind = "http_openai"
	KindHTTPAnthropic DriverKind = "http_anthropic"
	KindHTTPXAI       DriverKind = "http_xai"
	KindHTTPOllama    DriverKind = "http_ollama"
	KindWorkerACP     DriverKind = "worker_acp"
	KindWorkerCLI     DriverKind = "worker_cli"
	KindWorkerExec    DriverKind = "worker_exec"
	KindExternalMCP   DriverKind = "external_mcp"
)

const (
	DefaultXAIBaseURL       = "https://api.x.ai/v1"
	DefaultXAIModel         = "grok-3-mini"
	DefaultAnthropicBaseURL = "https://api.anthropic.com"

	ServerDefaultDriverID = "server-default"
	// A model the user set up outside the driver registry: no driver of theirs,
	// and not the server's either.
	PersonalEndpointDriverID = "personal-endpoint"
	WorkerOnlineWindow       = 90 * time.Second
	// Longer than an answer and its checks take: a worker seen since may have
	// written the one being stamped before it went.
	workerDoubtWindow = 15 * time.Minute

	driverCacheTTL       = 5 * time.Minute
	defaultTestTimeout   = 30 * time.Second
	maxDriverNameRunes   = 120
	maxDriverURLRunes    = 500
	maxDriverModelRunes  = 200
	maxDriverConcurrency = 32
)

var (
	ErrDriverNotFound  = errors.New("agent driver not found")
	ErrDriverInvalid   = errors.New("invalid agent driver")
	ErrDriverForbidden = errors.New("not allowed to modify this agent driver")
	ErrSealUnavailable = errors.New("API keys cannot be stored: ENDPOINT_KEY is not configured")
	ErrKeyUnopenable   = errors.New("a saved driver key could not be opened: ENDPOINT_KEY changed since it was saved")
	ErrDriverTest      = errors.New("the agent driver did not answer")
	ErrWorkerOffline   = errors.New("the worker driver is offline")
)

var allDriverKinds = []DriverKind{
	KindHTTPOpenAI,
	KindHTTPAnthropic,
	KindHTTPXAI,
	KindHTTPOllama,
	KindWorkerACP,
	KindWorkerCLI,
	KindWorkerExec,
	KindExternalMCP,
}

func (k DriverKind) Valid() bool {
	return slices.Contains(allDriverKinds, k)
}

func (k DriverKind) IsHTTP() bool {
	switch k {
	case KindHTTPOpenAI, KindHTTPAnthropic, KindHTTPXAI, KindHTTPOllama:
		return true
	default:
		return false
	}
}

func (k DriverKind) IsWorker() bool {
	switch k {
	case KindWorkerACP, KindWorkerCLI, KindWorkerExec:
		return true
	default:
		return false
	}
}

func (k DriverKind) DefaultProvider() string {
	switch k {
	case KindHTTPAnthropic:
		return llm.ProviderAnthropic
	case KindHTTPOpenAI, KindHTTPXAI, KindHTTPOllama:
		return llm.ProviderOpenAICompatible
	case KindWorkerACP:
		return "acp"
	case KindWorkerCLI:
		return "cli"
	case KindWorkerExec:
		return "exec"
	case KindExternalMCP:
		return "mcp"
	default:
		return ""
	}
}

// Driver is the JSON-safe view of a registered agent driver. Sealed keys are
// never included in this struct.
type Driver struct {
	ID             string         `json:"id"`
	OwnerID        string         `json:"owner_id,omitempty"`
	Name           string         `json:"name"`
	Kind           DriverKind     `json:"kind"`
	Provider       string         `json:"provider,omitempty"`
	BaseURL        string         `json:"base_url,omitempty"`
	Model          string         `json:"model,omitempty"`
	KeySet         bool           `json:"key_set"`
	KeyHint        string         `json:"key_hint,omitempty"`
	Shared         bool           `json:"shared"`
	IsDefault      bool           `json:"is_default"`
	MaxConcurrency int            `json:"max_concurrency"`
	Status         string         `json:"status"`
	Online         bool           `json:"online"`
	Synthetic      bool           `json:"synthetic,omitempty"`
	LastSeenAt     *time.Time     `json:"last_seen_at,omitempty"`
	Capabilities   map[string]any `json:"capabilities,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	CreatedAt      time.Time      `json:"created_at,omitempty"`
	UpdatedAt      time.Time      `json:"updated_at,omitempty"`
}

// DriverInput is what callers submit to create or update a driver. A nil APIKey
// preserves an existing key on update; an empty string removes it.
type DriverInput struct {
	Name           string         `json:"name"`
	Kind           DriverKind     `json:"kind"`
	Provider       string         `json:"provider,omitempty"`
	BaseURL        string         `json:"base_url,omitempty"`
	Model          string         `json:"model,omitempty"`
	APIKey         *string        `json:"api_key,omitempty"`
	Shared         *bool          `json:"shared,omitempty"`
	IsDefault      *bool          `json:"is_default,omitempty"`
	MaxConcurrency int            `json:"max_concurrency,omitempty"`
	Capabilities   map[string]any `json:"capabilities,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

type DriverTestResult struct {
	DriverID string     `json:"driver_id"`
	Kind     DriverKind `json:"kind"`
	Model    string     `json:"model,omitempty"`
	Online   bool       `json:"online"`
	Reply    string     `json:"reply,omitempty"`
	Seconds  float64    `json:"seconds"`
	Message  string     `json:"message,omitempty"`
}

// DriverRecord pairs a Driver with its sealed API key in storage.
type DriverRecord struct {
	Driver    Driver
	SealedKey []byte
}

type DriverStore interface {
	List(ctx context.Context, userID string) ([]DriverRecord, error)
	Get(ctx context.Context, id string) (DriverRecord, error)
	GetDefault(ctx context.Context, userID string) (DriverRecord, error)
	Create(ctx context.Context, d Driver, sealedKey []byte) (DriverRecord, error)
	Update(ctx context.Context, d Driver, sealedKey []byte) (DriverRecord, error)
	Delete(ctx context.Context, id string) error
	SetDefault(ctx context.Context, ownerID, driverID string) error
	TouchLastSeen(ctx context.Context, id, status string, at time.Time) error
}

type DriverServiceConfig struct {
	AllowPrivate   bool
	AllowedHosts   []string
	TestTimeout    time.Duration
	MaxRetries     int
	ServerProvider string
	ServerModel    string
	Now            func() time.Time
	LookupIP       func(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type DriverService struct {
	store     DriverStore
	seal      *keySealer
	cfg       DriverServiceConfig
	transport http.RoundTripper
	now       func() time.Time
	lookupIP  func(ctx context.Context, network, host string) ([]netip.Addr, error)

	mu      sync.Mutex
	clients map[string]cachedDriverClient
}

type cachedDriverClient struct {
	client llm.Client
	at     time.Time
}

func NewDriverService(store DriverStore, sealKey []byte, cfg DriverServiceConfig) (*DriverService, error) {
	if store == nil {
		return nil, fmt.Errorf("%w: driver store is required", ErrDriverInvalid)
	}

	seal, err := newKeySealer(sealKey)
	if err != nil {
		return nil, err
	}

	allowed := make([]string, len(cfg.AllowedHosts))
	for i, h := range cfg.AllowedHosts {
		allowed[i] = strings.ToLower(strings.TrimSpace(h))
	}
	cfg.AllowedHosts = allowed

	if cfg.TestTimeout <= 0 {
		cfg.TestTimeout = defaultTestTimeout
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	lookupFn := cfg.LookupIP
	if lookupFn == nil {
		lookupFn = net.DefaultResolver.LookupNetIP
	}

	return &DriverService{
		store:     store,
		seal:      seal,
		cfg:       cfg,
		transport: guardedTransport(cfg.AllowPrivate, cfg.AllowedHosts),
		now:       nowFn,
		lookupIP:  lookupFn,
		clients:   make(map[string]cachedDriverClient),
	}, nil
}

// ListDrivers returns all drivers owned by userID plus shared drivers, and a
// synthetic "server-default" entry when the server runs a default chat model.
func (s *DriverService) ListDrivers(ctx context.Context, userID string) ([]Driver, error) {
	records, err := s.store.List(ctx, userID)
	if err != nil {
		return nil, err
	}

	out := make([]Driver, 0, len(records)+1)
	hasDefault := false

	for _, rec := range records {
		d := s.decorate(rec.Driver)
		if d.IsDefault && (d.OwnerID == userID || d.Shared) {
			hasDefault = true
		}
		out = append(out, d)
	}

	if strings.TrimSpace(s.cfg.ServerModel) != "" {
		kind := KindHTTPOpenAI
		if s.cfg.ServerProvider == llm.ProviderAnthropic {
			kind = KindHTTPAnthropic
		}

		out = append(out, Driver{
			ID:             ServerDefaultDriverID,
			Name:           "Server Default",
			Kind:           kind,
			Provider:       s.cfg.ServerProvider,
			Model:          s.cfg.ServerModel,
			Shared:         true,
			IsDefault:      !hasDefault,
			MaxConcurrency: 1,
			Status:         "online",
			Online:         true,
			Synthetic:      true,
		})
	}

	return out, nil
}

func (s *DriverService) GetDriver(ctx context.Context, user auth.User, driverID string) (Driver, error) {
	rec, err := s.store.Get(ctx, driverID)
	if err != nil {
		return Driver{}, err
	}

	if !canViewDriver(user, rec.Driver) {
		return Driver{}, ErrDriverNotFound
	}

	return s.decorate(rec.Driver), nil
}

func (s *DriverService) CreateDriver(ctx context.Context, user auth.User, in DriverInput) (Driver, error) {
	shared := false
	if in.Shared != nil {
		if *in.Shared && !user.Admin {
			return Driver{}, fmt.Errorf("%w: only admins may create shared drivers", ErrDriverForbidden)
		}
		shared = *in.Shared
	}

	d, err := s.normalizeAndValidate(ctx, Driver{
		OwnerID:        user.ID,
		Name:           in.Name,
		Kind:           in.Kind,
		Provider:       in.Provider,
		BaseURL:        in.BaseURL,
		Model:          in.Model,
		Shared:         shared,
		IsDefault:      in.IsDefault != nil && *in.IsDefault,
		MaxConcurrency: in.MaxConcurrency,
		Status:         "configured",
		Capabilities:   cloneMap(in.Capabilities),
		Metadata:       cloneMap(in.Metadata),
	})
	if err != nil {
		return Driver{}, err
	}

	var sealed []byte
	if in.APIKey != nil {
		if rawKey := strings.TrimSpace(*in.APIKey); rawKey != "" {
			sealed, err = s.seal.seal(rawKey, user.ID)
			if err != nil {
				return Driver{}, err
			}
			d.KeySet = true
			d.KeyHint = keyHint(rawKey)
		}
	}

	if d.Kind == KindHTTPAnthropic && !d.KeySet {
		return Driver{}, fmt.Errorf("%w: the Anthropic API needs an API key", ErrDriverInvalid)
	}

	rec, err := s.store.Create(ctx, d, sealed)
	if err != nil {
		return Driver{}, err
	}

	if d.IsDefault {
		if err := s.store.SetDefault(ctx, rec.Driver.OwnerID, rec.Driver.ID); err != nil {
			return Driver{}, err
		}
		rec.Driver.IsDefault = true
	}

	return s.decorate(rec.Driver), nil
}

func (s *DriverService) UpdateDriver(ctx context.Context, user auth.User, driverID string, in DriverInput) (Driver, error) {
	existing, err := s.store.Get(ctx, driverID)
	if err != nil {
		return Driver{}, err
	}

	if !canManageDriver(user, existing.Driver) {
		return Driver{}, ErrDriverForbidden
	}

	shared := existing.Driver.Shared
	if in.Shared != nil {
		if *in.Shared != existing.Driver.Shared && !user.Admin {
			return Driver{}, fmt.Errorf("%w: only admins may change shared visibility", ErrDriverForbidden)
		}
		shared = *in.Shared
	}

	next := existing.Driver
	next.Shared = shared

	if strings.TrimSpace(in.Name) != "" {
		next.Name = in.Name
	}

	kindChanged := in.Kind != "" && in.Kind != existing.Driver.Kind
	if in.Kind != "" {
		next.Kind = in.Kind
	}

	if in.Provider != "" || kindChanged {
		next.Provider = in.Provider
	}
	if in.BaseURL != "" || kindChanged {
		next.BaseURL = in.BaseURL
	}
	if in.Model != "" || kindChanged {
		next.Model = in.Model
	}
	if in.MaxConcurrency != 0 {
		next.MaxConcurrency = in.MaxConcurrency
	}
	if in.IsDefault != nil {
		next.IsDefault = *in.IsDefault
	}
	if in.Capabilities != nil {
		next.Capabilities = cloneMap(in.Capabilities)
	}
	if in.Metadata != nil {
		next.Metadata = cloneMap(in.Metadata)
	}

	d, err := s.normalizeAndValidate(ctx, next)
	if err != nil {
		return Driver{}, err
	}

	sealed := existing.SealedKey
	d.KeySet = len(sealed) > 0
	d.KeyHint = existing.Driver.KeyHint

	if in.APIKey != nil {
		rawKey := strings.TrimSpace(*in.APIKey)
		if rawKey == "" {
			sealed = nil
			d.KeySet = false
			d.KeyHint = ""
		} else {
			sealed, err = s.seal.seal(rawKey, existing.Driver.OwnerID)
			if err != nil {
				return Driver{}, err
			}
			d.KeySet = true
			d.KeyHint = keyHint(rawKey)
		}
	}

	if d.Kind == KindHTTPAnthropic && !d.KeySet {
		return Driver{}, fmt.Errorf("%w: the Anthropic API needs an API key", ErrDriverInvalid)
	}

	rec, err := s.store.Update(ctx, d, sealed)
	if err != nil {
		return Driver{}, err
	}

	if in.IsDefault != nil && *in.IsDefault {
		if err := s.store.SetDefault(ctx, rec.Driver.OwnerID, rec.Driver.ID); err != nil {
			return Driver{}, err
		}
		rec.Driver.IsDefault = true
	}

	s.forget(driverID)

	return s.decorate(rec.Driver), nil
}

func (s *DriverService) DeleteDriver(ctx context.Context, user auth.User, driverID string) error {
	existing, err := s.store.Get(ctx, driverID)
	if err != nil {
		return err
	}

	if !canManageDriver(user, existing.Driver) {
		return ErrDriverForbidden
	}

	if err := s.store.Delete(ctx, driverID); err != nil {
		return err
	}

	s.forget(driverID)

	return nil
}

func (s *DriverService) SetDefaultDriver(ctx context.Context, user auth.User, driverID string) (Driver, error) {
	existing, err := s.store.Get(ctx, driverID)
	if err != nil {
		return Driver{}, err
	}

	if !canManageDriver(user, existing.Driver) {
		return Driver{}, ErrDriverForbidden
	}

	if err := s.store.SetDefault(ctx, existing.Driver.OwnerID, driverID); err != nil {
		return Driver{}, err
	}

	updated, err := s.store.Get(ctx, driverID)
	if err != nil {
		return Driver{}, err
	}

	return s.decorate(updated.Driver), nil
}

func (s *DriverService) TestDriver(ctx context.Context, user auth.User, driverID string) (DriverTestResult, error) {
	rec, err := s.store.Get(ctx, driverID)
	if err != nil {
		return DriverTestResult{}, err
	}

	if !canManageDriver(user, rec.Driver) {
		return DriverTestResult{}, ErrDriverForbidden
	}

	d := s.decorate(rec.Driver)
	if !d.Kind.IsHTTP() {
		msg := "worker is connected"
		if !d.Online {
			msg = "worker is offline (no heartbeat within 90s)"
		}
		return DriverTestResult{
			DriverID: d.ID,
			Kind:     d.Kind,
			Model:    d.Model,
			Online:   d.Online,
			Message:  msg,
		}, nil
	}

	client, err := s.buildHTTPClient(rec, 0)
	if err != nil {
		return DriverTestResult{}, err
	}

	testCtx, cancel := context.WithTimeout(ctx, s.cfg.TestTimeout)
	defer cancel()

	started := time.Now()
	resp, err := client.Stream(testCtx, llm.Request{
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: "Reply with the word OK and nothing else."}},
		MaxTokens:   16,
		Temperature: new(float64),
	}, nil)
	if err != nil {
		return DriverTestResult{}, fmt.Errorf("%w: %w", ErrDriverTest, err)
	}

	return DriverTestResult{
		DriverID: d.ID,
		Kind:     d.Kind,
		Model:    d.Model,
		Online:   true,
		Reply:    strings.TrimSpace(resp.Text),
		Seconds:  time.Since(started).Seconds(),
	}, nil
}

func (s *DriverService) resolveForUser(ctx context.Context, userID, driverID string) (DriverRecord, error) {
	rec, err := s.store.Get(ctx, driverID)
	if err != nil {
		return DriverRecord{}, err
	}

	if rec.Driver.OwnerID != userID && !rec.Driver.Shared {
		return DriverRecord{}, ErrDriverNotFound
	}

	rec.Driver = s.decorate(rec.Driver)

	return rec, nil
}

func (s *DriverService) resolveDefaultForUser(ctx context.Context, userID string) (DriverRecord, bool, error) {
	rec, err := s.store.GetDefault(ctx, userID)
	if errors.Is(err, ErrDriverNotFound) {
		return DriverRecord{}, false, nil
	}
	if err != nil {
		return DriverRecord{}, false, err
	}

	rec.Driver = s.decorate(rec.Driver)

	return rec, true, nil
}

func (s *DriverService) httpClientForRecord(rec DriverRecord) (llm.Client, error) {
	s.mu.Lock()
	c, ok := s.clients[rec.Driver.ID]
	s.mu.Unlock()

	if ok && time.Since(c.at) < driverCacheTTL && c.client != nil {
		return c.client, nil
	}

	client, err := s.buildHTTPClient(rec, s.cfg.MaxRetries)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	s.clients[rec.Driver.ID] = cachedDriverClient{client: client, at: time.Now()}
	s.mu.Unlock()

	return client, nil
}

func (s *DriverService) buildHTTPClient(rec DriverRecord, retries int) (llm.Client, error) {
	key := ""
	if len(rec.SealedKey) > 0 {
		var err error
		key, err = s.seal.open(rec.SealedKey, rec.Driver.OwnerID)
		if err != nil {
			return nil, err
		}
	}

	provider := rec.Driver.Provider
	if provider == "" {
		provider = rec.Driver.Kind.DefaultProvider()
	}

	baseURL := llmBaseURL(rec.Driver.Kind, rec.Driver.BaseURL)

	client, err := llm.New(llm.Config{
		Provider:   provider,
		BaseURL:    baseURL,
		APIKey:     key,
		Model:      rec.Driver.Model,
		MaxRetries: retries,
		Transport:  s.transport,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDriverInvalid, err)
	}

	return client, nil
}

func (s *DriverService) forget(driverID string) {
	s.mu.Lock()
	delete(s.clients, driverID)
	s.mu.Unlock()
}

func (s *DriverService) decorate(d Driver) Driver {
	now := s.now()
	switch {
	case d.Kind.IsHTTP():
		d.Online = true
	case d.Kind.IsWorker(), d.Kind == KindExternalMCP:
		d.Online = d.LastSeenAt != nil && now.Sub(*d.LastSeenAt) <= WorkerOnlineWindow && now.Sub(*d.LastSeenAt) >= -5*time.Second
	}
	if d.Capabilities == nil {
		d.Capabilities = map[string]any{}
	}
	if d.Metadata == nil {
		d.Metadata = map[string]any{}
	}
	return d
}

func (s *DriverService) normalizeAndValidate(ctx context.Context, d Driver) (Driver, error) {
	d.Name = strings.TrimSpace(d.Name)
	d.Provider = strings.TrimSpace(d.Provider)
	d.BaseURL = strings.TrimRight(strings.TrimSpace(d.BaseURL), "/")
	d.Model = strings.TrimSpace(d.Model)

	if d.Name == "" || utf8.RuneCountInString(d.Name) > maxDriverNameRunes || strings.ContainsFunc(d.Name, unicode.IsControl) {
		return Driver{}, fmt.Errorf("%w: name must be 1-%d characters", ErrDriverInvalid, maxDriverNameRunes)
	}

	if !d.Kind.Valid() {
		return Driver{}, fmt.Errorf("%w: unknown driver kind %q", ErrDriverInvalid, d.Kind)
	}

	if d.MaxConcurrency <= 0 {
		d.MaxConcurrency = 1
	}
	if d.MaxConcurrency > maxDriverConcurrency {
		return Driver{}, fmt.Errorf("%w: max_concurrency must be at most %d", ErrDriverInvalid, maxDriverConcurrency)
	}

	// Apply built-in defaults before validation.
	switch d.Kind {
	case KindHTTPXAI:
		if d.BaseURL == "" {
			d.BaseURL = DefaultXAIBaseURL
		}
		if d.Model == "" {
			d.Model = DefaultXAIModel
		}
		d.Provider = llm.ProviderOpenAICompatible
	case KindHTTPAnthropic:
		if d.BaseURL == "" {
			d.BaseURL = DefaultAnthropicBaseURL
		}
		d.Provider = llm.ProviderAnthropic
	case KindHTTPOllama:
		d.Provider = llm.ProviderOpenAICompatible
	case KindHTTPOpenAI:
		if d.Provider != llm.ProviderOpenAI {
			d.Provider = llm.ProviderOpenAICompatible
		}
	default:
		if d.Provider == "" {
			d.Provider = d.Kind.DefaultProvider()
		}
	}

	if d.Model != "" && (utf8.RuneCountInString(d.Model) > maxDriverModelRunes || strings.ContainsFunc(d.Model, unicode.IsControl)) {
		return Driver{}, fmt.Errorf("%w: model must be at most %d characters", ErrDriverInvalid, maxDriverModelRunes)
	}

	if d.Kind.IsHTTP() {
		if d.Model == "" {
			return Driver{}, fmt.Errorf("%w: model is required for %s", ErrDriverInvalid, d.Kind)
		}

		if err := s.validateHTTPURL(ctx, d.BaseURL); err != nil {
			return Driver{}, err
		}
	} else if d.BaseURL != "" && utf8.RuneCountInString(d.BaseURL) > maxDriverURLRunes {
		return Driver{}, fmt.Errorf("%w: base_url must be at most %d characters", ErrDriverInvalid, maxDriverURLRunes)
	}

	if d.Status == "" {
		d.Status = "configured"
	}
	if d.Capabilities == nil {
		d.Capabilities = map[string]any{}
	}
	if d.Metadata == nil {
		d.Metadata = map[string]any{}
	}

	return d, nil
}

func (s *DriverService) validateHTTPURL(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || rawURL == "" || utf8.RuneCountInString(rawURL) > maxDriverURLRunes ||
		u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: base_url must be a valid URL such as https://api.openai.com/v1", ErrDriverInvalid)
	}

	host := strings.ToLower(u.Hostname())
	allowed := s.cfg.AllowPrivate || slices.Contains(s.cfg.AllowedHosts, host)

	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && allowed:
	default:
		return fmt.Errorf("%w: use https for external endpoints", ErrDriverInvalid)
	}

	if !allowed {
		addrs, err := s.lookupIP(ctx, "ip", host)
		if err != nil || len(addrs) == 0 {
			return fmt.Errorf("%w: %s could not be resolved", ErrDriverInvalid, host)
		}

		for _, a := range addrs {
			if !isPublicAddr(a) {
				return fmt.Errorf("%w: %s is inside the server's network", ErrDriverInvalid, host)
			}
		}
	}

	return nil
}

// llmBaseURL appends /v1 for Anthropic endpoints configured at the bare origin
// (e.g. https://api.anthropic.com) because internal/llm appends /messages directly.
func llmBaseURL(kind DriverKind, raw string) string {
	trimmed := strings.TrimRight(raw, "/")
	if kind != KindHTTPAnthropic {
		return trimmed
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}

	if u.Path == "" || u.Path == "/" {
		return trimmed + "/v1"
	}

	return trimmed
}

func canViewDriver(user auth.User, d Driver) bool {
	return d.OwnerID == user.ID || d.Shared
}

func canManageDriver(user auth.User, d Driver) bool {
	if d.OwnerID == user.ID {
		return true
	}
	return user.Admin && d.Shared
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	maps.Copy(out, in)
	return out
}

// Context helpers for per-request driver selection.
type driverIDContextKey struct{}

func WithDriverID(ctx context.Context, driverID string) context.Context {
	return context.WithValue(ctx, driverIDContextKey{}, strings.TrimSpace(driverID))
}

func DriverIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(driverIDContextKey{}).(string)
	return id
}

// WorkerExecutor dispatches chat turns to connected worker drivers (Phase 3).
type WorkerExecutor interface {
	ExecuteChat(ctx context.Context, ownerID string, driver Driver, req llm.Request, onDelta func(string) error) (llm.Response, error)
}

// DriverRouter implements llm.Client and llm.ContextModel, routing chat turns
// across explicit user-selected drivers, user default drivers, and a fallback
// llm.Client (such as endpoints.Router -> server chat).
type DriverRouter struct {
	service  *DriverService
	fallback llm.Client
	worker   WorkerExecutor
}

var (
	_ llm.Client       = (*DriverRouter)(nil)
	_ llm.ContextModel = (*DriverRouter)(nil)
)

func NewDriverRouter(service *DriverService, fallback llm.Client) *DriverRouter {
	return &DriverRouter{service: service, fallback: fallback}
}

func (r *DriverRouter) WithWorkerExecutor(exec WorkerExecutor) *DriverRouter {
	r.worker = exec
	return r
}

func (r *DriverRouter) Stream(ctx context.Context, req llm.Request, onDelta func(string) error) (llm.Response, error) {
	explicit := DriverIDFrom(ctx)
	user, hasUser := auth.UserFrom(ctx)

	// 1. Explicit driver selection.
	if explicit != "" && explicit != "default" && explicit != ServerDefaultDriverID {
		if !hasUser || r.service == nil {
			return llm.Response{}, ErrDriverNotFound
		}

		rec, err := r.service.resolveForUser(ctx, user.ID, explicit)
		if err != nil {
			return llm.Response{}, err
		}

		return r.executeRecord(ctx, user.ID, rec, req, onDelta)
	}

	// 2. User default driver (unless caller explicitly requested server-default).
	if explicit != ServerDefaultDriverID && hasUser && r.service != nil {
		rec, found, err := r.service.resolveDefaultForUser(ctx, user.ID)
		if err != nil {
			return llm.Response{}, err
		}

		if found {
			switch {
			case rec.Driver.Kind.IsHTTP():
				return r.executeRecord(ctx, user.ID, rec, req, onDelta)
			case rec.Driver.Kind.IsWorker():
				if r.worker != nil && rec.Driver.Online {
					return r.worker.ExecuteChat(ctx, user.ID, rec.Driver, req, onDelta)
				}
				// Offline default worker falls back cleanly so Web Chat stays usable.
			}
		}
	}

	// 3. Fallback (endpoints.Router -> legacy user endpoint -> server model).
	if r.fallback == nil {
		return llm.Response{}, llm.ErrNoModel
	}

	return r.fallback.Stream(ctx, req, onDelta)
}

func (r *DriverRouter) executeRecord(ctx context.Context, ownerID string, rec DriverRecord, req llm.Request, onDelta func(string) error) (llm.Response, error) {
	switch {
	case rec.Driver.Kind.IsHTTP():
		client, err := r.service.httpClientForRecord(rec)
		if err != nil {
			return llm.Response{}, err
		}
		return client.Stream(ctx, req, onDelta)
	case rec.Driver.Kind.IsWorker():
		if r.worker == nil || !rec.Driver.Online {
			return llm.Response{}, ErrWorkerOffline
		}
		return r.worker.ExecuteChat(ctx, ownerID, rec.Driver, req, onDelta)
	default:
		return llm.Response{}, fmt.Errorf("%w: driver kind %s does not accept direct chat turns", ErrDriverInvalid, rec.Driver.Kind)
	}
}

func (r *DriverRouter) Model() string {
	if r.fallback == nil {
		return ""
	}
	return r.fallback.Model()
}

func (r *DriverRouter) ModelFor(ctx context.Context) string {
	_, _, model, _ := r.route(ctx)
	return model
}

// ResolveDriverInfo reports which driver and model answer a request for ctx,
// for turns to stamp their provenance once they are written. It names none when
// the user's own worker may have answered and left since.
func (r *DriverRouter) ResolveDriverInfo(ctx context.Context) (driverID, driverName, model string) {
	driverID, driverName, model, doubtful := r.route(ctx)
	if doubtful {
		return "", "", model
	}

	return driverID, driverName, model
}

// route is where a request for ctx goes now. It is doubtful whether one just
// answered went there too when the user's default worker was online until lately.
func (r *DriverRouter) route(ctx context.Context) (driverID, driverName, model string, doubtful bool) {
	explicit := DriverIDFrom(ctx)
	user, hasUser := auth.UserFrom(ctx)

	if explicit != "" && explicit != "default" && explicit != ServerDefaultDriverID {
		if hasUser && r.service != nil {
			if rec, err := r.service.resolveForUser(ctx, user.ID, explicit); err == nil {
				return rec.Driver.ID, rec.Driver.Name, rec.Driver.Model, false
			}
		}
		return "", "", "", false
	}

	if explicit != ServerDefaultDriverID && hasUser && r.service != nil {
		rec, found, err := r.service.resolveDefaultForUser(ctx, user.ID)
		if err != nil {
			return "", "", "", false
		}
		if found {
			if rec.Driver.Kind.IsHTTP() || (rec.Driver.Kind.IsWorker() && r.worker != nil && rec.Driver.Online) {
				return rec.Driver.ID, rec.Driver.Name, rec.Driver.Model, false
			}
			doubtful = rec.Driver.Kind.IsWorker() && rec.Driver.LastSeenAt != nil && r.service.now().Sub(*rec.Driver.LastSeenAt) < workerDoubtWindow
		}
	}

	if r.fallback == nil {
		return "", "", "", false
	}

	model = llm.ModelOf(ctx, r.fallback)

	// What the server's model wrote is trusted as its own, so nothing else may
	// go by its name.
	if !r.fallbackUsesServer(ctx) {
		return PersonalEndpointDriverID, "Personal Endpoint", model, doubtful
	}

	return ServerDefaultDriverID, "Server Default", model, doubtful
}

func (r *DriverRouter) fallbackUsesServer(ctx context.Context) bool {
	u, ok := r.fallback.(interface{ UsesServer(context.Context) bool })
	return !ok || u.UsesServer(ctx)
}

// UsesServer reports whether ctx routes to the server's own chat model.
func (r *DriverRouter) UsesServer(ctx context.Context) bool {
	driverID, _, _, _ := r.route(ctx)
	return driverID == ServerDefaultDriverID
}
