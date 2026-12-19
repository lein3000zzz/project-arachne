package searchapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/facts"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"
	"web-crawler/internal/matrices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultMCPLongTimeout = 2 * time.Minute
	maxGraphClaimsShown   = 50
)

const (
	graphFocusAll           = "all"
	graphFocusContested     = "contested"
	graphFocusEchoChambers  = "echo_chambers"
	graphFocusSingleSource  = "single_source"
	graphFocusCrossLanguage = "cross_language"
	graphFocusZombies       = "zombies"
)

// ---- evidence_graph ----

type evidenceGraphInput struct {
	Lab   string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Focus string `json:"focus,omitempty" jsonschema:"subset to inspect: all (default), contested, echo_chambers, single_source, cross_language, or zombies"`
}

func (t *mcpTools) evidenceGraph(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in evidenceGraphInput) (string, error) {
	if t.facts == nil {
		return "", errors.New("facts are not kept on this server")
	}

	focus := strings.ToLower(strings.TrimSpace(in.Focus))
	if focus == "" {
		focus = graphFocusAll
	}

	switch focus {
	case graphFocusAll, graphFocusContested, graphFocusEchoChambers, graphFocusSingleSource, graphFocusCrossLanguage, graphFocusZombies:
	default:
		return "", errors.New("focus must be all, contested, echo_chambers, single_source, cross_language, or zombies")
	}

	labID, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return "", t.labFailed(labs.ErrNotFound)
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	g, err := t.facts.EvidenceGraph(ctx, user.ID, labID)
	if err != nil {
		switch {
		case errors.Is(err, labs.ErrNotFound):
			return "", t.labFailed(err)
		case errors.Is(err, context.DeadlineExceeded):
			return "", errors.New("evidence graph timed out")
		case errors.Is(err, context.Canceled):
			return "", err
		default:
			t.logger.Errorw("Failed to read evidence graph", "lab", labID, "error", err)
			return "", errors.New("the lab's evidence graph could not be read")
		}
	}

	return evidenceGraphText(g, focus), nil
}

func evidenceGraphText(g facts.EvidenceGraph, focus string) string {
	var b strings.Builder

	b.WriteString("# Evidence graph\n\n")

	if g.Pages > 0 || g.Digested > 0 || g.Waiting > 0 {
		fmt.Fprintf(&b, "Digested: %d of %d pages", g.Digested, g.Pages)
		if g.Waiting > 0 {
			fmt.Fprintf(&b, " (%d waiting)", g.Waiting)
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "Claims: %d | Sources: %d | Contradictions: %d | Copy clusters: %d | Echo chambers: %d | Single-source: %d | Cross-language: %d | Zombie claims: %d\n",
		g.Stats.Claims, g.Stats.Sources, g.Stats.ContradictEdges, g.Stats.CopyClusters,
		g.Stats.EchoChambers, g.Stats.SingleSource, g.Stats.CrossLanguage, g.Stats.ZombieClaims)

	claimByID := make(map[string]facts.GraphClaim, len(g.Claims))
	for _, c := range g.Claims {
		claimByID[c.ID] = c
	}

	sourceByURL := make(map[string]facts.GraphSource, len(g.Sources))
	for _, s := range g.Sources {
		sourceByURL[s.URL] = s
	}

	contradicts := map[string][]string{}
	supportedBy := map[string][]string{}

	for _, e := range g.Edges {
		switch e.Kind {
		case facts.EdgeContradicts:
			if !slices.Contains(contradicts[e.From], e.To) {
				contradicts[e.From] = append(contradicts[e.From], e.To)
			}
			if !slices.Contains(contradicts[e.To], e.From) {
				contradicts[e.To] = append(contradicts[e.To], e.From)
			}
		case facts.EdgeSupports:
			if !slices.Contains(supportedBy[e.To], e.From) {
				supportedBy[e.To] = append(supportedBy[e.To], e.From)
			}
		}
	}

	clusters := graphCopyClusters(g.Sources)

	if focus == graphFocusZombies {
		writeZombieSection(&b, g.Zombies, true)
		return b.String()
	}

	var (
		heading  string
		emptyMsg string
		filtered []facts.GraphClaim
	)

	switch focus {
	case graphFocusContested:
		heading, emptyMsg = "Contested claims", "No contested claims found."
		for _, c := range g.Claims {
			if c.Contested {
				filtered = append(filtered, c)
			}
		}
	case graphFocusEchoChambers:
		heading, emptyMsg = "Echo-chamber claims", "No echo-chamber claims or copy clusters found."
		for _, c := range g.Claims {
			if c.EchoChamber {
				filtered = append(filtered, c)
			}
		}
	case graphFocusSingleSource:
		heading, emptyMsg = "Single-source claims", "No single-source claims found."
		for _, c := range g.Claims {
			if c.SingleSource {
				filtered = append(filtered, c)
			}
		}
	case graphFocusCrossLanguage:
		heading, emptyMsg = "Cross-language claims", "No cross-language claims found."
		for _, c := range g.Claims {
			if c.CrossLanguage {
				filtered = append(filtered, c)
			}
		}
	default:
		heading, emptyMsg = "Claims", "No digested claims in this lab yet."
		filtered = g.Claims
	}

	if focus == graphFocusAll && len(filtered) == 0 && len(clusters) == 0 && len(g.Zombies) == 0 {
		b.WriteString("\n" + emptyMsg + "\n")
		return b.String()
	}

	if focus == graphFocusEchoChambers && len(filtered) == 0 && len(clusters) == 0 {
		b.WriteString("\n" + emptyMsg + "\n")
		return b.String()
	}

	if len(filtered) > 0 {
		fmt.Fprintf(&b, "\n## %s (%d)\n", heading, len(filtered))

		shown := filtered
		if len(shown) > maxGraphClaimsShown {
			shown = shown[:maxGraphClaimsShown]
		}

		for i, c := range shown {
			writeGraphClaim(&b, i+1, c, claimByID, contradicts[c.ID], supportedBy[c.ID], sourceByURL)
		}

		if extra := len(filtered) - len(shown); extra > 0 {
			fmt.Fprintf(&b, "\n...and %d more claims.\n", extra)
		}
	} else if focus != graphFocusAll && focus != graphFocusEchoChambers {
		b.WriteString("\n" + emptyMsg + "\n")
	}

	if (focus == graphFocusAll || focus == graphFocusEchoChambers) && len(clusters) > 0 {
		fmt.Fprintf(&b, "\n## Copy clusters (%d)\n", len(clusters))
		for i, members := range clusters {
			links := make([]string, len(members))
			for j, src := range members {
				title := oneLine(src.Title)
				if title == "" {
					title = src.URL
				}
				link := mdLink(title, src.URL)
				if src.Published != nil {
					link += " (" + src.Published.UTC().Format(time.DateOnly) + ")"
				}
				links[j] = link
			}
			fmt.Fprintf(&b, "- Cluster %d (%d pages): %s\n", i+1, len(members), strings.Join(links, ", "))
		}
	}

	if focus == graphFocusAll && len(g.Zombies) > 0 {
		writeZombieSection(&b, g.Zombies, false)
	}

	return b.String()
}

func graphCopyClusters(sources []facts.GraphSource) [][]facts.GraphSource {
	byCluster := map[int][]facts.GraphSource{}
	var order []int

	for _, s := range sources {
		if s.ClusterSize <= 1 {
			continue
		}
		if _, exists := byCluster[s.Cluster]; !exists {
			order = append(order, s.Cluster)
		}
		byCluster[s.Cluster] = append(byCluster[s.Cluster], s)
	}

	slices.Sort(order)

	out := make([][]facts.GraphSource, 0, len(order))
	for _, cid := range order {
		if members := byCluster[cid]; len(members) > 0 {
			out = append(out, members)
		}
	}

	return out
}

func writeGraphClaim(b *strings.Builder, idx int, c facts.GraphClaim, claimByID map[string]facts.GraphClaim, oppIDs []string, supportURLs []string, sourceByURL map[string]facts.GraphSource) {
	fmt.Fprintf(b, "\n%d. %s", idx, oneLine(c.Claim))

	var tags []string
	if c.Agree > 0 || c.Pages > 0 {
		if c.Pages > c.Agree && c.Agree > 0 {
			tags = append(tags, fmt.Sprintf("%d independent, %d pages", c.Agree, c.Pages))
		} else if c.Agree > 0 {
			tags = append(tags, count(c.Agree, "independent text"))
		} else {
			tags = append(tags, count(c.Pages, "page"))
		}
	}

	if c.Contested {
		tags = append(tags, "contested")
	}
	if c.EchoChamber {
		tags = append(tags, "echo chamber")
	}
	if c.SingleSource {
		tags = append(tags, "single-source")
	}
	if c.CrossLanguage {
		if len(c.Languages) > 0 {
			tags = append(tags, "cross-language: "+strings.Join(c.Languages, "+"))
		} else {
			tags = append(tags, "cross-language")
		}
	}
	if c.Stale {
		tags = append(tags, "stale")
	}

	if len(tags) > 0 {
		fmt.Fprintf(b, " (%s)", strings.Join(tags, "; "))
	}
	b.WriteByte('\n')

	if len(c.Statements) > 0 {
		for _, s := range c.Statements {
			title := oneLine(s.Title)
			if title == "" {
				title = s.URL
			}
			link := mdLink(title, s.URL)
			if s.Published != nil {
				link += " (" + s.Published.UTC().Format(time.DateOnly) + ")"
			}

			if q := oneLine(s.Quote); q != "" {
				fmt.Fprintf(b, "   - %q — %s\n", q, link)
			} else {
				fmt.Fprintf(b, "   - %s\n", link)
			}
		}
	} else {
		for _, u := range supportURLs {
			title := u
			if src, ok := sourceByURL[u]; ok && oneLine(src.Title) != "" {
				title = oneLine(src.Title)
			}
			fmt.Fprintf(b, "   - %s\n", mdLink(title, u))
		}
	}

	for _, oppID := range oppIDs {
		if opp, ok := claimByID[oppID]; ok {
			fmt.Fprintf(b, "   - Contradicts: %s\n", oneLine(opp.Claim))
		}
	}
}

func writeZombieSection(b *strings.Builder, zombies []facts.ZombieClaim, sayEmpty bool) {
	if len(zombies) == 0 {
		if sayEmpty {
			b.WriteString("\nNo zombie claims found.\n")
		}
		return
	}

	fmt.Fprintf(b, "\n## Zombie claims (%d)\n", len(zombies))
	for _, z := range zombies {
		fmt.Fprintf(b, "- **%s**\n", oneLine(z.Claim))

		title := oneLine(z.EchoTitle)
		if title == "" {
			title = z.EchoURL
		}

		echoLine := "  - Echoed by " + mdLink(title, z.EchoURL)
		if z.EchoDate != nil {
			echoLine += " (" + z.EchoDate.UTC().Format(time.DateOnly) + ")"
		}
		if z.OriginDate != nil {
			echoLine += ", originated " + z.OriginDate.UTC().Format(time.DateOnly)
		}
		b.WriteString(echoLine + "\n")

		contraLine := "  - Contested by: " + oneLine(z.ContestedBy)
		if z.ContestedDate != nil {
			contraLine += " (" + z.ContestedDate.UTC().Format(time.DateOnly) + ")"
		}
		b.WriteString(contraLine + "\n")
	}
}

// ---- hypotheses ----

type listHypothesesInput struct {
	Lab string `json:"lab" jsonschema:"the lab's id, from list_labs"`
}

type hypothesisHealthView struct {
	SupportingTexts        int  `json:"supporting_texts"`
	ChallengingTexts       int  `json:"challenging_texts"`
	NuancingTexts          int  `json:"nuancing_texts"`
	FactsChecked           int  `json:"facts_checked"`
	CrossLanguageSupport   bool `json:"cross_language_support,omitempty"`
	CrossLanguageChallenge bool `json:"cross_language_challenge,omitempty"`
}

type hypothesisView struct {
	ID          string                `json:"id"`
	Statement   string                `json:"statement"`
	Notes       string                `json:"notes"`
	Status      string                `json:"status"`
	EvaluatedAt *time.Time            `json:"evaluated_at,omitempty"`
	Health      *hypothesisHealthView `json:"health,omitempty"`
}

type listHypothesesOutput struct {
	Hypotheses []hypothesisView `json:"hypotheses"`
}

func (t *mcpTools) listHypotheses(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in listHypothesesInput) (listHypothesesOutput, error) {
	if t.hypotheses == nil || t.hypotheses.service == nil {
		return listHypothesesOutput{}, errors.New("hypotheses are not available")
	}

	labID, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return listHypothesesOutput{}, t.hypothesisFailed(labs.ErrNotFound)
	}

	ctx, cancel := context.WithTimeout(ctx, hypothesesTimeout)
	defer cancel()

	list, err := t.hypotheses.service.List(ctx, user.ID, labID)
	if err != nil {
		return listHypothesesOutput{}, t.hypothesisFailed(err)
	}

	out := listHypothesesOutput{Hypotheses: make([]hypothesisView, len(list))}
	for i, h := range list {
		v := hypothesisView{
			ID:          h.ID,
			Statement:   h.Statement,
			Notes:       h.Notes,
			Status:      h.Status,
			EvaluatedAt: h.EvaluatedAt,
		}
		if h.Dossier != nil {
			v.Health = &hypothesisHealthView{
				SupportingTexts:        h.Dossier.Health.SupportingTexts,
				ChallengingTexts:       h.Dossier.Health.ChallengingTexts,
				NuancingTexts:          h.Dossier.Health.NuancingTexts,
				FactsChecked:           h.Dossier.Health.FactsChecked,
				CrossLanguageSupport:   h.Dossier.Health.CrossLanguageSupport,
				CrossLanguageChallenge: h.Dossier.Health.CrossLanguageChallenge,
			}
		}
		out.Hypotheses[i] = v
	}

	return out, nil
}

type createHypothesisInput struct {
	Lab       string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Statement string `json:"statement" jsonschema:"the hypothesis statement to test (max 600 characters)"`
	Notes     string `json:"notes,omitempty" jsonschema:"optional working notes or scope details"`
}

type createHypothesisOutput struct {
	ID        string `json:"id"`
	Statement string `json:"statement"`
	Status    string `json:"status"`
}

func (t *mcpTools) createHypothesis(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in createHypothesisInput) (createHypothesisOutput, error) {
	if t.hypotheses == nil || t.hypotheses.service == nil {
		return createHypothesisOutput{}, errors.New("hypotheses are not available")
	}

	labID, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return createHypothesisOutput{}, t.hypothesisFailed(labs.ErrNotFound)
	}

	statement := strings.TrimSpace(in.Statement)
	if statement == "" {
		return createHypothesisOutput{}, errors.New("statement is required")
	}

	ctx, cancel := context.WithTimeout(ctx, hypothesesTimeout)
	defer cancel()

	created, err := t.hypotheses.service.Create(ctx, user.ID, labID, statement, strings.TrimSpace(in.Notes))
	if err != nil {
		return createHypothesisOutput{}, t.hypothesisFailed(err)
	}

	return createHypothesisOutput{
		ID:        created.ID,
		Statement: created.Statement,
		Status:    created.Status,
	}, nil
}

type evaluateHypothesisInput struct {
	Lab        string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Hypothesis string `json:"hypothesis" jsonschema:"the hypothesis id, from list_hypotheses or create_hypothesis"`
}

func (t *mcpTools) evaluateHypothesis(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in evaluateHypothesisInput) (string, error) {
	if t.hypotheses == nil || t.hypotheses.service == nil {
		return "", errors.New("hypotheses are not available")
	}

	labID, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return "", t.hypothesisFailed(labs.ErrNotFound)
	}

	hypID, ok := parseID(strings.TrimSpace(in.Hypothesis))
	if !ok {
		return "", t.hypothesisFailed(hypotheses.ErrNotFound)
	}

	timeout := t.hypotheses.evalTimeout
	if timeout <= 0 {
		timeout = defaultMCPLongTimeout
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if t.hypotheses.turns != nil {
		defer t.hypotheses.turns.Hold(ctx)()
	}

	updated, err := t.hypotheses.service.Evaluate(ctx, user.ID, labID, hypID)
	if err != nil {
		return "", t.hypothesisFailed(err)
	}

	return hypotheses.RenderMarkdown(updated), nil
}

func (t *mcpTools) hypothesisFailed(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}

	_, message := t.hypotheses.failure(err)
	return errors.New(message)
}

// ---- evidence matrices ----

type listMatricesInput struct {
	Lab string `json:"lab" jsonschema:"the lab's id, from list_labs"`
}

type matrixSummary struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Status       string    `json:"status"`
	ColumnsCount int       `json:"columns_count"`
	RowsCount    int       `json:"rows_count"`
	CreatedAt    time.Time `json:"created_at"`
}

type listMatricesOutput struct {
	Matrices []matrixSummary `json:"matrices"`
}

func (t *mcpTools) listMatrices(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in listMatricesInput) (listMatricesOutput, error) {
	if t.matrices == nil || t.matrices.service == nil {
		return listMatricesOutput{}, errors.New("evidence matrices are not available")
	}

	labID, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return listMatricesOutput{}, t.matrixFailed(labs.ErrNotFound)
	}

	ctx, cancel := context.WithTimeout(ctx, matricesTimeout)
	defer cancel()

	list, err := t.matrices.service.List(ctx, user.ID, labID)
	if err != nil {
		return listMatricesOutput{}, t.matrixFailed(err)
	}

	out := listMatricesOutput{Matrices: make([]matrixSummary, len(list))}
	for i, m := range list {
		out.Matrices[i] = matrixSummary{
			ID:           m.ID,
			Title:        m.Title,
			Status:       m.Status,
			ColumnsCount: len(m.Columns),
			RowsCount:    len(m.Rows),
			CreatedAt:    m.CreatedAt,
		}
	}

	return out, nil
}

// matrixColumnInput marks key optional in the MCP JSON schema because
// matrices.Service.Build derives keys from column names when omitted.
type matrixColumnInput struct {
	Key         string `json:"key,omitempty" jsonschema:"optional short column key; derived from name if omitted"`
	Name        string `json:"name" jsonschema:"the column's display name"`
	Description string `json:"description,omitempty" jsonschema:"optional guidance on what to extract for this column"`
}

type buildMatrixInput struct {
	Lab     string              `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Title   string              `json:"title,omitempty" jsonschema:"optional matrix title; derived from prompt or lab name if omitted"`
	Prompt  string              `json:"prompt,omitempty" jsonschema:"optional comparison question or extraction instructions"`
	Columns []matrixColumnInput `json:"columns,omitempty" jsonschema:"columns to extract (1 to 6); suggested automatically from the lab and prompt when omitted"`
}

type buildMatrixOutput struct {
	ID      string            `json:"id"`
	Title   string            `json:"title"`
	Status  string            `json:"status"`
	Columns []matrices.Column `json:"columns"`
}

func (t *mcpTools) buildMatrix(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in buildMatrixInput) (buildMatrixOutput, error) {
	if t.matrices == nil || t.matrices.service == nil {
		return buildMatrixOutput{}, errors.New("evidence matrices are not available")
	}

	labID, ok := parseID(strings.TrimSpace(in.Lab))
	if !ok {
		return buildMatrixOutput{}, t.matrixFailed(labs.ErrNotFound)
	}

	var cols []matrices.Column
	if len(in.Columns) == 0 {
		suggestTimeout := t.matrices.suggestTimeout
		if suggestTimeout <= 0 {
			suggestTimeout = defaultMCPLongTimeout
		}

		suggestCtx, cancelSuggest := context.WithTimeout(ctx, suggestTimeout)
		defer cancelSuggest()

		suggested, err := t.matrices.service.SuggestColumns(suggestCtx, user.ID, labID, in.Prompt)
		if err != nil {
			return buildMatrixOutput{}, t.matrixFailed(err)
		}

		cols = suggested
	} else {
		cols = make([]matrices.Column, len(in.Columns))
		for i, c := range in.Columns {
			cols[i] = matrices.Column{Key: c.Key, Name: c.Name, Description: c.Description}
		}
	}

	buildCtx, cancelBuild := context.WithTimeout(ctx, matricesTimeout)
	defer cancelBuild()

	m, err := t.matrices.service.Build(buildCtx, user.ID, labID, in.Title, in.Prompt, cols)
	if err != nil {
		return buildMatrixOutput{}, t.matrixFailed(err)
	}

	outCols := m.Columns
	if outCols == nil {
		outCols = []matrices.Column{}
	}

	return buildMatrixOutput{
		ID:      m.ID,
		Title:   m.Title,
		Status:  m.Status,
		Columns: outCols,
	}, nil
}

type readMatrixInput struct {
	Matrix string `json:"matrix" jsonschema:"the matrix id, from list_matrices or build_matrix"`
	Format string `json:"format,omitempty" jsonschema:"output format: md (default), csv, or tex"`
}

func (t *mcpTools) readMatrix(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in readMatrixInput) (string, error) {
	if t.matrices == nil || t.matrices.service == nil {
		return "", errors.New("evidence matrices are not available")
	}

	format := strings.ToLower(strings.TrimSpace(in.Format))
	if format == "" {
		format = "md"
	}

	switch format {
	case "md", "csv", "tex":
	default:
		return "", errors.New("format must be md, csv, or tex")
	}

	id, ok := parseID(strings.TrimSpace(in.Matrix))
	if !ok {
		return "", t.matrixFailed(matrices.ErrNotFound)
	}

	ctx, cancel := context.WithTimeout(ctx, matricesTimeout)
	defer cancel()

	m, err := t.matrices.service.Get(ctx, user.ID, id)
	if err != nil {
		return "", t.matrixFailed(err)
	}

	title := oneLine(m.Title)
	if title == "" {
		title = "Evidence Matrix"
	}

	switch m.Status {
	case matrices.StatusRunning:
		return fmt.Sprintf("Matrix %q (%s) is still being built (%s, %s extracted so far). Read it again later.\n",
			title, m.ID, count(len(m.Columns), "column"), count(len(m.Rows), "row")), nil
	case matrices.StatusFailed:
		msg := oneLine(m.Error)
		if msg == "" {
			msg = "unknown error"
		}
		return fmt.Sprintf("Matrix %q (%s) failed: %s\n", title, m.ID, msg), nil
	default:
		switch format {
		case "csv":
			return matrices.ExportCSV(m), nil
		case "tex":
			return matrices.ExportLaTeX(m), nil
		default:
			return matrices.ExportMarkdown(m), nil
		}
	}
}

func (t *mcpTools) matrixFailed(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}

	_, message := t.matrices.failure(err)
	return errors.New(message)
}
