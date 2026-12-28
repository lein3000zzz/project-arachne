package research

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
)

const maxPRISMAExclusionReasons = 12

type ReasonCount struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type PRISMAFlow struct {
	IdentifiedByChannel map[string]int `json:"identified_by_channel"`
	IdentifiedTotal     int            `json:"identified_total"`
	DuplicatesRemoved   int            `json:"duplicates_removed"`
	UniqueWorks         int            `json:"unique_works"`

	PendingScreening  int           `json:"pending_screening"`
	Screened          int           `json:"screened"`
	Kept              int           `json:"kept"`
	Maybe             int           `json:"maybe"`
	ExcludedScreening int           `json:"excluded_screening"`
	ExcludedReasons   []ReasonCount `json:"excluded_reasons"`

	SoughtForRetrieval  int            `json:"sought_for_retrieval"`
	Reading             int            `json:"reading,omitempty"`
	NotRetrieved        int            `json:"not_retrieved"`
	NotRetrievedByState map[string]int `json:"not_retrieved_by_state"`
	CopiesRemoved       int            `json:"copies_removed,omitempty"`
	Included            int            `json:"included"`

	ReviewRejects  map[string]int `json:"review_rejects,omitempty"`
	DigestedPages  int            `json:"digested_pages"`
	DigestedClaims int            `json:"digested_claims"`
	StageNotes     []string       `json:"stage_notes,omitempty"`
}

// PRISMAStore optionally supplements research.Store with fact-ledger and
// page-review counts needed for the full PRISMA screening funnel.
type PRISMAStore interface {
	PRISMACounts(ctx context.Context, labID string) (digestedPages, digestedClaims int, reviewRejects map[string]int, err error)
}

func BuildPRISMA(works []Work, digestedPages, digestedClaims int, reviewRejects map[string]int) PRISMAFlow {
	flow := PRISMAFlow{
		IdentifiedByChannel: map[string]int{
			ChannelSearch:    0,
			ChannelReference: 0,
			ChannelCiting:    0,
			ChannelSeed:      0,
		},
		UniqueWorks:         len(works),
		ExcludedReasons:     []ReasonCount{},
		NotRetrievedByState: map[string]int{},
		DigestedPages:       max(0, digestedPages),
		DigestedClaims:      max(0, digestedClaims),
	}

	reasonCounts := map[string]int{}
	reasonLabels := map[string]string{}

	for _, w := range works {
		for _, f := range w.Finds {
			ch := strings.TrimSpace(f.Channel)
			if ch == "" {
				continue
			}

			flow.IdentifiedByChannel[ch]++
			flow.IdentifiedTotal++
		}

		switch w.Verdict {
		case VerdictKeep:
			flow.Screened++
			flow.Kept++
		case VerdictMaybe:
			flow.Screened++
			flow.Maybe++
		case VerdictDrop:
			flow.Screened++
			flow.ExcludedScreening++

			key, label := normalizeExclusionReason(w.Reason)
			reasonCounts[key]++
			if _, ok := reasonLabels[key]; !ok {
				reasonLabels[key] = label
			}
		default:
			flow.PendingScreening++
		}

		if w.Verdict == VerdictKeep && (w.SourceID != "" || w.Read != "") {
			flow.SoughtForRetrieval++

			switch w.Read {
			case ReadIn:
				flow.Included++
			case ReadBlocked, ReadEmpty, ReadFailed, ReadGone, ReadSetAside:
				flow.NotRetrieved++
				flow.NotRetrievedByState[w.Read]++
			case ReadCopy:
				flow.CopiesRemoved++
			case ReadReading, "":
				flow.Reading++
			default:
				flow.NotRetrieved++
				flow.NotRetrievedByState[w.Read]++
			}
		}
	}

	if flow.IdentifiedTotal > flow.UniqueWorks {
		flow.DuplicatesRemoved = flow.IdentifiedTotal - flow.UniqueWorks
	}

	if len(reasonCounts) > 0 {
		reasons := make([]ReasonCount, 0, len(reasonCounts))
		for k, count := range reasonCounts {
			reasons = append(reasons, ReasonCount{Reason: reasonLabels[k], Count: count})
		}

		slices.SortFunc(reasons, func(a, b ReasonCount) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(strings.ToLower(a.Reason), strings.ToLower(b.Reason)), cmp.Compare(a.Reason, b.Reason))
		})

		if len(reasons) > maxPRISMAExclusionReasons {
			reasons = reasons[:maxPRISMAExclusionReasons]
		}

		flow.ExcludedReasons = reasons
	}

	if len(reviewRejects) > 0 {
		cleanRejects := make(map[string]int, len(reviewRejects))
		for reason, count := range reviewRejects {
			if count <= 0 {
				continue
			}

			_, label := normalizeExclusionReason(reason)
			cleanRejects[label] += count
		}

		if len(cleanRejects) > 0 {
			flow.ReviewRejects = cleanRejects
		}
	}

	flow.StageNotes = buildPRISMANotes(flow)

	return flow
}

func normalizeExclusionReason(raw string) (key, label string) {
	s := oneLine(raw)
	s = strings.TrimRight(s, ".;: ")
	if s == "" {
		return "unspecified", "unspecified"
	}

	return strings.ToLower(s), s
}

func buildPRISMANotes(flow PRISMAFlow) []string {
	var notes []string

	if flow.IdentifiedTotal == 0 {
		notes = append(notes, "No research discovery records yet; this lab is built from manual sources or uploads.")
	}

	if flow.PendingScreening > 0 {
		notes = append(notes, fmt.Sprintf("%d works await screening.", flow.PendingScreening))
	}

	if flow.Reading > 0 {
		notes = append(notes, fmt.Sprintf("%d kept works are currently queued or being fetched.", flow.Reading))
	}

	if flow.NotRetrieved > 0 {
		notes = append(notes, fmt.Sprintf("%d sought works were not retrieved (%s).", flow.NotRetrieved, formatStateBreakdown(flow.NotRetrievedByState)))
	}

	if flow.CopiesRemoved > 0 {
		notes = append(notes, fmt.Sprintf("%d retrieved works matched existing lab text and were marked as copies.", flow.CopiesRemoved))
	}

	if flow.DigestedPages > 0 || flow.DigestedClaims > 0 {
		notes = append(notes, fmt.Sprintf("%d lab pages digested into %d active fact-ledger claims.", flow.DigestedPages, flow.DigestedClaims))
	}

	return notes
}

func formatStateBreakdown(states map[string]int) string {
	keys := make([]string, 0, len(states))
	for k, v := range states {
		if v > 0 {
			keys = append(keys, k)
		}
	}

	slices.Sort(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d %s", states[k], k))
	}

	return strings.Join(parts, ", ")
}

func (s *PostgresStore) PRISMACounts(ctx context.Context, labID string) (digestedPages, digestedClaims int, reviewRejects map[string]int, err error) {
	err = s.pool.QueryRow(ctx, `
		WITH lab_urls AS (
			SELECT DISTINCT p.url
			FROM sources s
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE s.lab_id = $1
		)
		SELECT count(DISTINCT f.url), count(*)
		FROM facts f
		JOIN lab_urls u ON u.url = f.url
		JOIN labs l ON l.id = $1
		WHERE f.stale_at IS NULL
		  AND (f.submitted_by IS NULL OR f.submitted_by = l.owner_id)`, labID).
		Scan(&digestedPages, &digestedClaims)
	if err != nil {
		return 0, 0, nil, err
	}

	rows, err := s.pool.Query(ctx, `
		WITH lab_urls AS (
			SELECT DISTINCT p.url
			FROM sources s
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE s.lab_id = $1
		)
		SELECT r.reason, count(*)
		FROM page_reviews pr
		JOIN lab_urls u ON u.url = pr.url
		CROSS JOIN LATERAL unnest(
			CASE WHEN cardinality(pr.reasons) > 0 THEN pr.reasons ELSE ARRAY['unspecified'] END
		) AS r(reason)
		WHERE pr.decision = 'skip'
		GROUP BY r.reason
		ORDER BY count(*) DESC, r.reason ASC`, labID)
	if err != nil {
		return 0, 0, nil, err
	}
	defer rows.Close()

	rejects := map[string]int{}

	for rows.Next() {
		var (
			reason string
			count  int
		)

		if err := rows.Scan(&reason, &count); err != nil {
			return 0, 0, nil, err
		}

		rejects[reason] = count
	}

	if err := rows.Err(); err != nil {
		return 0, 0, nil, err
	}

	if len(rejects) == 0 {
		rejects = nil
	}

	return digestedPages, digestedClaims, rejects, nil
}

func (s *PostgresStore) PRISMA(ctx context.Context, labID string) (PRISMAFlow, error) {
	works, err := s.Works(ctx, labID)
	if err != nil {
		return PRISMAFlow{}, err
	}

	digestedPages, digestedClaims, reviewRejects, err := s.PRISMACounts(ctx, labID)
	if err != nil {
		return PRISMAFlow{}, err
	}

	return BuildPRISMA(works, digestedPages, digestedClaims, reviewRejects), nil
}

func (s *Service) PRISMA(ctx context.Context, ownerID, labID string) (PRISMAFlow, error) {
	if _, err := s.labs.Get(ctx, ownerID, labID); err != nil {
		return PRISMAFlow{}, err
	}

	works, err := s.store.Works(ctx, labID)
	if err != nil {
		return PRISMAFlow{}, err
	}

	var (
		digestedPages  int
		digestedClaims int
		reviewRejects  map[string]int
	)

	if ps, ok := s.store.(PRISMAStore); ok {
		digestedPages, digestedClaims, reviewRejects, err = ps.PRISMACounts(ctx, labID)
		if err != nil {
			return PRISMAFlow{}, err
		}
	}

	return BuildPRISMA(works, digestedPages, digestedClaims, reviewRejects), nil
}
