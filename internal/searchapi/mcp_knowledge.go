package searchapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"web-crawler/internal/auth"
	"web-crawler/internal/brain"
	"web-crawler/internal/knowledge"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxMCPConceptSummaryItems = 50
	maxMCPIdeasNodesShown     = 60
	maxMCPIdeasEdgesShown     = 60
)

// ---- knowledge_concepts ----

type knowledgeConceptsInput struct {
	Action           string   `json:"action" jsonschema:"concept action: list, get, create, update, delete, bootstrap, or crystallize"`
	ConceptID        string   `json:"concept_id,omitempty" jsonschema:"concept UUID (required for get, update, delete)"`
	TopicID          string   `json:"topic_id,omitempty" jsonschema:"optional topic UUID filter for list or scope for bootstrap"`
	Kind             string   `json:"kind,omitempty" jsonschema:"concept kind: concept, mechanism, question, thesis, or user_note"`
	Authorship       string   `json:"authorship,omitempty" jsonschema:"list: filter by verified, agent_verified, or user_note; create: agent_verified (default) or user_note, as only the server assigns verified"`
	Status           string   `json:"status,omitempty" jsonschema:"epistemic status: consensus, contested, thin, open, or personal"`
	Query            string   `json:"query,omitempty" jsonschema:"text filter for action=list"`
	Limit            int      `json:"limit,omitempty" jsonschema:"max concepts to return for action=list (1-500)"`
	Title            *string  `json:"title,omitempty" jsonschema:"concept title (required for create; optional for update)"`
	Slug             string   `json:"slug,omitempty" jsonschema:"optional URL-safe slug for action=create"`
	Summary          *string  `json:"summary,omitempty" jsonschema:"concise summary for create or update"`
	BodyMarkdown     *string  `json:"body_markdown,omitempty" jsonschema:"markdown body or personal note content for create or update"`
	OpenQuestions    []string `json:"open_questions,omitempty" jsonschema:"open questions attached to the concept"`
	Tags             []string `json:"tags,omitempty" jsonschema:"tags attached to the concept"`
	SourceURLs       []string `json:"source_urls,omitempty" jsonschema:"grounding source URLs, already indexed in one of your topics (required unless fact_ids are given, or for user_note and question)"`
	FactIDs          []string `json:"fact_ids,omitempty" jsonschema:"grounding fact IDs from the fact ledger"`
	TopicIDs         []string `json:"topic_ids,omitempty" jsonschema:"topic/theme UUIDs this concept belongs to"`
	IndependentTexts *int     `json:"independent_texts,omitempty" jsonschema:"ignored: the server counts independent supporting texts itself"`
	Contested        *bool    `json:"contested,omitempty" jsonschema:"whether active contradictions exist on this concept"`
	DriverName       string   `json:"driver_name,omitempty" jsonschema:"optional agent driver name stamped on create"`
	Model            string   `json:"model,omitempty" jsonschema:"optional model identifier stamped on create"`
	ThreadID         string   `json:"thread_id,omitempty" jsonschema:"research thread UUID (required for action=crystallize)"`
	TurnID           string   `json:"turn_id,omitempty" jsonschema:"research thread turn UUID (required for action=crystallize)"`
}

func (t *mcpTools) knowledgeConcepts(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in knowledgeConceptsInput) (string, error) {
	if t.knowledge == nil || t.knowledge.service == nil {
		return "", errors.New("knowledge graph is not available on this server")
	}

	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "list":
		if in.Limit < 0 || in.Limit > maxKnowledgeListLimit {
			return "", fmt.Errorf("limit must be between 1 and %d", maxKnowledgeListLimit)
		}
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		concepts, err := t.knowledge.service.ListConcepts(runCtx, user.ID, knowledge.ListFilter{
			TopicID:    strings.TrimSpace(in.TopicID),
			Kind:       strings.TrimSpace(in.Kind),
			Authorship: strings.TrimSpace(in.Authorship),
			Status:     strings.TrimSpace(in.Status),
			Query:      strings.TrimSpace(in.Query),
			Limit:      in.Limit,
		})
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatConceptList(concepts), nil

	case "get":
		id := strings.TrimSpace(in.ConceptID)
		if id == "" {
			return "", errors.New("concept_id is required for action get")
		}
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		detail, err := t.knowledge.service.GetConceptDetail(runCtx, user.ID, id)
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatConceptDetail(detail), nil

	case "create":
		title := ""
		if in.Title != nil {
			title = strings.TrimSpace(*in.Title)
		}
		if title == "" {
			return "", errors.New("title is required for action create")
		}
		ci := knowledge.ConceptInput{
			Slug:          strings.TrimSpace(in.Slug),
			Title:         title,
			Kind:          strings.TrimSpace(in.Kind),
			Authorship:    strings.TrimSpace(in.Authorship),
			OpenQuestions: in.OpenQuestions,
			Tags:          in.Tags,
			SourceURLs:    in.SourceURLs,
			FactIDs:       in.FactIDs,
			TopicIDs:      in.TopicIDs,
			DriverName:    strings.TrimSpace(in.DriverName),
			Model:         strings.TrimSpace(in.Model),
			ByAgent:       true,
		}
		if in.Summary != nil {
			ci.Summary = *in.Summary
		}
		if in.BodyMarkdown != nil {
			ci.BodyMarkdown = *in.BodyMarkdown
		}
		if status := strings.TrimSpace(in.Status); status != "" {
			ci.EpistemicStatus = status
		}
		if in.Contested != nil {
			ci.Contested = *in.Contested
		}

		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		created, err := t.knowledge.service.CreateConcept(runCtx, user.ID, knowledge.SanitizeConceptInput(ci))
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatConceptSaved("Concept Created", created), nil

	case "update":
		id := strings.TrimSpace(in.ConceptID)
		if id == "" {
			return "", errors.New("concept_id is required for action update")
		}
		upd := knowledge.ConceptUpdate{
			Title:        in.Title,
			Summary:      in.Summary,
			BodyMarkdown: in.BodyMarkdown,
			Contested:    in.Contested,
			ByAgent:      true,
		}
		if k := strings.TrimSpace(in.Kind); k != "" {
			upd.Kind = &k
		}
		if st := strings.TrimSpace(in.Status); st != "" {
			upd.EpistemicStatus = &st
		}
		if in.OpenQuestions != nil {
			oq := in.OpenQuestions
			upd.OpenQuestions = &oq
		}
		if in.Tags != nil {
			tags := in.Tags
			upd.Tags = &tags
		}
		if in.SourceURLs != nil {
			srcs := in.SourceURLs
			upd.SourceURLs = &srcs
		}
		if in.FactIDs != nil {
			fids := in.FactIDs
			upd.FactIDs = &fids
		}
		if in.TopicIDs != nil {
			tids := in.TopicIDs
			upd.TopicIDs = &tids
		}

		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		updated, err := t.knowledge.service.UpdateConcept(runCtx, user.ID, id, upd)
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatConceptSaved("Concept Updated", updated), nil

	case "delete":
		id := strings.TrimSpace(in.ConceptID)
		if id == "" {
			return "", errors.New("concept_id is required for action delete")
		}
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		if err := t.knowledge.service.DeleteConcept(runCtx, user.ID, id); err != nil {
			return "", t.knowledgeFailed(err)
		}
		return fmt.Sprintf("# Concept Deleted\n\n- Concept ID: `%s`\n", id), nil

	case "bootstrap":
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.bootstrapTimeout())
		defer cancel()

		res, err := t.knowledge.service.BootstrapFromFacts(runCtx, user.ID, strings.TrimSpace(in.TopicID))
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatBootstrapResult(res), nil

	case "crystallize":
		threadID := strings.TrimSpace(in.ThreadID)
		turnID := strings.TrimSpace(in.TurnID)
		if threadID == "" || turnID == "" {
			return "", errors.New("thread_id and turn_id are required for action crystallize")
		}
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		created, err := t.knowledge.service.CrystallizeTurn(runCtx, user.ID, threadID, turnID)
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatConceptSaved("Turn Crystallized into Concept", created), nil

	default:
		return "", errors.New("action must be list, get, create, update, delete, bootstrap, or crystallize")
	}
}

// ---- knowledge_graph ----

type knowledgeGraphInput struct {
	Action        string  `json:"action" jsonschema:"graph action: overview, ideas, hidden, questions, path, link, or unlink"`
	Limit         int     `json:"limit,omitempty" jsonschema:"max items to return for action=hidden or action=questions (1-100)"`
	TopicID       string  `json:"topic_id,omitempty" jsonschema:"optional topic/lab UUID filter for action=questions"`
	Status        string  `json:"status,omitempty" jsonschema:"question status for action=questions: open (default), resolved, dismissed, or all"`
	FromConceptID string  `json:"from_concept_id,omitempty" jsonschema:"starting concept UUID (required for path and link)"`
	ToConceptID   string  `json:"to_concept_id,omitempty" jsonschema:"target concept UUID (required for path and link)"`
	Relation      string  `json:"relation,omitempty" jsonschema:"typed relation for action=link: part_of, causes, enables, contrasts_with, refutes, depends_on, evolves_from, answers (proposed until the user accepts it), relates_to, or supports"`
	Rationale     string  `json:"rationale,omitempty" jsonschema:"optional rationale for action=link"`
	Authorship    string  `json:"authorship,omitempty" jsonschema:"optional authorship for action=link: user_note (default), or agent_verified when both concepts are grounded"`
	Confidence    float32 `json:"confidence,omitempty" jsonschema:"optional confidence in (0, 1] for action=link"`
	EdgeID        string  `json:"edge_id,omitempty" jsonschema:"edge UUID to remove (required for action=unlink)"`
}

func (t *mcpTools) knowledgeGraph(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in knowledgeGraphInput) (string, error) {
	if t.knowledge == nil || t.knowledge.service == nil {
		return "", errors.New("knowledge graph is not available on this server")
	}

	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "overview":
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		ov, err := t.knowledge.service.BuildOverview(runCtx, user.ID)
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatKnowledgeOverview(ov), nil

	case "ideas":
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		graph, err := t.knowledge.service.BuildIdeasGraph(runCtx, user.ID)
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatIdeasGraph(graph), nil

	case "hidden":
		if in.Limit < 0 || in.Limit > maxKnowledgeHiddenBridges {
			return "", fmt.Errorf("limit must be between 1 and %d", maxKnowledgeHiddenBridges)
		}
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		bridges, err := t.knowledge.service.HiddenBridges(runCtx, user.ID, in.Limit)
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatHiddenBridges(bridges), nil

	case "questions":
		if t.knowledge.questions == nil {
			return "", errors.New("the question ledger is not available on this server")
		}
		if in.Limit < 0 || in.Limit > maxKnowledgeHiddenBridges {
			return "", fmt.Errorf("limit must be between 1 and %d", maxKnowledgeHiddenBridges)
		}
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		ledger, err := t.knowledge.questions.QuestionLedger(runCtx, user.ID, knowledge.LedgerFilter{
			TopicID: in.TopicID, Status: in.Status, Limit: cmp.Or(in.Limit, maxMCPConceptSummaryItems),
		})
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatQuestionLedger(ledger), nil

	case "path":
		fromID := strings.TrimSpace(in.FromConceptID)
		toID := strings.TrimSpace(in.ToConceptID)
		if fromID == "" || toID == "" {
			return "", errors.New("from_concept_id and to_concept_id are required for action path")
		}
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		path, err := t.knowledge.service.FindPath(runCtx, user.ID, fromID, toID)
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return formatPathResult(path), nil

	case "link":
		fromID := strings.TrimSpace(in.FromConceptID)
		toID := strings.TrimSpace(in.ToConceptID)
		rel := strings.TrimSpace(in.Relation)
		if fromID == "" || toID == "" || rel == "" {
			return "", errors.New("from_concept_id, to_concept_id, and relation are required for action link")
		}
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		edge, err := t.knowledge.service.CreateEdge(runCtx, user.ID, knowledge.SanitizeEdgeInput(knowledge.EdgeInput{
			FromConceptID: fromID,
			ToConceptID:   toID,
			Relation:      rel,
			Rationale:     strings.TrimSpace(in.Rationale),
			Authorship:    strings.TrimSpace(in.Authorship),
			Confidence:    in.Confidence,
			ByAgent:       true,
		}))
		if err != nil {
			return "", t.knowledgeFailed(err)
		}
		return fmt.Sprintf("# Knowledge Edge Linked\n\n- Edge ID: `%s`\n- From: `%s`\n- Relation: `%s`\n- To: `%s`\n- Authorship: `%s`\n",
			edge.ID, edge.FromConceptID, edge.Relation, edge.ToConceptID, edge.Authorship), nil

	case "unlink":
		edgeID := strings.TrimSpace(in.EdgeID)
		if edgeID == "" {
			return "", errors.New("edge_id is required for action unlink")
		}
		runCtx, cancel := context.WithTimeout(ctx, t.knowledge.reqTimeout())
		defer cancel()

		if err := t.knowledge.service.DeleteEdge(runCtx, user.ID, edgeID); err != nil {
			return "", t.knowledgeFailed(err)
		}
		return fmt.Sprintf("# Knowledge Edge Removed\n\n- Edge ID: `%s`\n", edgeID), nil

	default:
		return "", errors.New("action must be overview, ideas, hidden, questions, path, link, or unlink")
	}
}

// ---- theme_hierarchy ----

type themeHierarchyInput struct {
	Action   string `json:"action" jsonschema:"hierarchy action: hierarchy, overlaps, nest, unnest, or merge"`
	TopicID  string `json:"topic_id,omitempty" jsonschema:"topic UUID (required for action=overlaps)"`
	ParentID string `json:"parent_id,omitempty" jsonschema:"parent topic UUID (required for nest and unnest)"`
	ChildID  string `json:"child_id,omitempty" jsonschema:"child topic UUID (required for nest and unnest)"`
	Relation string `json:"relation,omitempty" jsonschema:"relation for action=nest: contains (default) or related"`
	TargetID string `json:"target_id,omitempty" jsonschema:"surviving target topic UUID (required for action=merge)"`
	SourceID string `json:"source_id,omitempty" jsonschema:"absorbed source topic UUID (required for action=merge)"`
}

func (t *mcpTools) themeHierarchy(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in themeHierarchyInput) (string, error) {
	if t.brain == nil {
		return "", errors.New("theme hierarchy is not available on this server")
	}
	hs := t.brain.resolveHierarchy()
	if hs == nil {
		return "", errors.New("theme hierarchy is not available on this server")
	}

	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "hierarchy":
		runCtx, cancel := context.WithTimeout(ctx, t.brain.reqTimeout())
		defer cancel()

		h, err := hs.GetHierarchy(runCtx, user.ID)
		if err != nil {
			return "", t.brainFailed(err)
		}
		return formatThemeHierarchy(h), nil

	case "overlaps":
		topicID, ok := parseTopicUUID(in.TopicID)
		if !ok {
			return "", errors.New("topic_id must be a valid UUID for action overlaps")
		}
		runCtx, cancel := context.WithTimeout(ctx, t.brain.reqTimeout())
		defer cancel()

		overlaps, err := hs.SuggestOverlaps(runCtx, user.ID, topicID)
		if err != nil {
			return "", t.brainFailed(err)
		}
		return formatThemeOverlaps(topicID, overlaps), nil

	case "nest":
		parentID, ok := parseTopicUUID(in.ParentID)
		if !ok {
			return "", errors.New("parent_id must be a valid UUID for action nest")
		}
		childID, ok := parseTopicUUID(in.ChildID)
		if !ok {
			return "", errors.New("child_id must be a valid UUID for action nest")
		}
		if parentID == childID {
			return "", errors.New("parent_id and child_id must differ")
		}
		rel, err := brain.NormalizeRelation(in.Relation)
		if err != nil {
			return "", err
		}

		runCtx, cancel := context.WithTimeout(ctx, t.brain.reqTimeout())
		defer cancel()

		if err := hs.NestTheme(runCtx, user.ID, parentID, childID, rel); err != nil {
			return "", t.brainFailed(err)
		}
		return fmt.Sprintf("# Theme Nested\n\n- Parent: `%s`\n- Child: `%s`\n- Relation: `%s`\n",
			parentID.String(), childID.String(), rel), nil

	case "unnest":
		parentID, ok := parseTopicUUID(in.ParentID)
		if !ok {
			return "", errors.New("parent_id must be a valid UUID for action unnest")
		}
		childID, ok := parseTopicUUID(in.ChildID)
		if !ok {
			return "", errors.New("child_id must be a valid UUID for action unnest")
		}

		runCtx, cancel := context.WithTimeout(ctx, t.brain.reqTimeout())
		defer cancel()

		if err := hs.UnnestTheme(runCtx, user.ID, parentID, childID); err != nil {
			return "", t.brainFailed(err)
		}
		return fmt.Sprintf("# Theme Unnested\n\n- Parent: `%s`\n- Child: `%s`\n",
			parentID.String(), childID.String()), nil

	case "merge":
		targetID, ok := parseTopicUUID(in.TargetID)
		if !ok {
			return "", errors.New("target_id must be a valid UUID for action merge")
		}
		sourceID, ok := parseTopicUUID(in.SourceID)
		if !ok {
			return "", errors.New("source_id must be a valid UUID for action merge")
		}
		if targetID == sourceID {
			return "", errors.New("cannot merge a theme into itself")
		}

		runCtx, cancel := context.WithTimeout(ctx, t.brain.reqTimeout())
		defer cancel()

		res, err := hs.MergeThemes(runCtx, user.ID, targetID, sourceID)
		if err != nil {
			return "", t.brainFailed(err)
		}
		return formatMergeResult(res), nil

	default:
		return "", errors.New("action must be hierarchy, overlaps, nest, unnest, or merge")
	}
}

func (t *mcpTools) knowledgeFailed(err error) error {
	if t.knowledge == nil {
		return err
	}
	_, msg := t.knowledge.failure(err)
	return errors.New(msg)
}

// ---- Markdown formatters ----

func formatConceptList(concepts []knowledge.Concept) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Knowledge Concepts (%d)\n\n", len(concepts))
	if len(concepts) == 0 {
		b.WriteString("No concepts found.\n")
		return b.String()
	}
	shown := concepts
	if len(shown) > maxMCPConceptSummaryItems {
		shown = shown[:maxMCPConceptSummaryItems]
	}
	for _, c := range shown {
		contested := ""
		if c.Contested || c.EpistemicStatus == knowledge.StatusContested {
			contested = " [contested]"
		}
		fmt.Fprintf(&b, "- **%s** (`%s`) — `%s` · `%s` · `%s` · %d sources%s\n",
			oneLine(c.Title), c.ID, c.Kind, c.Authorship, c.EpistemicStatus, len(c.SourceURLs), contested)
		if s := oneLine(c.Summary); s != "" {
			fmt.Fprintf(&b, "  %s\n", s)
		}
	}
	if extra := len(concepts) - len(shown); extra > 0 {
		fmt.Fprintf(&b, "\n...and %d more concepts.\n", extra)
	}
	return b.String()
}

func formatConceptDetail(d knowledge.ConceptDetail) string {
	c := d.Concept
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", oneLine(c.Title))
	fmt.Fprintf(&b, "- ID: `%s` | Slug: `%s`\n", c.ID, c.Slug)
	fmt.Fprintf(&b, "- Kind: `%s` | Authorship: `%s` | Status: `%s` | Independent texts: %d | Contested: %t\n",
		c.Kind, c.Authorship, c.EpistemicStatus, c.IndependentTexts, c.Contested)
	if len(c.Tags) > 0 {
		fmt.Fprintf(&b, "- Tags: %s\n", strings.Join(c.Tags, ", "))
	}
	if len(d.Topics) > 0 {
		names := make([]string, len(d.Topics))
		for i, tp := range d.Topics {
			names[i] = fmt.Sprintf("%s (`%s`)", oneLine(tp.Name), tp.ID)
		}
		fmt.Fprintf(&b, "- Themes: %s\n", strings.Join(names, ", "))
	}

	if s := strings.TrimSpace(c.Summary); s != "" {
		b.WriteString("\n## Summary\n\n" + s + "\n")
	}
	if body := strings.TrimSpace(c.BodyMarkdown); body != "" {
		b.WriteString("\n## Body\n\n" + body + "\n")
	}
	if len(d.Outgoing) > 0 || len(d.Incoming) > 0 {
		b.WriteString("\n## Relations\n\n")
		for _, e := range d.Outgoing {
			line := fmt.Sprintf("- `%s` → **%s** (`%s`, edge `%s`)", e.Edge.Relation, oneLine(e.Peer.Title), e.Peer.ID, e.Edge.ID)
			if r := oneLine(e.Edge.Rationale); r != "" {
				line += " — " + r
			}
			b.WriteString(line + "\n")
		}
		for _, e := range d.Incoming {
			line := fmt.Sprintf("- **%s** (`%s`) `%s` → this (edge `%s`)", oneLine(e.Peer.Title), e.Peer.ID, e.Edge.Relation, e.Edge.ID)
			if r := oneLine(e.Edge.Rationale); r != "" {
				line += " — " + r
			}
			b.WriteString(line + "\n")
		}
	}
	if len(c.OpenQuestions) > 0 {
		b.WriteString("\n## Open Questions\n\n")
		for _, q := range c.OpenQuestions {
			fmt.Fprintf(&b, "- %s\n", oneLine(q))
		}
	}
	if len(d.SupportingFacts) > 0 {
		b.WriteString("\n## Supporting Facts\n\n")
		for _, f := range d.SupportingFacts {
			fmt.Fprintf(&b, "- %s (%s)\n", oneLine(f.Claim), f.URL)
		}
	} else if len(c.SourceURLs) > 0 {
		b.WriteString("\n## Sources\n\n")
		for _, u := range c.SourceURLs {
			fmt.Fprintf(&b, "- %s\n", u)
		}
	}
	return b.String()
}

func formatConceptSaved(heading string, c knowledge.Concept) string {
	return fmt.Sprintf("# %s\n\n- ID: `%s`\n- Slug: `%s`\n- Title: %s\n- Kind: `%s`\n- Authorship: `%s`\n- Epistemic status: `%s`\n- Sources: %d\n",
		heading, c.ID, c.Slug, oneLine(c.Title), c.Kind, c.Authorship, c.EpistemicStatus, len(c.SourceURLs))
}

func formatBootstrapResult(res knowledge.BootstrapResult) string {
	return fmt.Sprintf("# Knowledge Bootstrap Complete\n\n- Topics scanned: %d\n- Created concepts: %d\n- Updated concepts: %d\n- Created edges: %d\n- Skipped facts: %d\n",
		res.TopicsScanned, res.CreatedConcepts, res.UpdatedConcepts, res.CreatedEdges, res.SkippedFacts)
}

func formatKnowledgeOverview(ov knowledge.Overview) string {
	var b strings.Builder
	b.WriteString("# Knowledge Atlas Overview\n\n")
	fmt.Fprintf(&b, "- Themes: %d | Sources: %d | Claims: %d | Concepts: %d | User Notes: %d\n",
		ov.Stats.Topics, ov.Stats.Sources, ov.Stats.Claims, ov.Stats.Concepts, ov.Stats.UserNotes)
	fmt.Fprintf(&b, "- Relations: %d | Hidden Bridges: %d | Contested Concepts: %d | Open Questions: %d\n",
		ov.Stats.Relations, ov.Stats.HiddenBridges, ov.Stats.ContestedConcepts, ov.Stats.OpenQuestions)

	if len(ov.Themes) > 0 {
		b.WriteString("\n## Themes\n\n")
		for _, th := range ov.Themes {
			fmt.Fprintf(&b, "- **%s** (`%s`) — %d concepts, %d sources, %d claims, %d contested\n",
				oneLine(th.Name), th.ID, th.ConceptCount, th.SourceCount, th.ClaimCount, th.ContestedCount)
		}
	}
	if len(ov.KeystoneConcepts) > 0 {
		b.WriteString("\n## Keystone Concepts\n\n")
		for _, k := range ov.KeystoneConcepts {
			fmt.Fprintf(&b, "- **%s** (`%s`) — `%s`, degree=%d, sources=%d\n",
				oneLine(k.Title), k.ID, k.EpistemicStatus, k.Degree, k.SourceCount)
		}
	}
	if len(ov.HiddenBridges) > 0 {
		b.WriteString("\n## Hidden Bridges\n\n")
		for _, br := range ov.HiddenBridges {
			fmt.Fprintf(&b, "- **%s** (%s) <-> **%s** (%s) via `%s` (score=%.2f) — %s\n",
				oneLine(br.ConceptA.Title), oneLine(br.ThemeA), oneLine(br.ConceptB.Title), oneLine(br.ThemeB),
				br.ViaKind, br.Score, oneLine(br.Rationale))
		}
	}
	if len(ov.ContestedConcepts) > 0 {
		b.WriteString("\n## Contested Concepts\n\n")
		for _, cc := range ov.ContestedConcepts {
			fmt.Fprintf(&b, "- **%s** (`%s`) — %d sources, degree=%d\n", oneLine(cc.Title), cc.ID, cc.SourceCount, cc.Degree)
		}
	}
	if len(ov.OpenQuestions) > 0 {
		b.WriteString("\n## Open Questions\n\n")
		for _, oq := range ov.OpenQuestions {
			fmt.Fprintf(&b, "- %s (from **%s** `%s`)\n", oneLine(oq.Question), oneLine(oq.ConceptTitle), oq.ConceptID)
		}
	}
	return b.String()
}

func formatIdeasGraph(g knowledge.IdeasGraph) string {
	var b strings.Builder
	b.WriteString("# Ideas Graph\n\n")
	fmt.Fprintf(&b, "- Themes: %d | Concepts: %d | User Notes: %d | Relations: %d | Hidden Bridges: %d | Contested: %d\n",
		g.Stats.Themes, g.Stats.Concepts, g.Stats.UserNotes, g.Stats.Relations, g.Stats.HiddenBridges, g.Stats.Contested)

	if len(g.Nodes) > 0 {
		b.WriteString("\n## Nodes\n\n")
		shown := g.Nodes
		if len(shown) > maxMCPIdeasNodesShown {
			shown = shown[:maxMCPIdeasNodesShown]
		}
		for _, n := range shown {
			fmt.Fprintf(&b, "- **%s** (`%s`) — kind=`%s`, degree=%d", oneLine(n.Label), n.ID, n.Kind, n.Degree)
			if n.Authorship != "" {
				fmt.Fprintf(&b, ", authorship=`%s`", n.Authorship)
			}
			if n.EpistemicStatus != "" {
				fmt.Fprintf(&b, ", status=`%s`", n.EpistemicStatus)
			}
			b.WriteByte('\n')
		}
		if extra := len(g.Nodes) - len(shown); extra > 0 {
			fmt.Fprintf(&b, "...and %d more nodes.\n", extra)
		}
	}

	if len(g.Edges) > 0 {
		b.WriteString("\n## Edges\n\n")
		shown := g.Edges
		if len(shown) > maxMCPIdeasEdgesShown {
			shown = shown[:maxMCPIdeasEdgesShown]
		}
		for _, e := range shown {
			fmt.Fprintf(&b, "- `%s` --[%s]--> `%s`\n", e.From, e.Kind, e.To)
		}
		if extra := len(g.Edges) - len(shown); extra > 0 {
			fmt.Fprintf(&b, "...and %d more edges.\n", extra)
		}
	}
	return b.String()
}

func formatHiddenBridges(bridges []knowledge.HiddenBridge) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Hidden Bridges (%d)\n\n", len(bridges))
	if len(bridges) == 0 {
		b.WriteString("No cross-theme hidden bridges discovered yet.\n")
		return b.String()
	}
	for i, br := range bridges {
		fmt.Fprintf(&b, "%d. **%s** (`%s`, %s) <-> **%s** (`%s`, %s) — via `%s`, score=%.2f\n   %s\n",
			i+1,
			oneLine(br.ConceptA.Title), br.ConceptA.ID, oneLine(br.ThemeA),
			oneLine(br.ConceptB.Title), br.ConceptB.ID, oneLine(br.ThemeB),
			br.ViaKind, br.Score, oneLine(br.Rationale))
	}
	return b.String()
}

func formatQuestionLedger(l knowledge.QuestionLedger) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Question Ledger (%d)\n\n", l.Total)
	if l.Total == 0 {
		b.WriteString("No questions match.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "- Concept questions: %d | Lab gaps: %d | Abstained turns: %d\n\n",
		l.BySource[knowledge.QuestionFromConcept], l.BySource[knowledge.QuestionFromLabGap], l.BySource[knowledge.QuestionFromTurn])
	for i, q := range l.Questions {
		topics := make([]string, len(q.Topics))
		for j, tp := range q.Topics {
			topics[j] = oneLine(tp.Name)
		}
		fmt.Fprintf(&b, "%d. %s (`%s`, `%s`, `%s`)", i+1, oneLine(q.Question), q.ID, q.Source, q.Status)
		if len(topics) > 0 {
			fmt.Fprintf(&b, " — %s", strings.Join(topics, ", "))
		}
		b.WriteString("\n")
		for _, a := range q.Answers {
			state := "proposed"
			if a.Accepted {
				state = "accepted"
			}
			fmt.Fprintf(&b, "   - %s answer: %s (`%s`, `%s`)\n", state, oneLine(a.Title), a.ConceptID, a.Authorship)
		}
	}
	if rest := l.Total - len(l.Questions); rest > 0 {
		fmt.Fprintf(&b, "\n%d more not shown.\n", rest)
	}
	return b.String()
}

func formatPathResult(p knowledge.PathResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Concept Path (`%s` -> `%s`)\n\n", p.FromID, p.ToID)
	if !p.Found {
		b.WriteString("No connecting path found between these concepts.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "- Found: true | Hops: %d\n\n", p.Hops)
	for i, n := range p.Nodes {
		fmt.Fprintf(&b, "%d. **%s** (`%s`, `%s`)\n", i+1, oneLine(n.Title), n.ID, n.Kind)
		if i < len(p.Edges) {
			e := p.Edges[i]
			fmt.Fprintf(&b, "   via `%s` (`%s` -> `%s`)\n", e.Relation, e.FromConceptID, e.ToConceptID)
		}
	}
	return b.String()
}

func formatThemeHierarchy(h brain.ThemeHierarchy) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Theme Hierarchy (%d topics, %d relations, %d roots)\n\n",
		len(h.Topics), len(h.Relations), len(h.Roots))
	if len(h.Topics) == 0 {
		b.WriteString("No topics yet.\n")
		return b.String()
	}
	topicName := make(map[string]string, len(h.Topics))
	for _, tp := range h.Topics {
		topicName[tp.ID.String()] = oneLine(tp.Name)
	}

	b.WriteString("## Root Themes\n\n")
	for _, rid := range h.Roots {
		key := rid.String()
		children := h.ChildrenByParent[key]
		fmt.Fprintf(&b, "- **%s** (`%s`) — %d child theme(s)\n", topicName[key], key, len(children))
		for _, cid := range children {
			ckey := cid.String()
			fmt.Fprintf(&b, "  - **%s** (`%s`)\n", topicName[ckey], ckey)
		}
	}

	if len(h.Relations) > 0 {
		b.WriteString("\n## Relations\n\n")
		for _, rel := range h.Relations {
			pKey := rel.ParentID.String()
			cKey := rel.ChildID.String()
			fmt.Fprintf(&b, "- **%s** (`%s`) --[%s]--> **%s** (`%s`)\n",
				topicName[pKey], pKey, rel.Relation, topicName[cKey], cKey)
		}
	}
	return b.String()
}

func formatThemeOverlaps(topicID uuid.UUID, overlaps []brain.ThemeOverlap) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Theme Overlaps for `%s` (%d)\n\n", topicID.String(), len(overlaps))
	if len(overlaps) == 0 {
		b.WriteString("No overlapping themes detected.\n")
		return b.String()
	}
	for _, ov := range overlaps {
		fmt.Fprintf(&b, "- **%s** (`%s`) — suggested action=`%s`, score=%.3f, shared_sources=%d — %s\n",
			oneLine(ov.OtherName), ov.OtherTopicID.String(), ov.Action, ov.Score, ov.SharedSources, oneLine(ov.Reason))
	}
	return b.String()
}

func formatMergeResult(res brain.MergeResult) string {
	return fmt.Sprintf("# Themes Merged\n\n- Target: **%s** (`%s`)\n- Merged source: `%s`\n- Moved sources: %d | Moved pages: %d | Moved threads: %d | Moved concepts: %d\n",
		oneLine(res.TargetName), res.TargetID.String(), res.MergedSourceID.String(),
		res.MovedSources, res.MovedPages, res.MovedThreads, res.MovedConcepts)
}
