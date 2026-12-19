package searchapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/bundle"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"
	"web-crawler/internal/matrices"
	"web-crawler/internal/research"

	"go.uber.org/zap"
)

const auditBundleTimeout = 30 * time.Second

type LabProtocolService interface {
	Get(ctx context.Context, ownerID, labID string) (labs.Detail, error)
	GetProtocol(ctx context.Context, ownerID, labID string) (labs.Protocol, error)
	SetProtocol(ctx context.Context, ownerID, labID string, protocol labs.Protocol) (labs.Protocol, error)
	Pages(ctx context.Context, ownerID, labID string, limit int) ([]labs.Page, error)
}

type LabQualityPagesReader interface {
	QualityPages(ctx context.Context, ownerID, labID string) ([]labs.QualityPage, error)
}

type ResearchPRISMAService interface {
	Map(ctx context.Context, ownerID, labID string) (research.Map, error)
	PRISMA(ctx context.Context, ownerID, labID string) (research.PRISMAFlow, error)
}

type protocolHandler struct {
	logger     *zap.SugaredLogger
	labs       LabProtocolService
	research   ResearchPRISMAService
	facts      FactService
	hypotheses HypothesisService
	matrices   MatrixService
	now        func() time.Time
}

func (h *protocolHandler) log() *zap.SugaredLogger {
	if h.logger != nil {
		return h.logger
	}

	return zap.NewNop().Sugar()
}

func (h *protocolHandler) clock() time.Time {
	if h.now != nil {
		return h.now().UTC()
	}

	return time.Now().UTC()
}

func (h *protocolHandler) getProtocol(w http.ResponseWriter, r *http.Request) {
	if h.labs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "labs are not available"})
		return
	}

	labID, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), labsTimeout)
	defer cancel()

	protocol, err := h.labs.GetProtocol(ctx, user.ID, labID)
	if err != nil {
		status, message := labFailure(h.log(), err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	writeJSON(w, http.StatusOK, protocol)
}

func (h *protocolHandler) setProtocol(w http.ResponseWriter, r *http.Request) {
	if h.labs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "labs are not available"})
		return
	}

	labID, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	var req labs.Protocol
	if !decodeLabBody(w, r, &req, "body must be JSON: {research_question?, inclusion_criteria?, exclusion_criteria?, min_year?, max_year?, languages?, source_types?, notes?}") {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), labsTimeout)
	defer cancel()

	updated, err := h.labs.SetProtocol(ctx, user.ID, labID, req)
	if err != nil {
		status, message := labFailure(h.log(), err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

func (h *protocolHandler) prisma(w http.ResponseWriter, r *http.Request) {
	if h.research == nil && h.labs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "research is not available"})
		return
	}

	labID, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), labsTimeout)
	defer cancel()

	if h.research != nil {
		flow, err := h.research.PRISMA(ctx, user.ID, labID)
		if err != nil {
			status, message := labFailure(h.log(), err)
			writeJSON(w, status, errorResponse{Error: message})
			return
		}

		writeJSON(w, http.StatusOK, flow)
		return
	}

	if _, err := h.labs.Get(ctx, user.ID, labID); err != nil {
		status, message := labFailure(h.log(), err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	var digestedPages, digestedClaims int
	if h.facts != nil {
		if graph, err := h.facts.EvidenceGraph(ctx, user.ID, labID); err == nil {
			digestedPages = graph.Digested
			digestedClaims = graph.Stats.Claims
		}
	}

	writeJSON(w, http.StatusOK, research.BuildPRISMA(nil, digestedPages, digestedClaims, nil))
}

func (h *protocolHandler) auditBundle(w http.ResponseWriter, r *http.Request) {
	if h.labs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "labs are not available"})
		return
	}

	labID, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), auditBundleTimeout)
	defer cancel()

	detail, err := h.labs.Get(ctx, user.ID, labID)
	if err != nil {
		status, message := labFailure(h.log(), err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	protocol, err := h.labs.GetProtocol(ctx, user.ID, labID)
	if err != nil {
		status, message := labFailure(h.log(), err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if protocol.IsEmpty() && !detail.Protocol.IsEmpty() {
		protocol = detail.Protocol
	}

	pages, err := h.labs.Pages(ctx, user.ID, labID, maxLabPagesShown)
	if err != nil {
		status, message := labFailure(h.log(), err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	var qualityPages []labs.QualityPage
	if qr, ok := h.labs.(LabQualityPagesReader); ok {
		qualityPages, err = qr.QualityPages(ctx, user.ID, labID)
		if err != nil {
			status, message := labFailure(h.log(), err)
			writeJSON(w, status, errorResponse{Error: message})
			return
		}
	}

	sources := make([]labs.Source, len(detail.Sources))
	for i, ss := range detail.Sources {
		sources[i] = ss.Source
	}

	input := bundle.Input{
		Lab:          detail.Lab,
		GeneratedAt:  h.clock(),
		Protocol:     protocol,
		Sources:      sources,
		Pages:        pages,
		QualityPages: qualityPages,
	}

	if h.research != nil {
		m, err := h.research.Map(ctx, user.ID, labID)
		if err != nil && !errors.Is(err, research.ErrNotFound) && !errors.Is(err, research.ErrUnavailable) {
			status, message := labFailure(h.log(), err)
			writeJSON(w, status, errorResponse{Error: message})
			return
		}

		if err == nil {
			input.Works = m.Works
		}

		flow, err := h.research.PRISMA(ctx, user.ID, labID)
		if err != nil && !errors.Is(err, research.ErrNotFound) && !errors.Is(err, research.ErrUnavailable) {
			status, message := labFailure(h.log(), err)
			writeJSON(w, status, errorResponse{Error: message})
			return
		}

		if err == nil {
			input.PRISMA = flow
		}
	}

	if h.facts != nil {
		graph, err := h.facts.EvidenceGraph(ctx, user.ID, labID)
		if err != nil {
			status, message := labFailure(h.log(), err)
			writeJSON(w, status, errorResponse{Error: message})
			return
		}

		input.EvidenceGraph = &graph
		if h.research == nil {
			input.PRISMA = research.BuildPRISMA(nil, graph.Digested, graph.Stats.Claims, nil)
		}
	}

	if h.hypotheses != nil {
		hyps, err := h.hypotheses.List(ctx, user.ID, labID)
		if err != nil && !errors.Is(err, hypotheses.ErrUnavailable) {
			status, message := labFailure(h.log(), err)
			writeJSON(w, status, errorResponse{Error: message})
			return
		}

		if err == nil {
			input.Hypotheses = hyps
		}
	}

	if h.matrices != nil {
		mats, err := h.matrices.List(ctx, user.ID, labID)
		if err != nil && !errors.Is(err, matrices.ErrUnavailable) {
			status, message := labFailure(h.log(), err)
			writeJSON(w, status, errorResponse{Error: message})
			return
		}

		if err == nil {
			input.Matrices = mats
		}
	}

	raw, err := bundle.Build(input)
	if err != nil {
		h.log().Errorw("Failed to build audit bundle", "lab", labID, "error", err)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "failed to build audit bundle"})
		return
	}

	filename := fmt.Sprintf("arachne-audit-%s.zip", bundle.Slug(detail.Name))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}
