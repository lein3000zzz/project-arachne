package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"web-crawler/internal/copies"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	invalidTextRepresentation = "22P02"
	maxDiagnosticsFacts       = 10000
	diagnosticsTimeout        = 20 * time.Second
)

// Store loads a lab's persisted snapshot for diagnostics computation.
type Store interface {
	LabSnapshot(ctx context.Context, ownerID, labID string) (LabSnapshot, error)
}

// Service computes corpus health, source fragility, and claim provenance for a lab.
type Service struct {
	store Store
}

func NewService(store Store) *Service {
	return &Service{store: store}
}

func (s *Service) Health(ctx context.Context, ownerID, labID string) (HealthReport, error) {
	ctx, cancel := context.WithTimeout(ctx, diagnosticsTimeout)
	defer cancel()

	snap, err := s.store.LabSnapshot(ctx, ownerID, labID)
	if err != nil {
		return HealthReport{}, err
	}

	analyzed := analyzeLab(snap)
	return HealthReport{
		Health:    computeHealthFrom(analyzed),
		Fragility: computeFragilityFrom(analyzed),
	}, nil
}

func (s *Service) Provenance(ctx context.Context, ownerID, labID string, q ProvenanceQuery) (ProvenanceChain, error) {
	if strings.TrimSpace(q.FactID) == "" && strings.TrimSpace(q.URL) == "" {
		return ProvenanceChain{}, fmt.Errorf("%w: fact_id or url is required", ErrInvalid)
	}

	ctx, cancel := context.WithTimeout(ctx, diagnosticsTimeout)
	defer cancel()

	snap, err := s.store.LabSnapshot(ctx, ownerID, labID)
	if err != nil {
		return ProvenanceChain{}, err
	}

	return buildProvenanceFrom(analyzeLab(snap), q)
}

// PostgresStore reads lab pages, facts, links, hypotheses, and artifacts from Postgres.
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (s *PostgresStore) LabSnapshot(ctx context.Context, ownerID, labID string) (LabSnapshot, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM labs WHERE id = $1 AND owner_id = $2)`, labID, ownerID).Scan(&exists)
	if isInvalidUUID(err) || (err == nil && !exists) {
		return LabSnapshot{}, labs.ErrNotFound
	}
	if err != nil {
		return LabSnapshot{}, err
	}

	snap := LabSnapshot{}

	if snap.Pages, err = s.loadPages(ctx, labID); err != nil {
		return LabSnapshot{}, err
	}

	if len(snap.Pages) > 0 {
		urls := make([]string, len(snap.Pages))
		for i, p := range snap.Pages {
			urls[i] = p.URL
		}

		if snap.Facts, err = s.loadFacts(ctx, ownerID, urls); err != nil {
			return LabSnapshot{}, err
		}

		var liveIDs []string
		for _, f := range snap.Facts {
			if !f.Stale {
				liveIDs = append(liveIDs, f.ID)
			}
		}

		if len(liveIDs) > 0 {
			if snap.FactLinks, err = s.loadFactLinks(ctx, liveIDs); err != nil {
				return LabSnapshot{}, err
			}
		}
	}

	if snap.Hypotheses, err = s.loadHypotheses(ctx, ownerID, labID); err != nil {
		return LabSnapshot{}, err
	}

	if snap.Artifacts, err = s.loadArtifacts(ctx, labID); err != nil {
		return LabSnapshot{}, err
	}

	return snap, nil
}

func (s *PostgresStore) loadPages(ctx context.Context, labID string) ([]PageRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.url, p.host, coalesce(p.title, ''), coalesce(p.status, 0),
		       p.published_at, p.fetched_at,
		       coalesce(r.decision, ''), coalesce(r.reasons, '{}'),
		       coalesce(r.content_hash, ''), coalesce(r.unreviewed, false), r.sketch
		FROM pages p
		LEFT JOIN page_reviews r ON r.url = p.url
		WHERE p.id IN (
			SELECT sp.page_id
			FROM sources s
			JOIN source_pages sp ON sp.source_id = s.id
			WHERE s.lab_id = $1
		)
		OR p.url IN (
			SELECT tp.page_url
			FROM topic_pages tp
			WHERE tp.lab_id = $1
		)
		ORDER BY p.url`, labID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PageRecord, error) {
		var (
			p      PageRecord
			sketch []byte
		)
		err := row.Scan(
			&p.ID, &p.URL, &p.Host, &p.Title, &p.Status,
			&p.PublishedAt, &p.FetchedAt,
			&p.ReviewDecision, &p.ReviewReasons,
			&p.ReviewHash, &p.ReviewUnreviewed, &sketch,
		)
		p.Sketch = copies.SketchFrom(sketch)
		return p, err
	})
}

func (s *PostgresStore) loadFacts(ctx context.Context, ownerID string, urls []string) ([]FactRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT f.id, f.url, f.claim, f.about, f.quote, f.ordinal, f.created_at, f.stale_at IS NOT NULL
		FROM facts f
		WHERE f.url = ANY($1)
		  AND (f.submitted_by IS NULL OR f.submitted_by = $3)
		ORDER BY f.stale_at IS NOT NULL, f.url, f.ordinal, f.id
		LIMIT $2`, urls, maxDiagnosticsFacts, ownerID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (FactRecord, error) {
		var f FactRecord
		err := row.Scan(&f.ID, &f.URL, &f.Claim, &f.About, &f.Quote, &f.Ordinal, &f.CreatedAt, &f.Stale)
		return f, err
	})
}

func (s *PostgresStore) loadFactLinks(ctx context.Context, liveIDs []string) ([]FactLinkRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a, b, relation
		FROM fact_links
		WHERE a = ANY($1) AND b = ANY($1)`, liveIDs)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (FactLinkRecord, error) {
		var lk FactLinkRecord
		err := row.Scan(&lk.A, &lk.B, &lk.Relation)
		return lk, err
	})
}

func (s *PostgresStore) loadHypotheses(ctx context.Context, ownerID, labID string) ([]HypothesisRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, statement, status, dossier_json
		FROM lab_hypotheses
		WHERE lab_id = $1 AND owner_id = $2
		ORDER BY created_at DESC, id DESC`, labID, ownerID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (HypothesisRecord, error) {
		var (
			h   HypothesisRecord
			raw []byte
		)
		if err := row.Scan(&h.ID, &h.Statement, &h.Status, &raw); err != nil {
			return HypothesisRecord{}, err
		}
		if len(raw) > 0 {
			var d hypotheses.Dossier
			if err := json.Unmarshal(raw, &d); err == nil {
				h.Dossier = &d
			}
		}
		return h, nil
	})
}

func (s *PostgresStore) loadArtifacts(ctx context.Context, labID string) ([]ArtifactVersionRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.title, a.kind, v.version, v.status, v.sources, v.sections
		FROM artifacts a
		JOIN artifact_versions v ON v.artifact_id = a.id
		WHERE a.lab_id = $1 AND v.status <> 'failed'
		ORDER BY a.updated_at DESC, a.id DESC, v.version DESC`, labID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ArtifactVersionRecord, error) {
		var (
			av                  ArtifactVersionRecord
			rawSources, rawSecs []byte
		)
		if err := row.Scan(&av.ArtifactID, &av.Title, &av.Kind, &av.Version, &av.Status, &rawSources, &rawSecs); err != nil {
			return ArtifactVersionRecord{}, err
		}
		if len(rawSources) > 0 {
			_ = json.Unmarshal(rawSources, &av.Sources)
		}
		if len(rawSecs) > 0 {
			_ = json.Unmarshal(rawSecs, &av.Sections)
		}
		return av, nil
	})
}

// FindOwnerLabs locates labs owned by ownerID containing the target fact or URL
// via either crawled lab sources (sources JOIN source_pages) or topic_pages.
func (s *PostgresStore) FindOwnerLabs(ctx context.Context, ownerID string, q ProvenanceQuery) ([]string, error) {
	ownerID = strings.TrimSpace(ownerID)
	factID := strings.TrimSpace(q.FactID)
	pageURL := strings.TrimSpace(q.URL)

	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if factID == "" && pageURL == "" {
		return nil, fmt.Errorf("%w: fact_id or url is required", ErrInvalid)
	}

	targetURL := pageURL
	if factID != "" {
		var factURL string
		err := s.pool.QueryRow(ctx, `
			SELECT url FROM facts
			WHERE id = $1 AND (submitted_by IS NULL OR submitted_by = $2)`, factID, ownerID).Scan(&factURL)
		if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		targetURL = factURL
	}

	rows, err := s.pool.Query(ctx, `
		WITH matched AS (
			SELECT DISTINCT l.id, l.updated_at
			FROM labs l
			JOIN sources s ON s.lab_id = l.id
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE l.owner_id = $1 AND p.url = $2
			UNION
			SELECT DISTINCT l.id, l.updated_at
			FROM labs l
			JOIN topic_pages tp ON tp.lab_id = l.id
			WHERE l.owner_id = $1 AND tp.page_url = $2
		)
		SELECT id::text
		FROM matched
		ORDER BY updated_at DESC, id DESC
		LIMIT $3`, ownerID, targetURL, maxOwnerProvenanceLabs)
	if isInvalidUUID(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

// OwnerProvenance resolves a claim's provenance across every lab owned by ownerID.
func (s *PostgresStore) OwnerProvenance(ctx context.Context, ownerID string, q ProvenanceQuery) (ProvenanceChain, error) {
	return ownerProvenanceWith(ctx, s, s, ownerID, q)
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == invalidTextRepresentation
}
