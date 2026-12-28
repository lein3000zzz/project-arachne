package searchapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/atlas"
	"web-crawler/internal/auth"
	"web-crawler/internal/brain"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/topicagent"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxMCPAtlasBridgeSources  = 15
	maxMCPAtlasContradictions = 15
	maxMCPAtlasFrontierItems  = 15
	maxMCPEntryFrontierShown  = 12
	maxMCPEntryConflictsShown = 12
)

// ---- brain_ask ----

type brainAskInput struct {
	Question string   `json:"question" jsonschema:"the question to ask across the unified knowledge brain"`
	Include  []string `json:"include,omitempty" jsonschema:"optional topic/lab UUIDs to include (omit to include all owned topics)"`
	Exclude  []string `json:"exclude,omitempty" jsonschema:"optional topic/lab UUIDs to exclude (always overrides include on overlapping sources)"`
	Match    string   `json:"match,omitempty" jsonschema:"how multiple included topics combine: any (union, default) or all (intersection)"`
	Mode     string   `json:"mode,omitempty" jsonschema:"answering mode: answer (default), compare (Raw RAG vs Harness), or decompose (multi-hop)"`
}

func (t *mcpTools) brainAsk(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in brainAskInput) (string, error) {
	if t.brain == nil || t.brain.service == nil {
		return "", errors.New("brain is not available")
	}

	question := strings.TrimSpace(in.Question)
	if question == "" {
		return "", errors.New("question is required")
	}

	mode, err := normalizeBrainAskMode(in.Mode)
	if err != nil {
		return "", err
	}

	includeIDs, err := parseBrainTopicUUIDs(in.Include, "include")
	if err != nil {
		return "", err
	}
	excludeIDs, err := parseBrainTopicUUIDs(in.Exclude, "exclude")
	if err != nil {
		return "", err
	}

	filter, err := scopeFilterFrom(includeIDs, excludeIDs, in.Match)
	if err != nil {
		return "", err
	}

	harness := t.brain.resolveHarness()
	if mode == brainAskModeAnswer && t.brain.answerer == nil {
		return "", errors.New("answering is not configured")
	}
	if (mode == brainAskModeCompare || mode == brainAskModeDecompose) && harness == nil {
		return "", errors.New("answering is not configured")
	}

	runCtx, cancel := context.WithTimeout(ctx, t.brain.ansTimeout())
	defer cancel()

	res, err := t.brain.service.Resolve(runCtx, user.ID, filter)
	if err != nil {
		return "", t.brainFailed(err)
	}

	if res.Scoped && len(res.PageURLs) == 0 {
		return brainScopeBanner(res) + "No matching sources in the selected scope.\n", nil
	}

	defer t.brain.hold(ctx)()

	if len(filter.Include) == 1 && len(filter.Exclude) == 0 {
		runCtx = llm.WithUsageScope(runCtx, "", filter.Include[0].String())
	}

	req := answer.Request{
		Query:   question,
		OwnerID: user.ID,
		LabURLs: res.PageURLs,
		LabOnly: res.Scoped,
		Mode:    retrieval.ModeHybrid,
	}

	switch mode {
	case brainAskModeAnswer:
		ans, err := t.brain.answerer.Answer(runCtx, req, answer.Events{})
		if err != nil {
			return "", t.brainAnswerFailed(mode, question, err)
		}

		check := t.brain.answerer.Verifying()
		var (
			claims    []answer.Claim
			conflicts []answer.Conflict
			broke     bool
		)
		if check {
			v, vErr := t.brain.answerer.Verify(runCtx, ans, answer.VerifyEvents{})
			if vErr != nil {
				t.logger.Warnw("Verifying a brain answer failed", "error", vErr)
				broke = true
			} else {
				claims, conflicts = v.Claims, v.Conflicts
			}
		}

		return brainScopeBanner(res) + answerText(ans, claims, conflicts, check, broke, webLook{}, false, ""), nil

	case brainAskModeCompare:
		cmpRes, err := harness.Compare(runCtx, req)
		if err != nil {
			return "", t.brainAnswerFailed(mode, question, err)
		}
		return brainScopeBanner(res) + compareAnswerText(cmpRes), nil

	case brainAskModeDecompose:
		decRes, err := harness.Decompose(runCtx, req)
		if err != nil {
			return "", t.brainAnswerFailed(mode, question, err)
		}
		return brainScopeBanner(res) + decomposeQuestionText(decRes), nil

	default:
		return "", fmt.Errorf("unsupported mode %q", mode)
	}
}

func brainScopeBanner(res brain.ScopeResolution) string {
	var b strings.Builder
	fmt.Fprintf(&b, "_Scope: %s_\n\n", res.Summary)
	return b.String()
}

// ---- brain_scope_preview ----

type brainScopePreviewInput struct {
	Include []string `json:"include,omitempty" jsonschema:"optional topic/lab UUIDs to include (omit to include all owned topics)"`
	Exclude []string `json:"exclude,omitempty" jsonschema:"optional topic/lab UUIDs to exclude (always overrides include on overlapping sources)"`
	Match   string   `json:"match,omitempty" jsonschema:"how multiple included topics combine: any (union, default) or all (intersection)"`
}

func (t *mcpTools) brainScopePreview(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in brainScopePreviewInput) (brain.ScopeResolution, error) {
	if t.brain == nil || t.brain.service == nil {
		return brain.ScopeResolution{}, errors.New("brain is not available")
	}

	includeIDs, err := parseBrainTopicUUIDs(in.Include, "include")
	if err != nil {
		return brain.ScopeResolution{}, err
	}
	excludeIDs, err := parseBrainTopicUUIDs(in.Exclude, "exclude")
	if err != nil {
		return brain.ScopeResolution{}, err
	}

	filter, err := scopeFilterFrom(includeIDs, excludeIDs, in.Match)
	if err != nil {
		return brain.ScopeResolution{}, err
	}

	runCtx, cancel := context.WithTimeout(ctx, t.brain.reqTimeout())
	defer cancel()

	res, err := t.brain.service.Resolve(runCtx, user.ID, filter)
	if err != nil {
		return brain.ScopeResolution{}, t.brainFailed(err)
	}
	if res.PageURLs == nil {
		res.PageURLs = []string{}
	}

	return res, nil
}

// ---- topic_entry ----

type topicEntryInput struct {
	Topic   string `json:"topic" jsonschema:"the topic/lab UUID, from list_labs"`
	Refresh bool   `json:"refresh,omitempty" jsonschema:"when true, recompile and persist the Living Encyclopedia entry before returning it"`
	UseLLM  bool   `json:"use_llm,omitempty" jsonschema:"when refresh is true, allow optional LLM polish (default false, deterministic zero-LLM compilation)"`
}

func (t *mcpTools) topicEntry(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in topicEntryInput) (string, error) {
	if t.topicAgent == nil || t.topicAgent.service == nil {
		return "", errors.New("topic agents are not available on this server")
	}
	if t.labs == nil || t.labs.service == nil {
		return "", errors.New("labs are not available")
	}

	topicID, ok := parseID(strings.TrimSpace(in.Topic))
	if !ok {
		return "", t.labFailed(labs.ErrNotFound)
	}

	timeout := labsTimeout
	if in.Refresh {
		timeout = t.topicAgent.refreshTimeout
		if timeout <= 0 {
			timeout = defaultRefreshTimeout
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if _, err := t.labs.service.Get(runCtx, user.ID, topicID); err != nil {
		return "", t.labFailed(err)
	}

	var (
		entry topicagent.TopicEntry
		err   error
	)
	if in.Refresh {
		entry, err = t.topicAgent.service.RefreshEntry(runCtx, user.ID, topicID, in.UseLLM)
	} else {
		entry, err = t.topicAgent.service.GetEntry(runCtx, user.ID, topicID)
	}
	if err != nil {
		return "", t.topicAgentFailed(err)
	}

	return topicEntryText(entry), nil
}

func topicEntryText(e topicagent.TopicEntry) string {
	var b strings.Builder

	title := oneLine(e.Title)
	if title == "" {
		title = e.LabID
	}
	fmt.Fprintf(&b, "# Living Encyclopedia: %s\n\n", title)

	var meta []string
	if e.Version > 0 {
		meta = append(meta, fmt.Sprintf("version v%d", e.Version))
	}
	if by := oneLine(e.UpdatedBy); by != "" {
		meta = append(meta, "updated_by="+by)
	}
	if !e.UpdatedAt.IsZero() {
		meta = append(meta, "updated_at="+e.UpdatedAt.UTC().Format(time.RFC3339))
	}
	if len(meta) > 0 {
		fmt.Fprintf(&b, "_%s_\n\n", strings.Join(meta, " | "))
	}

	if summary := strings.TrimSpace(e.Summary); summary != "" {
		b.WriteString(summary + "\n\n")
	}

	if body := strings.TrimSpace(e.BodyMarkdown); body != "" {
		b.WriteString(body + "\n")
	}

	if len(e.Frontier) > 0 {
		b.WriteString("\n## Frontier Shelf\n")
		shown := e.Frontier
		if len(shown) > maxMCPEntryFrontierShown {
			shown = shown[:maxMCPEntryFrontierShown]
		}
		for i, item := range shown {
			itemTitle := oneLine(item.Title)
			if itemTitle == "" {
				itemTitle = item.URL
			}
			var details []string
			if item.Year > 0 {
				details = append(details, fmt.Sprintf("%d", item.Year))
			}
			if item.CitedBy > 0 {
				details = append(details, fmt.Sprintf("%d citations", item.CitedBy))
			}
			if item.Subtopic != "" {
				details = append(details, oneLine(item.Subtopic))
			}
			if item.Read {
				details = append(details, "read")
			} else {
				details = append(details, "unread")
			}
			line := fmt.Sprintf("%d. %s", i+1, mdLink(itemTitle, item.URL))
			if len(details) > 0 {
				line += " (" + strings.Join(details, ", ") + ")"
			}
			b.WriteString(line + "\n")
		}
		if extra := len(e.Frontier) - len(shown); extra > 0 {
			fmt.Fprintf(&b, "...and %d more frontier items.\n", extra)
		}
	}

	if len(e.Conflicts) > 0 {
		b.WriteString("\n## Active Conflicts\n")
		shown := e.Conflicts
		if len(shown) > maxMCPEntryConflictsShown {
			shown = shown[:maxMCPEntryConflictsShown]
		}
		for i, c := range shown {
			prefix := fmt.Sprintf("%d. ", i+1)
			if about := oneLine(c.About); about != "" {
				prefix += "[" + about + "] "
			}
			fmt.Fprintf(&b, "%s%s **vs** %s\n", prefix, oneLine(c.Claim), oneLine(c.Counter))
			if c.URL != "" {
				fmt.Fprintf(&b, "   - Side A: %s\n", mdLink(fallbackTitle(c.Title, c.URL), c.URL))
			}
			if c.CounterURL != "" {
				fmt.Fprintf(&b, "   - Side B: %s\n", mdLink(fallbackTitle(c.CounterTitle, c.CounterURL), c.CounterURL))
			}
		}
		if extra := len(e.Conflicts) - len(shown); extra > 0 {
			fmt.Fprintf(&b, "...and %d more conflicts.\n", extra)
		}
	}

	if len(e.Wikilinks) > 0 {
		links := make([]string, 0, len(e.Wikilinks))
		for _, w := range e.Wikilinks {
			clean := oneLine(w)
			if clean == "" {
				continue
			}
			if !strings.HasPrefix(clean, "[[") {
				clean = "[[" + clean + "]]"
			}
			links = append(links, clean)
		}
		if len(links) > 0 {
			fmt.Fprintf(&b, "\n## Related Topics\n%s\n", strings.Join(links, ", "))
		}
	}

	return b.String()
}

// ---- topic_agent_dispatch ----

type topicAgentDispatchInput struct {
	Topic        string `json:"topic" jsonschema:"the topic/lab UUID, from list_labs"`
	Instruction  string `json:"instruction,omitempty" jsonschema:"instruction for the topic agent mission"`
	Action       string `json:"action,omitempty" jsonschema:"optional explicit action: auto (default), curate, research, counter_evidence, or scan_briefings"`
	IntentPreset string `json:"intent_preset,omitempty" jsonschema:"optional intent preset override: default, frontier, survey, contrarian, practical, or custom"`
	CustomIntent string `json:"custom_intent,omitempty" jsonschema:"optional custom steering prompt"`
	UseLLM       bool   `json:"use_llm,omitempty" jsonschema:"when true, allow optional LLM polish for the Living Encyclopedia update step"`
	ListMissions bool   `json:"list_missions,omitempty" jsonschema:"when true, list recent missions for this topic instead of dispatching a new mission"`
	Limit        int    `json:"limit,omitempty" jsonschema:"when list_missions is true, maximum missions to return (1-100, default 20)"`
}

type topicAgentDispatchOutput struct {
	Mission  *topicagent.Mission  `json:"mission,omitempty"`
	Missions []topicagent.Mission `json:"missions,omitempty"`
}

func (t *mcpTools) topicAgentDispatch(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in topicAgentDispatchInput) (topicAgentDispatchOutput, error) {
	if t.topicAgent == nil || t.topicAgent.service == nil {
		return topicAgentDispatchOutput{}, errors.New("topic agents are not available on this server")
	}
	if t.labs == nil || t.labs.service == nil {
		return topicAgentDispatchOutput{}, errors.New("labs are not available")
	}

	topicID, ok := parseID(strings.TrimSpace(in.Topic))
	if !ok {
		return topicAgentDispatchOutput{}, t.labFailed(labs.ErrNotFound)
	}

	if in.ListMissions && (in.Limit < 0 || in.Limit > maxMissionsQueryLimit) {
		return topicAgentDispatchOutput{}, fmt.Errorf("limit must be an integer in [1, %d]", maxMissionsQueryLimit)
	}

	runCtx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	if _, err := t.labs.service.Get(runCtx, user.ID, topicID); err != nil {
		return topicAgentDispatchOutput{}, t.labFailed(err)
	}

	if in.ListMissions {
		missions, err := t.topicAgent.service.ListMissions(runCtx, user.ID, topicID, in.Limit)
		if err != nil {
			return topicAgentDispatchOutput{}, t.topicAgentFailed(err)
		}
		if missions == nil {
			missions = []topicagent.Mission{}
		}
		return topicAgentDispatchOutput{Missions: missions}, nil
	}

	mission, err := t.topicAgent.service.Dispatch(runCtx, user.ID, topicID, topicagent.DispatchRequest{
		Action:       in.Action,
		Instruction:  in.Instruction,
		IntentPreset: in.IntentPreset,
		CustomIntent: in.CustomIntent,
		UseLLM:       in.UseLLM,
	})
	if err != nil {
		return topicAgentDispatchOutput{}, t.topicAgentFailed(err)
	}

	return topicAgentDispatchOutput{Mission: &mission}, nil
}

// ---- list_briefings ----

type listBriefingsInput struct {
	Scan   bool   `json:"scan,omitempty" jsonschema:"when true, run a fresh zero-LLM briefing scan across all owned topics before listing"`
	Status string `json:"status,omitempty" jsonschema:"optional status filter: unread, read, or dismissed"`
	Topic  string `json:"topic,omitempty" jsonschema:"optional topic/lab UUID to filter briefings for one topic"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum briefings to return (1-200, default 50)"`
}

type listBriefingsOutput struct {
	Scanned   int                   `json:"scanned,omitempty"`
	Briefings []topicagent.Briefing `json:"briefings"`
}

func (t *mcpTools) listBriefings(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in listBriefingsInput) (listBriefingsOutput, error) {
	if t.topicAgent == nil || t.topicAgent.service == nil {
		return listBriefingsOutput{}, errors.New("topic agents are not available on this server")
	}

	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status != "" && !topicagent.ValidBriefingStatus(status) {
		return listBriefingsOutput{}, errors.New("status must be unread, read, or dismissed")
	}

	topicID, ok := optionalID(strings.TrimSpace(in.Topic))
	if !ok {
		return listBriefingsOutput{}, errors.New("topic must be a valid topic ID")
	}

	if in.Limit < 0 || in.Limit > maxBriefingsQuery {
		return listBriefingsOutput{}, fmt.Errorf("limit must be an integer in [1, %d]", maxBriefingsQuery)
	}

	runCtx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	if topicID != "" && t.labs != nil && t.labs.service != nil {
		if _, err := t.labs.service.Get(runCtx, user.ID, topicID); err != nil {
			return listBriefingsOutput{}, t.labFailed(err)
		}
	}

	scannedCount := 0
	if in.Scan {
		scanned, err := t.topicAgent.service.ScanAndSaveBriefings(runCtx, user.ID)
		if err != nil {
			return listBriefingsOutput{}, t.topicAgentFailed(err)
		}
		scannedCount = len(scanned)
	}

	briefings, err := t.topicAgent.service.ListBriefings(runCtx, user.ID, topicagent.BriefingFilter{
		Status: status,
		LabID:  topicID,
		Limit:  in.Limit,
	})
	if err != nil {
		return listBriefingsOutput{}, t.topicAgentFailed(err)
	}
	if briefings == nil {
		briefings = []topicagent.Briefing{}
	}

	return listBriefingsOutput{
		Scanned:   scannedCount,
		Briefings: briefings,
	}, nil
}

// ---- atlas_graph ----

type atlasGraphInput struct {
	Include []string `json:"include,omitempty" jsonschema:"optional topic/lab UUIDs to include"`
	Exclude []string `json:"exclude,omitempty" jsonschema:"optional topic/lab UUIDs to exclude (always overrides include on overlapping sources)"`
	Match   string   `json:"match,omitempty" jsonschema:"how multiple included topics combine: any (union, default) or all (intersection)"`
}

func (t *mcpTools) atlasGraph(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in atlasGraphInput) (string, error) {
	if t.atlas == nil || t.atlas.atlas == nil {
		return "", errors.New("atlas is not available on this server")
	}

	inc, err := parseAtlasTopicIDs(in.Include, "include")
	if err != nil {
		return "", err
	}
	exc, err := parseAtlasTopicIDs(in.Exclude, "exclude")
	if err != nil {
		return "", err
	}

	filter, err := (atlas.AtlasFilter{
		Include: inc,
		Exclude: exc,
		Match:   in.Match,
	}).Normalize()
	if err != nil {
		return "", err
	}

	runCtx, cancel := context.WithTimeout(ctx, atlasTimeout)
	defer cancel()

	var graph atlas.AtlasGraph
	if len(filter.Include) > 0 || len(filter.Exclude) > 0 {
		snap, err := t.atlas.atlas.Snapshot(runCtx, user.ID)
		if err != nil {
			return "", t.atlasFailed(err)
		}
		owned := make(map[string]bool, len(snap.Topics))
		for _, topic := range snap.Topics {
			owned[strings.ToLower(strings.TrimSpace(topic.ID))] = true
		}
		for _, id := range filter.Include {
			if !owned[id] {
				return "", labs.ErrNotFound
			}
		}
		for _, id := range filter.Exclude {
			if !owned[id] {
				return "", labs.ErrNotFound
			}
		}
		graph = atlas.BuildAtlas(snap, filter)
	} else {
		graph, err = t.atlas.atlas.Graph(runCtx, user.ID, filter)
		if err != nil {
			return "", t.atlasFailed(err)
		}
	}

	return atlasGraphText(graph), nil
}

func atlasGraphText(g atlas.AtlasGraph) string {
	var b strings.Builder

	b.WriteString("# Global Knowledge Atlas\n\n")

	if len(g.Filter.Include) > 0 || len(g.Filter.Exclude) > 0 {
		fmt.Fprintf(&b, "_Filter: include=%d, exclude=%d, match=%s",
			len(g.Filter.Include), len(g.Filter.Exclude), g.Filter.Match)
		if g.Stats.ExcludedOverlapSources > 0 {
			fmt.Fprintf(&b, ", excluded_overlap_sources=%d", g.Stats.ExcludedOverlapSources)
		}
		b.WriteString("_\n\n")
	}

	s := g.Stats
	fmt.Fprintf(&b, "Topics: %d | Sources: %d | Claims: %d | Bridge sources: %d | Cross-topic edges: %d | Contradictions: %d (%d cross-topic)\n",
		s.TotalTopics, s.TotalSources, s.TotalClaims, s.BridgeSources, s.CrossTopicEdges, s.Contradictions, s.CrossTopicContradictions)

	topicNames := make(map[string]string)
	nodesByID := make(map[string]atlas.AtlasNode, len(g.Nodes))
	var (
		topicHubs     []atlas.AtlasNode
		bridgeSources []atlas.AtlasNode
	)
	for _, n := range g.Nodes {
		nodesByID[n.ID] = n
		switch n.Kind {
		case atlas.NodeTopic:
			topicHubs = append(topicHubs, n)
			topicNames[n.TopicID] = oneLine(n.Label)
		case atlas.NodeSource:
			if n.IsBridge {
				bridgeSources = append(bridgeSources, n)
			}
		}
	}

	b.WriteString("\n## Topic Hubs\n")
	if len(topicHubs) == 0 {
		b.WriteString("No topics in this scope.\n")
	} else {
		for i, hub := range topicHubs {
			line := fmt.Sprintf("%d. **%s** (%s) — %s, %s",
				i+1, oneLine(hub.Label), hub.TopicID,
				count(hub.PageCount, "source"), count(hub.ClaimCount, "claim"))
			if hub.ContestedCount > 0 {
				line += fmt.Sprintf(", %d contested", hub.ContestedCount)
			}
			if intent := oneLine(hub.Intent); intent != "" {
				line += " — " + intent
			}
			b.WriteString(line + "\n")
		}
	}

	var bridgeEdges []atlas.AtlasEdge
	var contraEdges []atlas.AtlasEdge
	for _, e := range g.Edges {
		switch e.Kind {
		case atlas.EdgeBridge:
			bridgeEdges = append(bridgeEdges, e)
		case atlas.EdgeContradicts:
			contraEdges = append(contraEdges, e)
		}
	}

	if len(bridgeEdges) > 0 {
		b.WriteString("\n## Topic Bridges\n")
		for i, e := range bridgeEdges {
			fromName := nodeLabel(nodesByID, e.From)
			toName := nodeLabel(nodesByID, e.To)
			fmt.Fprintf(&b, "%d. %s <-> %s (weight=%d: %d shared sources, %d cross-topic citations, %d shared claims)\n",
				i+1, fromName, toName, e.Weight, e.SharedSources, e.SharedCitations, e.SharedClaims)
		}
	}

	b.WriteString("\n## Bridge Sources\n")
	if len(bridgeSources) == 0 {
		b.WriteString("None.\n")
	} else {
		shown := bridgeSources
		if len(shown) > maxMCPAtlasBridgeSources {
			shown = shown[:maxMCPAtlasBridgeSources]
		}
		for i, src := range shown {
			title := fallbackTitle(src.Title, src.URL)
			topics := formatTopicNames(src.TopicIDs, topicNames)
			line := fmt.Sprintf("%d. %s", i+1, mdLink(title, src.URL))
			var meta []string
			if src.Year > 0 {
				meta = append(meta, fmt.Sprintf("%d", src.Year))
			}
			if src.CitationCount > 0 {
				meta = append(meta, fmt.Sprintf("%d citations", src.CitationCount))
			}
			if len(topics) > 0 {
				meta = append(meta, "topics: "+strings.Join(topics, ", "))
			}
			if len(meta) > 0 {
				line += " (" + strings.Join(meta, "; ") + ")"
			}
			b.WriteString(line + "\n")
		}
		if extra := len(bridgeSources) - len(shown); extra > 0 {
			fmt.Fprintf(&b, "...and %d more bridge sources.\n", extra)
		}
	}

	b.WriteString("\n## Cross-Topic Contradictions\n")
	if len(contraEdges) == 0 {
		b.WriteString("None.\n")
	} else {
		// Show cross-topic contradictions first, then within-topic contradictions.
		slices.SortStableFunc(contraEdges, func(a, b atlas.AtlasEdge) int {
			if a.CrossTopic == b.CrossTopic {
				return 0
			}
			if a.CrossTopic {
				return -1
			}
			return 1
		})
		shown := contraEdges
		if len(shown) > maxMCPAtlasContradictions {
			shown = shown[:maxMCPAtlasContradictions]
		}
		for i, e := range shown {
			na := nodesByID[e.From]
			nb := nodesByID[e.To]
			tag := "within-topic"
			if e.CrossTopic {
				tag = "cross-topic"
			}
			topicsA := formatTopicNames(na.TopicIDs, topicNames)
			topicsB := formatTopicNames(nb.TopicIDs, topicNames)
			fmt.Fprintf(&b, "%d. [%s] %q (%s) **vs** %q (%s)\n",
				i+1, tag,
				oneLine(fallbackText(na.Text, na.Label)), strings.Join(topicsA, ", "),
				oneLine(fallbackText(nb.Text, nb.Label)), strings.Join(topicsB, ", "))
		}
		if extra := len(contraEdges) - len(shown); extra > 0 {
			fmt.Fprintf(&b, "...and %d more contradictions.\n", extra)
		}
	}

	b.WriteString("\n## Timeline Frontier\n")
	var frontier []atlas.TimelineItem
	for _, item := range g.Timeline {
		if item.IsFrontier {
			frontier = append(frontier, item)
		}
	}
	if len(frontier) == 0 && len(g.Timeline) > 0 {
		start := max(0, len(g.Timeline)-maxMCPAtlasFrontierItems)
		frontier = g.Timeline[start:]
	}
	if len(frontier) == 0 {
		b.WriteString("No dated sources in this scope.\n")
	} else {
		slices.SortStableFunc(frontier, func(a, b atlas.TimelineItem) int {
			if a.Year != b.Year {
				return b.Year - a.Year
			}
			return b.CitationCount - a.CitationCount
		})
		shown := frontier
		if len(shown) > maxMCPAtlasFrontierItems {
			shown = shown[:maxMCPAtlasFrontierItems]
		}
		for i, item := range shown {
			title := fallbackTitle(item.Title, item.URL)
			var meta []string
			if item.Year > 0 {
				meta = append(meta, fmt.Sprintf("%d", item.Year))
			}
			if item.TopicName != "" {
				meta = append(meta, oneLine(item.TopicName))
			}
			if item.CitationCount > 0 {
				meta = append(meta, fmt.Sprintf("%d citations", item.CitationCount))
			}
			if item.IsFrontier {
				meta = append(meta, "frontier")
			}
			fmt.Fprintf(&b, "%d. %s (%s)\n", i+1, mdLink(title, item.URL), strings.Join(meta, ", "))
		}
		if extra := len(frontier) - len(shown); extra > 0 {
			fmt.Fprintf(&b, "...and %d more frontier sources.\n", extra)
		}
	}

	return b.String()
}

// ---- helpers ----

func parseBrainTopicUUIDs(raw []string, field string) ([]uuid.UUID, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]uuid.UUID, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		id, ok := parseTopicUUID(trimmed)
		if !ok {
			return nil, fmt.Errorf("%s contains invalid topic id %q", field, trimmed)
		}
		out = append(out, id)
	}
	return out, nil
}

func parseAtlasTopicIDs(raw []string, field string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		id, ok := parseID(trimmed)
		if !ok {
			return nil, fmt.Errorf("%s contains invalid topic id %q", field, trimmed)
		}
		out = append(out, id)
	}
	return out, nil
}

func (t *mcpTools) brainFailed(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	_, msg := t.brain.brainFailure(err)
	return errors.New(msg)
}

func (t *mcpTools) brainAnswerFailed(mode, question string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	_, msg := t.brain.answerFailure(mode, question, err)
	return errors.New(msg)
}

func (t *mcpTools) topicAgentFailed(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	mapped := mapTopicAgentError(err)
	if se := (statusError{}); errors.As(mapped, &se) {
		return se.err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("the request timed out")
	}
	if t.logger != nil {
		t.logger.Errorw("Topic agent MCP call failed", "error", err)
	}
	return errors.New("topic agent request failed")
}

func (t *mcpTools) atlasFailed(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, atlas.ErrInvalid) || errors.Is(err, labs.ErrNotFound) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("atlas request timed out")
	}
	if t.logger != nil {
		t.logger.Errorw("Atlas MCP call failed", "error", err)
	}
	return errors.New("failed to build atlas graph")
}

func fallbackTitle(title, rawURL string) string {
	if t := oneLine(title); t != "" {
		return t
	}
	return rawURL
}

func fallbackText(primary, secondary string) string {
	if strings.TrimSpace(primary) != "" {
		return primary
	}
	return secondary
}

func nodeLabel(nodes map[string]atlas.AtlasNode, id string) string {
	if n, ok := nodes[id]; ok {
		if l := oneLine(n.Label); l != "" {
			return l
		}
	}
	return id
}

func formatTopicNames(ids []string, names map[string]string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if name, ok := names[id]; ok && name != "" {
			out = append(out, name)
		} else {
			out = append(out, id)
		}
	}
	return out
}
