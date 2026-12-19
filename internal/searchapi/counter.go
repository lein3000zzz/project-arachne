package searchapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
	"web-crawler/internal/auth"
	"web-crawler/internal/labs"
	"web-crawler/internal/weblookup"

	"go.uber.org/zap"
)

// CounterEvidence is optional: without web search, counter-evidence reports 503.
type CounterEvidence interface {
	FindCounter(ctx context.Context, userID string, req weblookup.CounterRequest) (weblookup.CounterResult, error)
}

const (
	maxCounterBodyBytes    = 8 << 10
	maxCounterClaimRunes   = 600
	maxCounterContextRunes = 1000
	maxIngestChallenges    = 3
	defaultCounterTimeout  = 60 * time.Second
)

type counterHandler struct {
	logger  *zap.SugaredLogger
	service CounterEvidence
	labs    LabService
	turns   Turns
	timeout time.Duration
}

type counterEvidenceRequest struct {
	Claim            string `json:"claim"`
	Context          string `json:"context"`
	ExcludeURL       string `json:"exclude_url"`
	LabID            string `json:"lab_id"`
	IngestChallenges bool   `json:"ingest_challenges"`
}

type counterEvidenceResponse struct {
	weblookup.CounterResult
	Added       []string `json:"added,omitempty"`
	IngestError string   `json:"ingest_error,omitempty"`
}

func (h *counterHandler) find(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: weblookup.ErrUnavailable.Error()})
		return
	}

	var req counterEvidenceRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {claim, context?, exclude_url?, lab_id?, ingest_challenges?}", maxCounterBodyBytes) {
		return
	}

	claim := strings.TrimSpace(req.Claim)
	if claim == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "claim is required"})
		return
	}

	if utf8.RuneCountInString(claim) > maxCounterClaimRunes {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("claim must be at most %d characters", maxCounterClaimRunes)})
		return
	}

	ctxText := strings.TrimSpace(req.Context)
	if utf8.RuneCountInString(ctxText) > maxCounterContextRunes {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("context must be at most %d characters", maxCounterContextRunes)})
		return
	}

	labID, ok := optionalID(strings.TrimSpace(req.LabID))
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "lab_id must be a valid lab ID"})
		return
	}

	timeout := h.timeout
	if timeout <= 0 {
		timeout = defaultCounterTimeout
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	if h.turns != nil {
		defer h.turns.Hold(ctx)()
	}

	user, _ := auth.UserFrom(r.Context())

	res, err := h.service.FindCounter(ctx, user.ID, weblookup.CounterRequest{
		Claim:      claim,
		Context:    ctxText,
		ExcludeURL: strings.TrimSpace(req.ExcludeURL),
	})
	if err != nil {
		h.fail(w, err)
		return
	}

	out := counterEvidenceResponse{CounterResult: res}

	if labID != "" && req.IngestChallenges && h.labs != nil {
		sources, urls := challengingSources(res.Findings, maxIngestChallenges)
		if len(sources) > 0 {
			ingestCtx, cancelIngest := context.WithTimeout(r.Context(), labsTimeout)
			defer cancelIngest()

			if _, err := h.labs.AddSources(ingestCtx, user.ID, labID, sources); err != nil {
				out.IngestError = h.ingestFailure(err)
			} else {
				out.Added = urls
			}
		}
	}

	writeJSON(w, http.StatusOK, out)
}

func challengingSources(findings []weblookup.CounterFinding, limit int) ([]labs.SourceRequest, []string) {
	var (
		sources []labs.SourceRequest
		urls    []string
	)

	for _, f := range findings {
		if f.Stance != weblookup.StanceChallenges {
			continue
		}

		sources = append(sources, labs.SourceRequest{URL: f.URL, Scope: labs.ScopePage})
		urls = append(urls, f.URL)
		if len(sources) == limit {
			break
		}
	}

	return sources, urls
}

func (h *counterHandler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, weblookup.ErrEmptyClaim):
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
	case errors.Is(err, weblookup.ErrUnavailable), errors.Is(err, weblookup.ErrNoEngines):
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: err.Error()})
	case errors.Is(err, weblookup.ErrBusy):
		writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: err.Error()})
	case errors.Is(err, context.DeadlineExceeded):
		writeJSON(w, http.StatusGatewayTimeout, errorResponse{Error: "counter-evidence search timed out"})
	default:
		h.logger.Errorw("Counter-evidence search failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "counter-evidence search failed"})
	}
}

func (h *counterHandler) ingestFailure(err error) string {
	switch {
	case errors.Is(err, labs.ErrNotFound), errors.Is(err, labs.ErrSourceExists),
		errors.Is(err, labs.ErrInvalid), errors.Is(err, labs.ErrCrawlingDisabled):
		return err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "adding sources to lab timed out"
	default:
		h.logger.Errorw("Counter-evidence lab ingest failed", "error", err)
		return "failed to add sources to lab"
	}
}
