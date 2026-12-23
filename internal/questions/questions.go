// Package questions keeps what was asked of each lab and whether the lab could
// answer it from its own pages. The questions it could not are its gaps: each
// one a thing to research, gone once asked again and answered.
package questions

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/knowledge"
	"web-crawler/internal/labs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Why a lab fell short of a question.
const (
	// Neither the lab nor the shared base had anything on it.
	GapNothing = "nothing"
	// The lab held too little, and the shared base filled in.
	GapWidened = "widened"
	// No source looked clearly relevant.
	GapWeak = "weak"
	// The model cited nothing: the sources did not say.
	GapUncited = "uncited"
)

// GapOf is why an answer fell short, "" when it did not; ok is false when the
// answer failed for some other reason and says nothing about the lab.
func GapOf(res answer.Result, err error) (gap string, ok bool) {
	switch {
	case errors.Is(err, answer.ErrNoSources):
		return GapNothing, true
	case err != nil:
		return "", false
	case res.Scope == answer.ScopeWidened:
		return GapWidened, true
	case res.Weak:
		return GapWeak, true
	case len(res.Cited) == 0:
		return GapUncited, true
	}

	return "", true
}

type Question struct {
	Question string    `json:"question"`
	Gap      string    `json:"gap"`
	AskedAt  time.Time `json:"asked_at"`
}

// Most gaps a lab lists, the latest first.
const maxGaps = 50

// Question text past this is cut: a question, not a document.
const maxQuestionRunes = 500

type Store struct {
	pool *pgxpool.Pool
}

var _ knowledge.GapSource = (*Store)(nil)

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Asked records how each lab answered: asked again, a question's last answer
// stands, and a dismissed gap shows again if it is still one.
func (s *Store) Asked(ctx context.Context, labIDs []string, question, gap string) error {
	question = normalize(question)
	if question == "" || len(labIDs) == 0 {
		return nil
	}

	// One lab named twice would make the insert fail for every lab.
	labIDs = slices.Compact(slices.Sorted(slices.Values(labIDs)))

	_, err := s.pool.Exec(ctx, `
		INSERT INTO lab_questions (lab_id, question, gap)
		SELECT unnest($1::uuid[]), $2, $3
		ON CONFLICT (lab_id, question) DO UPDATE SET gap = EXCLUDED.gap, asked_at = now(), dismissed = false`,
		labIDs, question, gap)

	return err
}

// Gaps is the questions the lab could not answer, its owner's alone.
func (s *Store) Gaps(ctx context.Context, ownerID, labID string) ([]Question, error) {
	if err := s.owned(ctx, ownerID, labID); err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT question, gap, asked_at FROM lab_questions
		WHERE lab_id = $1 AND gap <> '' AND NOT dismissed
		ORDER BY asked_at DESC LIMIT $2`, labID, maxGaps)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, pgx.RowToStructByPos[Question])
}

// Most gaps read across a user's labs, the latest first.
const maxOwnerGaps = 1000

// OwnerGaps is the gaps of every lab the owner has, dismissed ones included.
func (s *Store) OwnerGaps(ctx context.Context, ownerID string) ([]knowledge.LabGap, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT q.lab_id::text, q.question, q.gap, q.asked_at, q.dismissed
		FROM lab_questions q
		JOIN labs l ON l.id = q.lab_id
		WHERE l.owner_id = $1 AND q.gap <> ''
		ORDER BY q.asked_at DESC LIMIT $2`, ownerID, maxOwnerGaps)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, pgx.RowToStructByPos[knowledge.LabGap])
}

// Dismiss hides a gap the owner does not mean to fill.
func (s *Store) Dismiss(ctx context.Context, ownerID, labID, question string) error {
	return s.setDismissed(ctx, ownerID, labID, question, true)
}

// Restore shows a dismissed gap again.
func (s *Store) Restore(ctx context.Context, ownerID, labID, question string) error {
	return s.setDismissed(ctx, ownerID, labID, question, false)
}

func (s *Store) setDismissed(ctx context.Context, ownerID, labID, question string, dismissed bool) error {
	if err := s.owned(ctx, ownerID, labID); err != nil {
		return err
	}

	_, err := s.pool.Exec(ctx, `UPDATE lab_questions SET dismissed = $3 WHERE lab_id = $1 AND question = $2`, labID, normalize(question), dismissed)

	return err
}

func (s *Store) owned(ctx context.Context, ownerID, labID string) error {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM labs WHERE id = $1 AND owner_id = $2)`, labID, ownerID).Scan(&exists); err != nil {
		return err
	}

	if !exists {
		return labs.ErrNotFound
	}

	return nil
}

func normalize(question string) string {
	q := strings.Join(strings.Fields(question), " ")
	if r := []rune(q); len(r) > maxQuestionRunes {
		// Trimmed again: a cut at a space would make a key the next
		// normalising, of the key sent back to dismiss it, no longer matches.
		q = strings.TrimSpace(string(r[:maxQuestionRunes]))
	}

	return q
}
