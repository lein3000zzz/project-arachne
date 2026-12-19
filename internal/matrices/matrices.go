// Package matrices builds quote-anchored Source x Column evidence tables over a
// lab's indexed pages. Every populated cell must anchor to a verbatim quote
// verified against the page's text.
package matrices

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"web-crawler/internal/auth"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/vectorstore"

	"go.uber.org/zap"
)

var (
	ErrNotFound    = errors.New("no such evidence matrix")
	ErrInvalid     = errors.New("invalid evidence matrix request")
	ErrUnavailable = errors.New("evidence matrices need a chat model, and there is none")
)

const (
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"

	CellFound     = "found"
	CellNotStated = "not_stated"
)

const (
	maxPages           = 15
	maxColumns         = 6
	maxPromptRunes     = 1000
	maxTitleRunes      = 200
	maxColumnNameRunes = 80
	maxColumnDescRunes = 300
	maxValueRunes      = 400
	maxPageRunes       = 5000
	suggestTokens      = 900
	extractTokens      = 1600
	suggestTitles      = 40
	buildTimeout       = 10 * time.Minute
)

type Column struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type Cell struct {
	Column   string `json:"column"`
	Value    string `json:"value"`
	Quote    string `json:"quote,omitempty"`
	Status   string `json:"status"`
	Conflict bool   `json:"conflict,omitempty"`
}

type Row struct {
	URL       string          `json:"url"`
	Title     string          `json:"title"`
	Host      string          `json:"host"`
	Published *time.Time      `json:"published,omitempty"`
	Cells     map[string]Cell `json:"cells"`
}

type Matrix struct {
	ID        string    `json:"id"`
	LabID     string    `json:"lab_id"`
	OwnerID   string    `json:"owner_id"`
	Title     string    `json:"title"`
	Prompt    string    `json:"prompt"`
	Columns   []Column  `json:"columns"`
	Rows      []Row     `json:"rows"`
	Status    string    `json:"status"`
	Model     string    `json:"model,omitempty"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Store interface {
	Create(ctx context.Context, m Matrix) (Matrix, error)
	Save(ctx context.Context, m Matrix) error
	List(ctx context.Context, ownerID, labID string) ([]Matrix, error)
	Get(ctx context.Context, ownerID, id string) (Matrix, error)
	Delete(ctx context.Context, ownerID, id string) error
	Interrupt(ctx context.Context) (int64, error)
}

type LabReader interface {
	Get(ctx context.Context, ownerID, labID string) (labs.Detail, error)
	Pages(ctx context.Context, ownerID, labID string, limit int) ([]labs.Page, error)
}

type ChunkReader interface {
	Chunks(ctx context.Context, url string) ([]vectorstore.Row, error)
}

type DateReader interface {
	Published(ctx context.Context, urls []string) (map[string]time.Time, error)
}

type Service struct {
	logger *zap.SugaredLogger
	store  Store
	labs   LabReader
	chunks ChunkReader
	chat   llm.Client
	dates  DateReader

	ctx     context.Context
	cancel  context.CancelFunc
	running sync.WaitGroup
}

func NewService(logger *zap.SugaredLogger, store Store, labReader LabReader, chunks ChunkReader, chat llm.Client) *Service {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &Service{
		logger: logger,
		store:  store,
		labs:   labReader,
		chunks: chunks,
		chat:   chat,
		ctx:    ctx,
		cancel: cancel,
	}
}

func (s *Service) ShowsDates(d DateReader) *Service {
	s.dates = d
	return s
}

func (s *Service) Build(ctx context.Context, ownerID, labID, title, prompt string, columns []Column) (Matrix, error) {
	if s.chat == nil {
		return Matrix{}, ErrUnavailable
	}

	prompt, err := clean(prompt, maxPromptRunes, "a prompt")
	if err != nil {
		return Matrix{}, err
	}

	title, err = clean(title, maxTitleRunes, "a title")
	if err != nil {
		return Matrix{}, err
	}

	cols, err := validateColumns(columns)
	if err != nil {
		return Matrix{}, err
	}

	lab, err := s.labs.Get(ctx, ownerID, labID)
	if err != nil {
		return Matrix{}, err
	}

	if title == "" {
		switch {
		case prompt != "":
			title = cut(oneLine(prompt), maxTitleRunes)
		case lab.Name != "":
			title = cut(oneLine(lab.Name), maxTitleRunes)
		default:
			title = "Evidence Matrix"
		}
	} else {
		title = oneLine(title)
	}

	initial := Matrix{
		LabID:   labID,
		OwnerID: ownerID,
		Title:   title,
		Prompt:  prompt,
		Columns: cols,
		Rows:    []Row{},
		Status:  StatusRunning,
		Model:   llm.ModelOf(auth.WithUser(ctx, auth.User{ID: ownerID}), s.chat),
	}

	created, err := s.store.Create(ctx, initial)
	if err != nil {
		return Matrix{}, err
	}

	s.running.Add(1)

	go func() {
		defer s.running.Done()
		s.runBuild(ownerID, created)
	}()

	return created, nil
}

func (s *Service) List(ctx context.Context, ownerID, labID string) ([]Matrix, error) {
	if _, err := s.labs.Get(ctx, ownerID, labID); err != nil {
		return nil, err
	}

	list, err := s.store.List(ctx, ownerID, labID)
	if err != nil {
		return nil, err
	}

	return nonNil(list), nil
}

func (s *Service) Get(ctx context.Context, ownerID, id string) (Matrix, error) {
	return s.store.Get(ctx, ownerID, id)
}

func (s *Service) Delete(ctx context.Context, ownerID, id string) error {
	return s.store.Delete(ctx, ownerID, id)
}

func (s *Service) Recover(ctx context.Context) {
	n, err := s.store.Interrupt(ctx)
	if err != nil {
		s.logger.Warnw("Failed to mark interrupted evidence matrix builds", "error", err)
		return
	}

	if n > 0 {
		s.logger.Infow("Marked evidence matrix builds interrupted by a restart", "count", n)
	}
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.cancel()

	done := make(chan struct{})
	go func() {
		s.running.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func validateColumns(columns []Column) ([]Column, error) {
	if len(columns) == 0 || len(columns) > maxColumns {
		return nil, fmt.Errorf("%w: an evidence matrix needs 1 to %d columns", ErrInvalid, maxColumns)
	}

	seen := map[string]int{}
	out := make([]Column, 0, len(columns))

	for i, c := range columns {
		name, err := clean(c.Name, maxColumnNameRunes, "a column name")
		if err != nil || name == "" {
			return nil, fmt.Errorf("%w: each column needs a name of at most %d characters", ErrInvalid, maxColumnNameRunes)
		}

		desc, err := clean(c.Description, maxColumnDescRunes, "a column description")
		if err != nil {
			return nil, err
		}

		key := uniqueKey(normalizeKey(c.Key, name, i+1), seen)
		out = append(out, Column{
			Key:         key,
			Name:        oneLine(name),
			Description: oneLine(desc),
		})
	}

	return out, nil
}

func normalizeKey(key, name string, index int) string {
	raw := strings.TrimSpace(key)
	if raw == "" {
		raw = strings.TrimSpace(name)
	}

	var b strings.Builder

	prevUnderscore := false

	for _, r := range strings.ToLower(raw) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			prevUnderscore = false
		case b.Len() > 0 && !prevUnderscore:
			b.WriteByte('_')
			prevUnderscore = true
		}
	}

	out := strings.Trim(b.String(), "_")
	if out == "" {
		return fmt.Sprintf("col_%d", index)
	}

	return cut(out, 48)
}

func uniqueKey(base string, seen map[string]int) string {
	n := seen[base]
	seen[base] = n + 1

	if n == 0 {
		return base
	}

	return fmt.Sprintf("%s_%d", base, n+1)
}

func clean(s string, limit int, what string) (string, error) {
	s = strings.TrimSpace(s)

	if utf8.RuneCountInString(s) > limit || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) {
		return "", fmt.Errorf("%w: %s is at most %d characters of text", ErrInvalid, what, limit)
	}

	return s, nil
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func cut(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}

	return string([]rune(s)[:limit])
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}

	return s
}
