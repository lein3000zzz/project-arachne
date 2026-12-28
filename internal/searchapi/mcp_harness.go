package searchapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/auth"
	"web-crawler/internal/diagnostics"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/research"
	"web-crawler/internal/retrieval"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	harnessDiagnosticsTimeout = 30 * time.Second
	maxMCPFragileSourcesShown = 10
)

// ---- lab_protocol ----

type labProtocolInput struct {
	Lab               string   `json:"lab" jsonschema:"the lab's id, from list_labs"`
	ResearchQuestion  *string  `json:"research_question,omitempty" jsonschema:"optional: update the lab's research question"`
	InclusionCriteria []string `json:"inclusion_criteria,omitempty" jsonschema:"optional: replace the lab's inclusion criteria list"`
	ExclusionCriteria []string `json:"exclusion_criteria,omitempty" jsonschema:"optional: replace the lab's exclusion criteria list"`
	MinYear           *int     `json:"min_year,omitempty" jsonschema:"optional: update minimum publication year (0 clears)"`
	MaxYear           *int     `json:"max_year,omitempty" jsonschema:"optional: update maximum publication year (0 clears)"`
	Languages         []string `json:"languages,omitempty" jsonschema:"optional: replace allowed/preferred languages list"`
	SourceTypes       []string `json:"source_types,omitempty" jsonschema:"optional: replace allowed source types list"`
	Notes             *string  `json:"notes,omitempty" jsonschema:"optional: update protocol methodology notes"`
}

func (in labProtocolInput) hasUpdates() bool {
	return in.ResearchQuestion != nil ||
		in.InclusionCriteria != nil ||
		in.ExclusionCriteria != nil ||
		in.MinYear != nil ||
		in.MaxYear != nil ||
		in.Languages != nil ||
		in.SourceTypes != nil ||
		in.Notes != nil
}

func (t *mcpTools) labProtocol(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in labProtocolInput) (string, error) {
	if t.protocol == nil || t.protocol.labs == nil {
		return "", errors.New("labs are not available")
	}

	labID, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return "", t.labFailed(labs.ErrNotFound)
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	detail, err := t.protocol.labs.Get(ctx, user.ID, labID)
	if err != nil {
		return "", t.labFailed(err)
	}

	protocol, err := t.protocol.labs.GetProtocol(ctx, user.ID, labID)
	if err != nil {
		return "", t.labFailed(err)
	}

	if protocol.IsEmpty() && !detail.Protocol.IsEmpty() {
		protocol = detail.Protocol
	}

	updated := false
	if in.hasUpdates() {
		if in.ResearchQuestion != nil {
			protocol.ResearchQuestion = *in.ResearchQuestion
		}
		if in.InclusionCriteria != nil {
			protocol.InclusionCriteria = in.InclusionCriteria
		}
		if in.ExclusionCriteria != nil {
			protocol.ExclusionCriteria = in.ExclusionCriteria
		}
		if in.MinYear != nil {
			protocol.MinYear = *in.MinYear
		}
		if in.MaxYear != nil {
			protocol.MaxYear = *in.MaxYear
		}
		if in.Languages != nil {
			protocol.Languages = in.Languages
		}
		if in.SourceTypes != nil {
			protocol.SourceTypes = in.SourceTypes
		}
		if in.Notes != nil {
			protocol.Notes = *in.Notes
		}

		saved, err := t.protocol.labs.SetProtocol(ctx, user.ID, labID, protocol)
		if err != nil {
			return "", t.labFailed(err)
		}

		protocol = saved
		updated = true
	}

	flow, err := t.readLabPRISMA(ctx, user.ID, labID)
	if err != nil {
		return "", t.labFailed(err)
	}

	return labProtocolText(detail.Name, labID, protocol, updated, flow), nil
}

func (t *mcpTools) readLabPRISMA(ctx context.Context, ownerID, labID string) (research.PRISMAFlow, error) {
	if t.protocol.research != nil {
		flow, err := t.protocol.research.PRISMA(ctx, ownerID, labID)
		if err == nil {
			return flow, nil
		}

		if !errors.Is(err, research.ErrUnavailable) && !errors.Is(err, research.ErrNotFound) {
			return research.PRISMAFlow{}, err
		}
	}

	var digestedPages, digestedClaims int
	if t.protocol.facts != nil {
		if graph, err := t.protocol.facts.EvidenceGraph(ctx, ownerID, labID); err == nil {
			digestedPages = graph.Digested
			digestedClaims = graph.Stats.Claims
		}
	}

	return research.BuildPRISMA(nil, digestedPages, digestedClaims, nil), nil
}

func labProtocolText(labName, labID string, p labs.Protocol, updated bool, flow research.PRISMAFlow) string {
	var b strings.Builder

	if name := oneLine(labName); name != "" {
		fmt.Fprintf(&b, "# Lab Protocol: %s (%s)\n\n", name, labID)
	} else {
		fmt.Fprintf(&b, "# Lab Protocol: %s\n\n", labID)
	}

	if updated {
		b.WriteString("Protocol updated.\n\n")
	}

	b.WriteString("## Protocol\n")
	if p.IsEmpty() {
		b.WriteString("No inclusion/exclusion protocol is configured yet.\n")
	} else {
		if q := oneLine(p.ResearchQuestion); q != "" {
			fmt.Fprintf(&b, "- Research question: %s\n", q)
		}
		if p.MinYear > 0 || p.MaxYear > 0 {
			switch {
			case p.MinYear > 0 && p.MaxYear > 0:
				fmt.Fprintf(&b, "- Publication years: %d–%d\n", p.MinYear, p.MaxYear)
			case p.MinYear > 0:
				fmt.Fprintf(&b, "- Publication years: >= %d\n", p.MinYear)
			default:
				fmt.Fprintf(&b, "- Publication years: <= %d\n", p.MaxYear)
			}
		}
		if len(p.Languages) > 0 {
			fmt.Fprintf(&b, "- Languages: %s\n", strings.Join(p.Languages, ", "))
		}
		if len(p.SourceTypes) > 0 {
			fmt.Fprintf(&b, "- Source types: %s\n", strings.Join(p.SourceTypes, ", "))
		}
		if len(p.InclusionCriteria) > 0 {
			b.WriteString("- Inclusion criteria:\n")
			for _, c := range p.InclusionCriteria {
				fmt.Fprintf(&b, "  - %s\n", oneLine(c))
			}
		}
		if len(p.ExclusionCriteria) > 0 {
			b.WriteString("- Exclusion criteria:\n")
			for _, c := range p.ExclusionCriteria {
				fmt.Fprintf(&b, "  - %s\n", oneLine(c))
			}
		}
		if notes := strings.TrimSpace(p.Notes); notes != "" {
			fmt.Fprintf(&b, "- Notes: %s\n", oneLine(notes))
		}
	}

	b.WriteString("\n## PRISMA Screening Funnel\n")
	fmt.Fprintf(&b, "- Identified: %d total", flow.IdentifiedTotal)
	if len(flow.IdentifiedByChannel) > 0 {
		var parts []string
		for _, ch := range sortedMapKeys(flow.IdentifiedByChannel) {
			if n := flow.IdentifiedByChannel[ch]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s=%d", ch, n))
			}
		}
		if len(parts) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(parts, ", "))
		}
	}
	fmt.Fprintf(&b, " | Duplicates removed: %d | Unique works: %d\n", flow.DuplicatesRemoved, flow.UniqueWorks)

	fmt.Fprintf(&b, "- Screened: %d (kept=%d, maybe=%d, excluded=%d) | Pending screening: %d\n",
		flow.Screened, flow.Kept, flow.Maybe, flow.ExcludedScreening, flow.PendingScreening)

	if len(flow.ExcludedReasons) > 0 {
		reasons := make([]string, len(flow.ExcludedReasons))
		for i, r := range flow.ExcludedReasons {
			reasons[i] = fmt.Sprintf("%s (%d)", oneLine(r.Reason), r.Count)
		}
		fmt.Fprintf(&b, "  - Exclusion reasons: %s\n", strings.Join(reasons, "; "))
	}

	fmt.Fprintf(&b, "- Retrieval: sought=%d, included=%d, not retrieved=%d",
		flow.SoughtForRetrieval, flow.Included, flow.NotRetrieved)
	if flow.Reading > 0 {
		fmt.Fprintf(&b, ", reading=%d", flow.Reading)
	}
	if flow.CopiesRemoved > 0 {
		fmt.Fprintf(&b, ", copies removed=%d", flow.CopiesRemoved)
	}
	b.WriteByte('\n')

	if len(flow.NotRetrievedByState) > 0 {
		var parts []string
		for _, k := range sortedMapKeys(flow.NotRetrievedByState) {
			if n := flow.NotRetrievedByState[k]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s=%d", k, n))
			}
		}
		if len(parts) > 0 {
			fmt.Fprintf(&b, "  - Not retrieved breakdown: %s\n", strings.Join(parts, ", "))
		}
	}

	fmt.Fprintf(&b, "- Fact ledger: %d digested pages, %d digested claims\n", flow.DigestedPages, flow.DigestedClaims)

	if len(flow.ReviewRejects) > 0 {
		var parts []string
		for _, k := range sortedMapKeys(flow.ReviewRejects) {
			if n := flow.ReviewRejects[k]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s=%d", k, n))
			}
		}
		if len(parts) > 0 {
			fmt.Fprintf(&b, "- Review rejects: %s\n", strings.Join(parts, ", "))
		}
	}

	for _, note := range flow.StageNotes {
		if clean := oneLine(note); clean != "" {
			fmt.Fprintf(&b, "- Note: %s\n", clean)
		}
	}

	return b.String()
}

// ---- lab_health ----

type labHealthInput struct {
	Lab string `json:"lab" jsonschema:"the lab's id, from list_labs"`
}

func (t *mcpTools) labHealth(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in labHealthInput) (string, error) {
	if t.diagnostics == nil || t.diagnostics.service == nil {
		return "", errors.New("diagnostics are not available on this server")
	}

	if t.labs == nil || t.labs.service == nil {
		return "", errors.New("labs are not available")
	}

	labID, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return "", t.labFailed(labs.ErrNotFound)
	}

	ctx, cancel := context.WithTimeout(ctx, harnessDiagnosticsTimeout)
	defer cancel()

	detail, err := t.labs.service.Get(ctx, user.ID, labID)
	if err != nil {
		return "", t.labFailed(err)
	}

	report, err := t.diagnostics.service.Health(ctx, user.ID, labID)
	if err != nil {
		return "", t.diagnosticsFailed("health", labID, err)
	}

	return labHealthText(detail.Name, labID, report), nil
}

func labHealthText(labName, labID string, r diagnostics.HealthReport) string {
	var b strings.Builder
	h := r.Health

	if name := oneLine(labName); name != "" {
		fmt.Fprintf(&b, "# Corpus Health: %s (%s)\n\n", name, labID)
	} else {
		fmt.Fprintf(&b, "# Corpus Health: %s\n\n", labID)
	}

	fmt.Fprintf(&b, "Pages: %d | Independent texts: %d | Copy-inflation ratio: %.2fx\n",
		h.TotalPages, h.IndependentTexts, h.CopyInflationRatio)
	fmt.Fprintf(&b, "Claims: %d (single-source=%d, contested=%d, cross-language=%d)\n",
		h.TotalClaims, h.SingleSourceClaims, h.ContestedClaims, h.CrossLanguageClaims)

	b.WriteString("\n## Domain Diversity & Entropy\n")
	d := h.DomainDiversity
	fmt.Fprintf(&b, "- Unique domains: %d | Effective domains (2^H): %.2f\n", d.UniqueDomains, d.EffectiveDomains)
	fmt.Fprintf(&b, "- Shannon entropy H: %.2f bits | Evenness J: %.2f | Gini concentration: %.2f\n",
		d.ShannonEntropy, d.Evenness, d.Gini)
	fmt.Fprintf(&b, "- Concentration: top-1=%.0f%%, top-3=%.0f%%\n", d.Top1Share*100, d.Top3Share*100)
	if len(d.TopDomains) > 0 {
		parts := make([]string, len(d.TopDomains))
		for i, dom := range d.TopDomains {
			parts[i] = fmt.Sprintf("%s (%d, %.0f%%)", dom.Key, dom.Count, dom.Share*100)
		}
		fmt.Fprintf(&b, "- Top domains: %s\n", strings.Join(parts, ", "))
	}

	b.WriteString("\n## Language Diversity\n")
	l := h.LanguageDiversity
	fmt.Fprintf(&b, "- Unique languages: %d | Shannon entropy H: %.2f bits | Evenness J: %.2f\n",
		l.UniqueLanguages, l.ShannonEntropy, l.Evenness)
	if len(l.Breakdown) > 0 {
		parts := make([]string, len(l.Breakdown))
		for i, lang := range l.Breakdown {
			parts[i] = fmt.Sprintf("%s (%d, %.0f%%)", lang.Key, lang.Count, lang.Share*100)
		}
		fmt.Fprintf(&b, "- Breakdown: %s\n", strings.Join(parts, ", "))
	}

	b.WriteString("\n## Temporal Recency\n")
	tm := h.Temporal
	fmt.Fprintf(&b, "- Dated pages: %d | Undated pages: %d (%.0f%%)\n", tm.DatedPages, tm.UndatedPages, tm.UndatedShare*100)
	if tm.DatedPages > 0 && tm.OldestYear > 0 {
		fmt.Fprintf(&b, "- Publication span: %d–%d (median %d)\n", tm.OldestYear, tm.NewestYear, tm.MedianYear)
	}

	b.WriteString("\n## Review Audit\n")
	ra := h.ReviewAudit
	fmt.Fprintf(&b, "- Kept: %d | Rejected: %d", ra.Kept, ra.Rejected)
	if ra.Unreviewed > 0 {
		fmt.Fprintf(&b, " | Unreviewed: %d", ra.Unreviewed)
	}
	b.WriteByte('\n')
	if len(ra.RejectedByReason) > 0 {
		parts := make([]string, len(ra.RejectedByReason))
		for i, rej := range ra.RejectedByReason {
			parts[i] = fmt.Sprintf("%s (%d)", rej.Key, rej.Count)
		}
		fmt.Fprintf(&b, "- Rejected by reason: %s\n", strings.Join(parts, ", "))
	}

	b.WriteString("\n## Health Warnings\n")
	if len(h.Warnings) == 0 {
		b.WriteString("None.\n")
	} else {
		for _, w := range h.Warnings {
			fmt.Fprintf(&b, "- [%s] %s: %s", strings.ToUpper(w.Severity), w.Code, oneLine(w.Message))
			if w.Action != "" {
				fmt.Fprintf(&b, " (action: %s)", w.Action)
			}
			b.WriteByte('\n')
		}
	}

	b.WriteString("\n## Load-Bearing Fragile Sources\n")
	f := r.Fragility
	fmt.Fprintf(&b, "Single points of failure: %d of %d evaluated sources.\n", f.SinglePointOfFailureCount, f.TotalSourcesEvaluated)
	if len(f.Sources) == 0 {
		b.WriteString("No fragile load-bearing sources identified.\n")
	} else {
		shown := f.Sources
		if len(shown) > maxMCPFragileSourcesShown {
			shown = shown[:maxMCPFragileSourcesShown]
		}
		for i, src := range shown {
			title := oneLine(src.Title)
			if title == "" {
				title = src.URL
			}
			fmt.Fprintf(&b, "%d. %s [%s, score=%d] — sole claims=%d/%d, sole hypotheses=%d, artifact refs=%d",
				i+1, mdLink(title, src.URL), src.RiskLevel, src.FragilityScore,
				src.SoleClaims, src.TotalClaims, src.SoleHypotheses, src.ArtifactRefs)
			if src.ClusterSize > 1 {
				fmt.Fprintf(&b, ", cluster=%d pages", src.ClusterSize)
			}
			b.WriteByte('\n')
			if summary := oneLine(src.ImpactSummary); summary != "" {
				fmt.Fprintf(&b, "   - Impact: %s\n", summary)
			}
		}
		if extra := len(f.Sources) - len(shown); extra > 0 {
			fmt.Fprintf(&b, "...and %d more fragile sources.\n", extra)
		}
	}

	return b.String()
}

// ---- claim_provenance ----

type claimProvenanceInput struct {
	Lab    string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	FactID string `json:"fact_id,omitempty" jsonschema:"the fact's UUID, from find_facts or evidence_graph (provide fact_id or url)"`
	URL    string `json:"url,omitempty" jsonschema:"source page URL inside the lab (provide fact_id or url)"`
	Quote  string `json:"quote,omitempty" jsonschema:"optional verbatim quote to narrow matching when querying by url"`
}

func (t *mcpTools) claimProvenance(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in claimProvenanceInput) (string, error) {
	if t.diagnostics == nil || t.diagnostics.service == nil {
		return "", errors.New("diagnostics are not available on this server")
	}

	if t.labs == nil || t.labs.service == nil {
		return "", errors.New("labs are not available")
	}

	labID, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return "", t.labFailed(labs.ErrNotFound)
	}

	factID := strings.TrimSpace(in.FactID)
	rawURL := strings.TrimSpace(in.URL)
	quote := strings.TrimSpace(in.Quote)

	if factID == "" && rawURL == "" {
		return "", errors.New("fact_id or url is required")
	}

	if factID != "" {
		parsed, ok := parseID(factID)
		if !ok {
			return "", diagnostics.ErrNotFound
		}
		factID = parsed
	}

	ctx, cancel := context.WithTimeout(ctx, harnessDiagnosticsTimeout)
	defer cancel()

	detail, err := t.labs.service.Get(ctx, user.ID, labID)
	if err != nil {
		return "", t.labFailed(err)
	}

	chain, err := t.diagnostics.service.Provenance(ctx, user.ID, labID, diagnostics.ProvenanceQuery{
		FactID: factID,
		URL:    rawURL,
		Quote:  quote,
	})
	if err != nil {
		return "", t.diagnosticsFailed("provenance", labID, err)
	}

	return claimProvenanceText(detail.Name, chain), nil
}

func claimProvenanceText(labName string, chain diagnostics.ProvenanceChain) string {
	var b strings.Builder

	if name := oneLine(labName); name != "" {
		fmt.Fprintf(&b, "# Claim Provenance (%s)\n\n", name)
	} else {
		b.WriteString("# Claim Provenance\n\n")
	}

	c := chain.Claim
	fmt.Fprintf(&b, "Claim: %s\n", oneLine(c.Claim))
	if c.About != "" {
		fmt.Fprintf(&b, "About: %s\n", oneLine(c.About))
	}
	if c.FactID != "" {
		fmt.Fprintf(&b, "Fact ID: %s\n", c.FactID)
	}

	fmt.Fprintf(&b, "Epistemic status: **%s**", chain.EpistemicStatus.Status)
	if exp := oneLine(chain.EpistemicStatus.Explanation); exp != "" {
		fmt.Fprintf(&b, " — %s", exp)
	}
	b.WriteByte('\n')

	fmt.Fprintf(&b, "Corroboration: %d independent texts across %d pages", c.IndependentTexts, c.RawPages)
	if len(c.Languages) > 0 {
		fmt.Fprintf(&b, " | Languages: %s", strings.Join(c.Languages, ", "))
	} else if c.Language != "" {
		fmt.Fprintf(&b, " | Language: %s", c.Language)
	}
	if c.CrossLanguage {
		b.WriteString(" | cross-language")
	}
	if c.Stale {
		b.WriteString(" | stale")
	}
	b.WriteByte('\n')

	if z := chain.ZombieAlert; z != nil {
		b.WriteString("\n## Zombie Alert\n")
		if msg := oneLine(z.Message); msg != "" {
			fmt.Fprintf(&b, "- Warning: %s\n", msg)
		}
		echoTitle := oneLine(z.EchoTitle)
		if echoTitle == "" {
			echoTitle = z.EchoURL
		}
		echoLine := "- Echoed by: " + mdLink(echoTitle, z.EchoURL)
		if z.EchoDate != nil {
			echoLine += " (" + z.EchoDate.UTC().Format(time.DateOnly) + ")"
		}
		if z.OriginDate != nil {
			echoLine += ", originated " + z.OriginDate.UTC().Format(time.DateOnly)
		}
		b.WriteString(echoLine + "\n")

		contraLine := "- Contested by: " + oneLine(z.ContestedBy)
		if z.ContestedDate != nil {
			contraLine += " (" + z.ContestedDate.UTC().Format(time.DateOnly) + ")"
		}
		b.WriteString(contraLine + "\n")
	}

	fmt.Fprintf(&b, "\n## Support Cluster (%d)\n", len(chain.SupportCluster))
	if len(chain.SupportCluster) == 0 {
		b.WriteString("No supporting sources recorded.\n")
	} else {
		for i, s := range chain.SupportCluster {
			title := oneLine(s.Title)
			if title == "" {
				title = s.URL
			}
			var meta []string
			if s.Domain != "" {
				meta = append(meta, s.Domain)
			}
			if s.PublishedAt != nil {
				meta = append(meta, s.PublishedAt.UTC().Format(time.DateOnly))
			}
			if s.ReviewVerdict != "" {
				meta = append(meta, "review="+s.ReviewVerdict)
			}
			if s.Language != "" {
				meta = append(meta, s.Language)
			}
			fmt.Fprintf(&b, "%d. %s", i+1, mdLink(title, s.URL))
			if len(meta) > 0 {
				fmt.Fprintf(&b, " (%s)", strings.Join(meta, ", "))
			}
			b.WriteByte('\n')
			if q := oneLine(s.Quote); q != "" {
				fmt.Fprintf(&b, "   - Quote: %q\n", q)
			}
			if len(s.DuplicateURLs) > 0 {
				fmt.Fprintf(&b, "   - Collapsed duplicates (%d): %s\n", len(s.DuplicateURLs), strings.Join(s.DuplicateURLs, ", "))
			}
		}
	}

	fmt.Fprintf(&b, "\n## Contradictions (%d)\n", len(chain.Contradictions))
	if len(chain.Contradictions) == 0 {
		b.WriteString("None.\n")
	} else {
		for i, con := range chain.Contradictions {
			fmt.Fprintf(&b, "%d. %s (%s", i+1, oneLine(con.Claim), count(con.IndependentTexts, "independent text"))
			if con.LatestDate != nil {
				fmt.Fprintf(&b, ", latest %s", con.LatestDate.UTC().Format(time.DateOnly))
			}
			b.WriteString(")\n")
			for _, src := range con.Sources {
				title := oneLine(src.Title)
				if title == "" {
					title = src.URL
				}
				link := mdLink(title, src.URL)
				if src.PublishedAt != nil {
					link += " (" + src.PublishedAt.UTC().Format(time.DateOnly) + ")"
				}
				if q := oneLine(src.Quote); q != "" {
					fmt.Fprintf(&b, "   - %q — %s\n", q, link)
				} else {
					fmt.Fprintf(&b, "   - %s\n", link)
				}
			}
		}
	}

	b.WriteString("\n## Downstream Impact\n")
	di := chain.DownstreamImpact
	if len(di.Hypotheses) == 0 && len(di.Artifacts) == 0 {
		b.WriteString("No hypotheses or reports currently depend on this claim.\n")
	} else {
		if len(di.Hypotheses) > 0 {
			fmt.Fprintf(&b, "- Hypotheses (%d):\n", len(di.Hypotheses))
			for _, h := range di.Hypotheses {
				fmt.Fprintf(&b, "  - [%s, %s] %s (%s)\n", h.Status, h.Stance, oneLine(h.Statement), h.ID)
			}
		}
		if len(di.Artifacts) > 0 {
			fmt.Fprintf(&b, "- Reports & artifacts (%d):\n", len(di.Artifacts))
			for _, a := range di.Artifacts {
				line := fmt.Sprintf("  - [%s v%d] %s (%s)", a.Kind, a.Version, oneLine(a.Title), a.ArtifactID)
				if len(a.Sections) > 0 {
					line += " — sections: " + strings.Join(a.Sections, ", ")
				}
				b.WriteString(line + "\n")
			}
		}
	}

	return b.String()
}

func (t *mcpTools) diagnosticsFailed(op, labID string, err error) error {
	switch {
	case errors.Is(err, labs.ErrNotFound), errors.Is(err, diagnostics.ErrNotFound), errors.Is(err, diagnostics.ErrInvalid):
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("lab %s timed out", op)
	case errors.Is(err, context.Canceled):
		return err
	default:
		t.logger.Errorw("Lab diagnostics failed", "op", op, "lab", labID, "error", err)
		return fmt.Errorf("lab %s could not be computed", op)
	}
}

// ---- compare_answer ----

type compareAnswerInput struct {
	Lab      string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Question string `json:"question" jsonschema:"the question to compare across Raw RAG and Arachne Harness"`
	LabOnly  *bool  `json:"lab_only,omitempty" jsonschema:"when true (default), restrict retrieval strictly to the lab's pages; set false to allow shared-index fallback"`
}

func (t *mcpTools) compareAnswer(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in compareAnswerInput) (string, error) {
	runCtx, cancel, release, req, err := t.prepareHarnessCall(ctx, user, in.Lab, in.Question, in.LabOnly)
	if err != nil {
		return "", err
	}
	defer release()
	defer cancel()

	res, err := t.harness.service.Compare(runCtx, req)
	if err != nil {
		return "", t.harnessFailed("compare", req.Query, err)
	}

	return compareAnswerText(res), nil
}

func compareAnswerText(res answer.CompareResult) string {
	var b strings.Builder

	b.WriteString("# Raw RAG vs Arachne Harness\n\n")
	fmt.Fprintf(&b, "Question: %s\n\n", oneLine(res.Question))

	b.WriteString("## Diff Summary\n")
	if s := oneLine(res.Diff.Summary); s != "" {
		b.WriteString(s + "\n")
	}
	abstained := "no"
	if res.Diff.HarnessAbstained {
		abstained = "yes"
	}
	fmt.Fprintf(&b, "- Verified support rate: %.0f%% | Harness abstained: %s | Conflicts: %d\n",
		res.Diff.VerifiedSupportRate*100, abstained, res.Diff.ConflictCount)
	fmt.Fprintf(&b, "- Sources: baseline=%d, harness=%d | Latency delta: %+dms | Token delta: %+d\n",
		res.Diff.BaselineSourceCount, res.Diff.HarnessSourceCount, res.Diff.LatencyDeltaMs, res.Diff.TokenDelta)

	b.WriteString("\n## Baseline (Raw RAG)\n")
	writeCompareArm(&b, res.Baseline, false)

	b.WriteString("\n## Arachne Harness\n")
	writeCompareArm(&b, res.Harness, true)

	return b.String()
}

func writeCompareArm(b *strings.Builder, arm answer.CompareArm, withVerification bool) {
	var meta []string
	if arm.Model != "" {
		meta = append(meta, "model="+arm.Model)
	}
	meta = append(meta, fmt.Sprintf("%dms", arm.DurationMs))
	if arm.InputTokens > 0 || arm.OutputTokens > 0 {
		meta = append(meta, fmt.Sprintf("%d in / %d out tokens", arm.InputTokens, arm.OutputTokens))
	}
	if arm.Weak {
		meta = append(meta, "weak relevance")
	}
	fmt.Fprintf(b, "_%s_\n\n", strings.Join(meta, " | "))

	if arm.Abstention != nil && arm.Abstention.Recommend {
		if len(arm.Abstention.Reasons) > 0 {
			fmt.Fprintf(b, "> Abstain recommended (%s)\n\n", strings.Join(arm.Abstention.Reasons, ", "))
		} else {
			b.WriteString("> Abstain recommended\n\n")
		}
	}

	if text := strings.TrimSpace(arm.Answer); text != "" {
		b.WriteString(text + "\n\n")
	}

	writeHarnessSources(b, arm.Sources)

	if withVerification {
		if len(arm.Claims) > 0 {
			b.WriteString(claimSummary(arm.Claims))
		} else if arm.VerifiedClaims > 0 {
			fmt.Fprintf(b, "Checked %s: %d supported, %d partly supported, %d not supported.\n",
				count(arm.VerifiedClaims, "claim"), arm.SupportedClaims, arm.PartlyClaims, arm.UnsupportedClaims)
		}
		b.WriteString(conflictSummary(arm.Conflicts))
	}
}

// ---- decompose_question ----

type decomposeQuestionInput struct {
	Lab      string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Question string `json:"question" jsonschema:"the multi-hop or multi-part question to decompose, verify per hop, and synthesize"`
	LabOnly  *bool  `json:"lab_only,omitempty" jsonschema:"when true (default), restrict retrieval strictly to the lab's pages; set false to allow shared-index fallback"`
}

func (t *mcpTools) decomposeQuestion(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in decomposeQuestionInput) (string, error) {
	runCtx, cancel, release, req, err := t.prepareHarnessCall(ctx, user, in.Lab, in.Question, in.LabOnly)
	if err != nil {
		return "", err
	}
	defer release()
	defer cancel()

	res, err := t.harness.service.Decompose(runCtx, req)
	if err != nil {
		return "", t.harnessFailed("decompose", req.Query, err)
	}

	return decomposeQuestionText(res), nil
}

func decomposeQuestionText(res answer.DecomposeResult) string {
	var b strings.Builder

	b.WriteString("# Multi-Hop Decomposition\n\n")
	fmt.Fprintf(&b, "Question: %s\n", oneLine(res.Question))

	mode := fmt.Sprintf("atomic (%s)", count(len(res.Hops), "hop"))
	if res.Decomposed {
		mode = fmt.Sprintf("decomposed into %s", count(len(res.Hops), "hop"))
	}
	var meta []string
	meta = append(meta, mode)
	if res.Model != "" {
		meta = append(meta, "model="+res.Model)
	}
	meta = append(meta, fmt.Sprintf("%dms", res.DurationMs))
	if res.Usage.InputTokens > 0 || res.Usage.OutputTokens > 0 {
		meta = append(meta, fmt.Sprintf("%d in / %d out tokens", res.Usage.InputTokens, res.Usage.OutputTokens))
	}
	fmt.Fprintf(&b, "_%s_\n", strings.Join(meta, " | "))

	switch {
	case res.AllInsufficient:
		b.WriteString("\n> All sub-questions had insufficient evidence.\n")
	case res.PartialAbstention:
		b.WriteString("\n> Partial abstention: one or more sub-questions lacked sufficient evidence.\n")
	}

	b.WriteString("\n## Synthesized Answer\n\n")
	if text := strings.TrimSpace(res.Answer); text != "" {
		b.WriteString(text + "\n")
	}

	if len(res.Hops) > 0 {
		b.WriteString("\n## Per-Hop Verification Trace\n")
		for _, hop := range res.Hops {
			fmt.Fprintf(&b, "\n### Hop %d [%s]: %s\n", hop.Index, hop.Status, oneLine(hop.Question))
			fmt.Fprintf(&b, "_Verified: %d/%d supported | Conflicts: %d | %dms_\n",
				hop.SupportedCount, hop.VerifiedCount, hop.ConflictCount, hop.DurationMs)
			if hop.Abstention != nil && hop.Abstention.Recommend {
				if len(hop.Abstention.Reasons) > 0 {
					fmt.Fprintf(&b, "_Abstain recommended: %s_\n", strings.Join(hop.Abstention.Reasons, ", "))
				} else {
					b.WriteString("_Abstain recommended_\n")
				}
			}
			if ans := strings.TrimSpace(hop.Answer); ans != "" {
				b.WriteString("\n" + ans + "\n")
			}
		}
	}

	if len(res.Sources) > 0 {
		b.WriteString("\n## Merged Sources\n")
		writeHarnessSources(&b, res.Sources)
	}

	return b.String()
}

func (t *mcpTools) prepareHarnessCall(ctx context.Context, user auth.User, rawLab, rawQuestion string, labOnlyOpt *bool) (context.Context, context.CancelFunc, func(), answer.Request, error) {
	if t.harness == nil || t.harness.service == nil {
		return nil, nil, nil, answer.Request{}, errors.New("answering is not configured")
	}

	if t.harness.labs == nil {
		return nil, nil, nil, answer.Request{}, errors.New("labs are not available")
	}

	labID, ok := parseID(strings.TrimSpace(rawLab))
	if !ok {
		return nil, nil, nil, answer.Request{}, t.labFailed(labs.ErrNotFound)
	}

	question := strings.TrimSpace(rawQuestion)
	if question == "" {
		return nil, nil, nil, answer.Request{}, errors.New("question is required")
	}

	labOnly := true
	if labOnlyOpt != nil {
		labOnly = *labOnlyOpt
	}

	// Hold the shared model gate only after input validation passes.
	release := t.harness.hold(ctx)

	timeout := t.harness.timeout
	if timeout <= 0 {
		timeout = defaultHarnessTimeout
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	runCtx = llm.WithUsageScope(runCtx, "", labID)

	urls, err := labPages(runCtx, t.harness.labs, user.ID, []string{labID})
	if err != nil {
		cancel()
		release()
		return nil, nil, nil, answer.Request{}, t.labFailed(err)
	}

	req := answer.Request{
		Query:   question,
		OwnerID: user.ID,
		LabURLs: urls,
		LabOnly: labOnly,
		Mode:    retrieval.ModeHybrid,
		Note:    t.harness.coverageNote(runCtx, user.ID, labID, question),
	}

	return runCtx, cancel, release, req, nil
}

func (t *mcpTools) harnessFailed(op, question string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}

	_, message := t.harness.failure(op, question, err)
	return errors.New(message)
}

func writeHarnessSources(b *strings.Builder, sources []answer.Source) {
	if len(sources) == 0 {
		return
	}

	b.WriteString("Sources:\n")
	for _, s := range sources {
		from := "shared index"
		if s.InLab {
			from = "lab"
		}
		title := oneLine(s.Title)
		if title == "" {
			title = s.URL
		}
		fmt.Fprintf(b, "[%d] %s <%s> (%s)\n", s.N, title, s.URL, from)
	}
	b.WriteByte('\n')
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
