package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	"web-crawler/internal/artifacts"
	"web-crawler/internal/auth"
	"web-crawler/internal/history"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/weblookup"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultMCPHistoryLimit = 20
	maxMCPHistoryLimit     = 100
)

// ---- find_counter_evidence ----

type findCounterEvidenceInput struct {
	Claim            string `json:"claim" jsonschema:"the claim to test against criticism, refutations, or caveats (max 600 characters)"`
	Context          string `json:"context,omitempty" jsonschema:"optional surrounding context to keep counter-queries focused"`
	ExcludeURL       string `json:"exclude_url,omitempty" jsonschema:"optional source URL to omit from results"`
	Lab              string `json:"lab,omitempty" jsonschema:"optional lab id, from list_labs, to add challenging sources into"`
	IngestChallenges bool   `json:"ingest_challenges,omitempty" jsonschema:"when true and lab is set, add up to 3 challenging URLs to that lab as single-page sources"`
}

func (t *mcpTools) findCounterEvidence(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in findCounterEvidenceInput) (string, error) {
	if t.counter == nil || t.counter.service == nil {
		return "", weblookup.ErrUnavailable
	}

	claim := strings.TrimSpace(in.Claim)
	if claim == "" {
		return "", errors.New("claim is required")
	}

	if utf8.RuneCountInString(claim) > maxCounterClaimRunes {
		return "", fmt.Errorf("claim must be at most %d characters", maxCounterClaimRunes)
	}

	ctxText := strings.TrimSpace(in.Context)
	if utf8.RuneCountInString(ctxText) > maxCounterContextRunes {
		return "", fmt.Errorf("context must be at most %d characters", maxCounterContextRunes)
	}

	labID, ok := optionalID(strings.TrimSpace(in.Lab))
	if !ok {
		return "", errors.New("lab must be a valid lab ID")
	}

	timeout := t.counter.timeout
	if timeout <= 0 {
		timeout = defaultCounterTimeout
	}

	findCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	res, err := t.runCounterLookup(findCtx, user.ID, weblookup.CounterRequest{
		Claim:      claim,
		Context:    ctxText,
		ExcludeURL: strings.TrimSpace(in.ExcludeURL),
	})
	if err != nil {
		return "", t.counterFailed(err)
	}

	var (
		added       []string
		ingestError string
	)

	if labID != "" && in.IngestChallenges && t.counter.labs != nil {
		sources, urls := challengingSources(res.Findings, maxIngestChallenges)
		if len(sources) > 0 {
			ingestCtx, cancelIngest := context.WithTimeout(ctx, labsTimeout)
			defer cancelIngest()

			if _, err := t.counter.labs.AddSources(ingestCtx, user.ID, labID, sources); err != nil {
				ingestError = t.counter.ingestFailure(err)
			} else {
				added = urls
			}
		}
	}

	return counterEvidenceText(res, added, ingestError), nil
}

// runCounterLookup scopes the model turn hold to the web search and stance
// classification step so lab ingestion does not keep the shared model locked.
func (t *mcpTools) runCounterLookup(ctx context.Context, userID string, req weblookup.CounterRequest) (weblookup.CounterResult, error) {
	if t.counter.turns != nil {
		defer t.counter.turns.Hold(ctx)()
	}

	return t.counter.service.FindCounter(ctx, userID, req)
}

func (t *mcpTools) counterFailed(err error) error {
	switch {
	case errors.Is(err, weblookup.ErrEmptyClaim), errors.Is(err, weblookup.ErrUnavailable),
		errors.Is(err, weblookup.ErrNoEngines), errors.Is(err, weblookup.ErrBusy):
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("counter-evidence search timed out")
	case errors.Is(err, context.Canceled):
		return err
	default:
		t.logger.Errorw("Counter-evidence search failed", "error", err)
		return errors.New("counter-evidence search failed")
	}
}

func counterEvidenceText(res weblookup.CounterResult, added []string, ingestError string) string {
	var b strings.Builder

	b.WriteString("# Counter-evidence\n\n")
	fmt.Fprintf(&b, "Claim: %s\n", oneLine(res.Claim))

	if len(res.Queries) > 0 {
		b.WriteString("\nCounter-queries:\n")
		for _, q := range res.Queries {
			fmt.Fprintf(&b, "- %s\n", oneLine(q))
		}
	}

	if len(res.Findings) == 0 {
		b.WriteString("\nNo counter-evidence findings were returned.\n")
	} else {
		groups := map[weblookup.Stance][]weblookup.CounterFinding{}
		for _, f := range res.Findings {
			stance := f.Stance
			switch stance {
			case weblookup.StanceChallenges, weblookup.StanceNuances, weblookup.StanceUnclear, weblookup.StanceSupports:
			default:
				stance = weblookup.StanceUnclear
			}

			groups[stance] = append(groups[stance], f)
		}

		order := []struct {
			stance weblookup.Stance
			label  string
		}{
			{weblookup.StanceChallenges, "Challenges"},
			{weblookup.StanceNuances, "Nuances"},
			{weblookup.StanceUnclear, "Unclear"},
			{weblookup.StanceSupports, "Supports"},
		}

		for _, g := range order {
			items := groups[g.stance]
			if len(items) == 0 {
				continue
			}

			fmt.Fprintf(&b, "\n## %s (%d)\n", g.label, len(items))
			for _, f := range items {
				title := oneLine(f.Title)
				if title == "" {
					title = f.URL
				}

				fmt.Fprintf(&b, "- %s", mdLink(title, f.URL))

				note := oneLine(f.Reason)
				if note == "" {
					note = oneLine(f.Snippet)
				}

				if note != "" {
					fmt.Fprintf(&b, " — %s", note)
				}

				b.WriteString("\n")
			}
		}
	}

	if len(res.Failed) > 0 {
		engines := make([]string, 0, len(res.Failed))
		for k := range res.Failed {
			engines = append(engines, k)
		}

		slices.Sort(engines)

		parts := make([]string, len(engines))
		for i, e := range engines {
			parts[i] = fmt.Sprintf("%s (%s)", e, oneLine(res.Failed[e]))
		}

		fmt.Fprintf(&b, "\nSearch engine issues: %s.\n", strings.Join(parts, ", "))
	}

	if len(added) > 0 {
		b.WriteString("\n## Added to lab\n")
		for _, u := range added {
			fmt.Fprintf(&b, "- <%s>\n", u)
		}
	} else if ingestError != "" {
		fmt.Fprintf(&b, "\nCould not add challenging sources to lab: %s.\n", ingestError)
	}

	return b.String()
}

// ---- list_history & read_history ----

type listHistoryInput struct {
	Query string `json:"query,omitempty" jsonschema:"optional text filter matching past queries or previews"`
	Lab   string `json:"lab,omitempty" jsonschema:"optional lab id, from list_labs, to filter entries scoped to that lab"`
	Kind  string `json:"kind,omitempty" jsonschema:"optional kind filter: answer, web, or search"`
	Limit int    `json:"limit,omitempty" jsonschema:"how many entries to return, 20 by default, 100 at most"`
}

type historyEntryView struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"`
	Query         string    `json:"query"`
	LabIDs        []string  `json:"lab_ids"`
	AnswerPreview string    `json:"answer_preview,omitempty"`
	SourcesCount  int       `json:"sources_count"`
	CitedCount    int       `json:"cited_count"`
	Weak          bool      `json:"weak,omitempty"`
	Abstain       bool      `json:"abstain,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type listHistoryOutput struct {
	Entries []historyEntryView `json:"entries"`
}

func (t *mcpTools) listHistory(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in listHistoryInput) (listHistoryOutput, error) {
	if t.history == nil {
		return listHistoryOutput{}, errors.New("history is not available")
	}

	kind := history.Kind(strings.TrimSpace(in.Kind))
	if kind != "" && !history.ValidKind(kind) {
		return listHistoryOutput{}, errors.New("kind must be answer, web, or search")
	}

	limit := orDefault(in.Limit, defaultMCPHistoryLimit)
	if limit < 1 || limit > maxMCPHistoryLimit {
		return listHistoryOutput{}, fmt.Errorf("limit must be between 1 and %d", maxMCPHistoryLimit)
	}

	labID, ok := optionalID(strings.TrimSpace(in.Lab))
	if !ok {
		return listHistoryOutput{}, errors.New("lab must be a valid lab ID")
	}

	ctx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()

	entries, err := t.history.List(ctx, user.ID, history.Filter{
		Query: strings.TrimSpace(in.Query),
		LabID: labID,
		Kind:  kind,
		Limit: limit,
	})
	if err != nil {
		return listHistoryOutput{}, t.historyFailed(err)
	}

	out := listHistoryOutput{Entries: make([]historyEntryView, len(entries))}
	for i, e := range entries {
		labIDs := e.LabIDs
		if labIDs == nil {
			labIDs = []string{}
		}

		out.Entries[i] = historyEntryView{
			ID:            e.ID,
			Kind:          string(e.Kind),
			Query:         e.Query,
			LabIDs:        labIDs,
			AnswerPreview: e.AnswerPreview,
			SourcesCount:  e.SourcesCount,
			CitedCount:    e.CitedCount,
			Weak:          e.Weak,
			Abstain:       e.Abstain,
			CreatedAt:     e.CreatedAt,
		}
	}

	return out, nil
}

type readHistoryInput struct {
	ID string `json:"id" jsonschema:"the history entry's id, from list_history"`
}

func (t *mcpTools) readHistory(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in readHistoryInput) (string, error) {
	if t.history == nil {
		return "", errors.New("history is not available")
	}

	id, ok := parseID(strings.TrimSpace(in.ID))
	if !ok {
		return "", history.ErrNotFound
	}

	ctx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()

	detail, err := t.history.Get(ctx, user.ID, id)
	if err != nil {
		return "", t.historyFailed(err)
	}

	return historyText(detail), nil
}

func (t *mcpTools) historyFailed(err error) error {
	switch {
	case errors.Is(err, history.ErrNotFound), errors.Is(err, history.ErrInvalid):
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("history request timed out")
	default:
		t.logger.Warnw("History request failed", "error", err)
		return errors.New("history request failed")
	}
}

func historyText(d history.Detail) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# %s\n\n", oneLine(d.Query))

	meta := []string{"Kind: " + string(d.Kind)}
	if !d.CreatedAt.IsZero() {
		meta = append(meta, "Saved: "+d.CreatedAt.UTC().Format(time.RFC3339))
	}

	if len(d.LabIDs) > 0 {
		meta = append(meta, "Labs: "+strings.Join(d.LabIDs, ", "))
	}

	if d.Host != "" {
		meta = append(meta, "Site: "+d.Host)
	}

	if d.Mode != "" {
		meta = append(meta, "Mode: "+d.Mode)
	}

	b.WriteString(strings.Join(meta, " | ") + "\n\n")

	if d.Kind == history.KindSearch {
		writeSearchHistory(&b, d)
		return b.String()
	}

	writeAnswerHistory(&b, d)

	return b.String()
}

func writeSearchHistory(b *strings.Builder, d history.Detail) {
	var resp Response
	if len(d.Result) == 0 || json.Unmarshal(d.Result, &resp) != nil {
		if d.AnswerPreview != "" {
			b.WriteString(d.AnswerPreview + "\n")
		} else {
			b.WriteString("No saved search results.\n")
		}

		return
	}

	if len(resp.Results) == 0 {
		b.WriteString("No results.\n")
		return
	}

	b.WriteString("Results:\n")
	for i, r := range resp.Results {
		title := oneLine(r.Title)
		if title == "" {
			title = r.URL
		}

		fmt.Fprintf(b, "%d. %s\n", i+1, mdLink(title, r.URL))
		if snippet := oneLine(r.Snippet); snippet != "" {
			fmt.Fprintf(b, "   %s\n", snippet)
		}
	}
}

func writeAnswerHistory(b *strings.Builder, d history.Detail) {
	var snap verifiedAnswer
	if len(d.Result) == 0 || json.Unmarshal(d.Result, &snap) != nil {
		if d.AnswerPreview != "" {
			b.WriteString(d.AnswerPreview + "\n")
		} else {
			b.WriteString("No saved answer snapshot.\n")
		}

		return
	}

	if text := strings.TrimSpace(snap.Answer); text != "" {
		b.WriteString(text + "\n\n")
	} else if d.AnswerPreview != "" {
		b.WriteString(d.AnswerPreview + "\n\n")
	}

	if snap.Weak || d.Weak {
		b.WriteString("Note: nothing clearly relevant was found, so the sources may not answer the question.\n\n")
	}

	if snap.Verification != nil && snap.Verification.Abstain != nil && snap.Verification.Abstain.Recommend {
		if len(snap.Verification.Abstain.Reasons) > 0 {
			fmt.Fprintf(b, "Note: evidence was insufficient (abstain recommended: %s).\n\n", strings.Join(snap.Verification.Abstain.Reasons, ", "))
		} else {
			b.WriteString("Note: evidence was insufficient (abstain recommended).\n\n")
		}
	} else if d.Abstain {
		b.WriteString("Note: evidence was insufficient (abstain recommended).\n\n")
	}

	if len(snap.Sources) > 0 {
		b.WriteString("Sources:\n")
		for _, s := range snap.Sources {
			from := "shared index"
			switch {
			case slices.Contains(snap.WebPages, s.URL):
				from = "web, read just now"
			case s.InLab:
				from = "lab"
			}

			title := oneLine(s.Title)
			if title == "" {
				title = s.URL
			}

			fmt.Fprintf(b, "[%d] %s <%s> (%s)\n", s.N, title, s.URL, from)
		}

		b.WriteString("\n")
	}

	if snap.Verification != nil {
		b.WriteString(claimSummary(snap.Verification.Claims))
		b.WriteString(conflictSummary(snap.Verification.Conflicts))
	} else {
		b.WriteString("The claims were not checked against their sources.\n")
	}
}

// ---- report_proposals ----

type reportProposalsInput struct {
	Artifact string `json:"artifact" jsonschema:"the report or saved answer id, from get_lab or write_report"`
}

func (t *mcpTools) reportProposals(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in reportProposalsInput) (string, error) {
	if t.artifacts == nil || t.artifacts.service == nil {
		return "", artifacts.ErrUnavailable
	}

	id, ok := parseID(strings.TrimSpace(in.Artifact))
	if !ok {
		return "", t.reportFailed(artifacts.ErrNotFound)
	}

	timeout := t.artifacts.draftTimeout
	if timeout <= 0 {
		timeout = artifactsTimeout
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	report, err := t.artifacts.service.ProposeUpdates(ctx, user.ID, id)
	if err != nil {
		return "", t.reportFailed(err)
	}

	return proposalsText(report), nil
}

func proposalsText(report artifacts.ProposalReport) string {
	var b strings.Builder

	if report.Version > 0 {
		fmt.Fprintf(&b, "# Update proposals for report %s (v%d)\n\n", report.ArtifactID, report.Version)
	} else {
		fmt.Fprintf(&b, "# Update proposals for report %s\n\n", report.ArtifactID)
	}

	if len(report.Proposals) == 0 {
		b.WriteString("No claims have drifted since this version was written.\n")
		return b.String()
	}

	fmt.Fprintf(&b, "Found %s", count(len(report.Proposals), "drifted claim"))
	if report.Model != "" {
		fmt.Fprintf(&b, " (reviewed with %s)", report.Model)
	}

	b.WriteString(".\n")

	for i, p := range report.Proposals {
		heading := fmt.Sprintf("Section %d", p.Section)
		if h := oneLine(p.SectionHeading); h != "" {
			heading += ": " + h
		}

		fmt.Fprintf(&b, "\n## %d. %s [%s]\n", i+1, heading, p.Status)
		fmt.Fprintf(&b, "- Old claim: %q\n", oneLine(p.OldClaim))

		title := oneLine(p.SourceTitle)
		if title == "" {
			title = p.URL
		}

		sourceLine := mdLink(title, p.URL)
		if p.Gone {
			sourceLine += " (removed from index)"
		} else if p.ChangedAt != nil {
			sourceLine += " (changed " + p.ChangedAt.UTC().Format("2006-01-02") + ")"
		}

		fmt.Fprintf(&b, "- Source: %s\n", sourceLine)

		if excerpt := oneLine(p.CurrentExcerpt); excerpt != "" {
			fmt.Fprintf(&b, "- Current excerpt: %q\n", excerpt)
		} else if !p.Gone {
			b.WriteString("- Current excerpt: (unavailable)\n")
		}

		if suggestion := oneLine(p.Suggestion); suggestion != "" {
			fmt.Fprintf(&b, "- Suggested change: %s\n", suggestion)
		}
	}

	return b.String()
}

// ---- set_lab_watch ----

type setLabWatchInput struct {
	Lab        string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	EveryHours int    `json:"every_hours" jsonschema:"refresh interval in hours: 0 to turn off, 24 (daily), 168 (weekly), or 720 (monthly)"`
}

type setLabWatchOutput struct {
	Lab             string `json:"lab"`
	WatchEveryHours int    `json:"watch_every_hours"`
}

func (t *mcpTools) setLabWatch(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in setLabWatchInput) (setLabWatchOutput, error) {
	if t.labs == nil || t.labs.service == nil {
		return setLabWatchOutput{}, errors.New("labs are not available")
	}

	id, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return setLabWatchOutput{}, t.labFailed(labs.ErrNotFound)
	}

	if !labs.ValidWatchHours(in.EveryHours) {
		return setLabWatchOutput{}, t.labFailed(labs.ErrInvalidWatch)
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	if _, err := t.labs.service.SetWatch(ctx, user.ID, id, in.EveryHours); err != nil {
		return setLabWatchOutput{}, t.labFailed(err)
	}

	return setLabWatchOutput{Lab: id, WatchEveryHours: in.EveryHours}, nil
}

// ---- usage_stats ----

type usageStatsInput struct {
	Lab             string `json:"lab,omitempty" jsonschema:"optional lab id, from list_labs, to inspect usage scoped to that lab"`
	PauseBackground *bool  `json:"pause_background,omitempty" jsonschema:"optional: set true to pause background LLM loops (digest, relate) or false to resume them before returning current usage"`
}

func (t *mcpTools) usageStats(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in usageStatsInput) (string, error) {
	if t.usage == nil {
		return "", errors.New("usage tracking is not available on this server")
	}

	var (
		labID   string
		labName string
	)

	if raw := strings.TrimSpace(in.Lab); raw != "" {
		if t.labs == nil || t.labs.service == nil {
			return "", errors.New("labs are not available")
		}

		id, ok := parseID(raw)
		if !ok {
			return "", t.labFailed(labs.ErrNotFound)
		}

		labCtx, cancel := context.WithTimeout(ctx, labsTimeout)
		defer cancel()

		detail, err := t.labs.service.Get(labCtx, user.ID, id)
		if err != nil {
			return "", t.labFailed(err)
		}

		labID, labName = id, detail.Name
	}

	if in.PauseBackground != nil {
		t.usage.SetBackgroundPaused(*in.PauseBackground)
	}

	global := t.usage.Snapshot()
	if labID != "" {
		return labUsageText(labName, t.usage.LabSnapshot(labID), global.BackgroundPaused, global.Limits), nil
	}

	return globalUsageText(global), nil
}

func globalUsageText(snap llm.UsageSnapshot) string {
	var b strings.Builder

	b.WriteString("# LLM Usage\n\n")
	writeUsageStatus(&b, snap.BackgroundPaused, snap.Limits)
	b.WriteString("\n## Totals\n")
	writeUsageTotals(&b, snap.Totals)
	writeUsageByScope(&b, snap.ByScope)

	return b.String()
}

func labUsageText(labName string, snap llm.LabUsageSnapshot, backgroundPaused bool, limits llm.UsageLimits) string {
	var b strings.Builder

	if name := oneLine(labName); name != "" {
		fmt.Fprintf(&b, "# LLM Usage: %s (%s)\n\n", name, snap.LabID)
	} else {
		fmt.Fprintf(&b, "# LLM Usage: %s\n\n", snap.LabID)
	}

	writeUsageStatus(&b, backgroundPaused, limits)
	b.WriteString("\n## Lab totals\n")
	writeUsageTotals(&b, snap.Totals)
	writeUsageByScope(&b, snap.ByScope)

	return b.String()
}

func writeUsageStatus(b *strings.Builder, backgroundPaused bool, limits llm.UsageLimits) {
	status := "active"
	if backgroundPaused {
		status = "paused"
	}

	fmt.Fprintf(b, "Background LLM loops: %s\n", status)
	b.WriteString("Budget limits:\n")

	if limits.MaxCallsPerHour > 0 {
		fmt.Fprintf(b, "- Hourly calls: %d / %d\n", limits.CallsLastHour, limits.MaxCallsPerHour)
	} else {
		fmt.Fprintf(b, "- Hourly calls: %d (unlimited)\n", limits.CallsLastHour)
	}

	if limits.MaxTokensPerDay > 0 {
		fmt.Fprintf(b, "- Daily tokens: %d / %d\n", limits.TokensLastDay, limits.MaxTokensPerDay)
	} else {
		fmt.Fprintf(b, "- Daily tokens: %d (unlimited)\n", limits.TokensLastDay)
	}
}

func writeUsageTotals(b *strings.Builder, st llm.UsageStats) {
	if st.Errors > 0 {
		fmt.Fprintf(b, "- Calls: %d (%d errors)\n", st.Calls, st.Errors)
	} else {
		fmt.Fprintf(b, "- Calls: %d\n", st.Calls)
	}

	fmt.Fprintf(b, "- Tokens: %d prompt, %d completion, %d cached", st.PromptTokens, st.CompletionTokens, st.CachedTokens)
	if st.EstimatedTokens > 0 {
		fmt.Fprintf(b, ", %d estimated", st.EstimatedTokens)
	}

	b.WriteString("\n")

	if st.TotalDurationMs > 0 {
		fmt.Fprintf(b, "- Duration: %d ms\n", st.TotalDurationMs)
	}
}

func writeUsageByScope(b *strings.Builder, byScope map[string]llm.UsageStats) {
	if len(byScope) == 0 {
		return
	}

	scopes := make([]string, 0, len(byScope))
	for k := range byScope {
		scopes = append(scopes, k)
	}

	slices.Sort(scopes)

	b.WriteString("\n## By scope\n")
	for _, scope := range scopes {
		st := byScope[scope]
		fmt.Fprintf(b, "- %s: %s", scope, callCount(st.Calls))
		if st.Errors > 0 {
			fmt.Fprintf(b, " (%d errors)", st.Errors)
		}

		fmt.Fprintf(b, " | %d prompt, %d completion, %d cached", st.PromptTokens, st.CompletionTokens, st.CachedTokens)
		if st.EstimatedTokens > 0 {
			fmt.Fprintf(b, ", %d estimated", st.EstimatedTokens)
		}

		b.WriteString("\n")
	}
}

func callCount(n int64) string {
	if n == 1 {
		return "1 call"
	}

	return fmt.Sprintf("%d calls", n)
}
