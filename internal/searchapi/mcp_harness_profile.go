package searchapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/brain"
	"web-crawler/internal/harness"
	"web-crawler/internal/interop"
	"web-crawler/internal/labs"
	"web-crawler/internal/threads"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const harnessMCPInstructions = `arachne harness mode exposes 8 composite research tools for external agents with deterministic verification gates.
1. Start with harness_brief to retrieve ranked indexed snippets, verified quote-backed facts, active contradictions, and deterministic gap signals (weak_match, needs_web_lookup, suggested_tags). harness_brief never auto-fetches from the web.
2. Only when authorized to gather new external evidence, call harness_discover (action: add_sources | research | counter_evidence).
3. Persist newly extracted claims via harness_submit_claims — every quote is checked verbatim against indexed chunks before entering the fact ledger.
4. Persist grounded answers or topic encyclopedia entries via harness_submit_synthesis (kind: thread_turn | encyclopedia) — inline [n] citations and cited URLs are verified against accessible indexed pages and target ownership is enforced.
5. Use harness_conflicts to inspect contradictions, corpus health/entropy, and load-bearing source fragility for a topic.
6. Use harness_threads (list | read | create | ask), harness_atlas (topics | tags | backlinks | graph), and harness_export (prisma | obsidian_summary | bibtex | csljson) for structured navigation and export.`

func (t *mcpTools) registerHarnessProfile(s *mcp.Server) {
	addTool(s, &mcp.Tool{
		Name:        "harness_brief",
		Annotations: readOnly("Build a verified evidence brief"),
		Description: "Build a zero-LLM evidence brief over indexed sources: ranked snippets, verified facts, contradictions, and deterministic gap signals (weak_match, needs_web_lookup, suggested_tags). Supports tag/lab scoping and never auto-fetches from the web.",
	}, t.harnessBrief)

	addTextTool(s, &mcp.Tool{
		Name:        "harness_discover",
		Annotations: changes("Run explicit external discovery", true),
		Description: "Explicit user-authorized external discovery: add_sources crawls URLs into a lab, research launches deep topic mapping (web + OpenAlex + citation graph), and counter_evidence searches the web for criticism and caveats.",
	}, t.harnessDiscover)

	addTool(s, &mcp.Tool{
		Name:        "harness_submit_claims",
		Annotations: changes("Submit claims through the deterministic quote gate", false),
		Description: "Submit candidate claims with verbatim quotes for deterministic verification against indexed chunks via facts.Locate. Only verbatim matches are persisted to the fact ledger; mismatches and unindexed URLs are rejected with explicit reasons.",
	}, t.harnessSubmitClaims)

	addTool(s, &mcp.Tool{
		Name:        "harness_submit_synthesis",
		Annotations: changes("Write back verified synthesis to a thread or encyclopedia", false),
		Description: "Validate inline [n] citations and cited URLs against accessible indexed pages, verify target ownership, and write grounded synthesis into a research thread turn (kind: thread_turn) or topic encyclopedia entry (kind: encyclopedia).",
	}, t.harnessSubmitSynthesis)

	addTextTool(s, &mcp.Tool{
		Name:        "harness_conflicts",
		Annotations: readOnly("Inspect contradictions and corpus fragility"),
		Description: "Inspect contradictions, evidence-graph anomalies, corpus health/entropy metrics, and load-bearing source fragility for a topic (lab_id).",
	}, t.harnessConflicts)

	addTextTool(s, &mcp.Tool{
		Name:        "harness_threads",
		Annotations: changes("Manage and query research threads", false),
		Description: "Unified research thread tool supporting action: list, read, create, or ask (multi-turn grounded Q&A with follow-up context and evidence rail; never auto-fetches from the web).",
	}, t.harnessThreads)

	addTextTool(s, &mcp.Tool{
		Name:        "harness_atlas",
		Annotations: readOnly("Navigate topics, tags, backlinks, and knowledge atlas"),
		Description: "Unified brain and atlas tool supporting action: topics (owned topics with counts), tags (canonical tags), backlinks (automatic Zettelkasten cross-topic links), or graph (whole-brain atlas hubs, bridges, and cross-topic contradictions).",
	}, t.harnessAtlas)

	addTextTool(s, &mcp.Tool{
		Name:        "harness_export",
		Annotations: readOnly("Export PRISMA, Obsidian summary, BibTeX, or CSL-JSON"),
		Description: "Unified export tool supporting format: prisma (lab protocol and PRISMA screening funnel), obsidian_summary (vault summary with topics, claims, and wikilinks), bibtex, or csljson.",
	}, t.harnessExport)
}

// ---- 1. harness_brief ----

type harnessBriefInput struct {
	Query       string   `json:"query" jsonschema:"the research question or search query"`
	IncludeTags []string `json:"include_tags,omitempty" jsonschema:"optional tags to include in scope"`
	ExcludeTags []string `json:"exclude_tags,omitempty" jsonschema:"optional tags to exclude from scope (always overrides include)"`
	MatchMode   string   `json:"match_mode,omitempty" jsonschema:"how multiple include tags combine: any (default) or all"`
	LabID       string   `json:"lab_id,omitempty" jsonschema:"optional topic/lab UUID to scope the brief"`
	Limit       int      `json:"limit,omitempty" jsonschema:"maximum ranked snippets to return (1-50, default 10)"`
}

func (t *mcpTools) harnessBrief(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in harnessBriefInput) (harness.Brief, error) {
	req := harness.BriefRequest{
		Query:       in.Query,
		IncludeTags: in.IncludeTags,
		ExcludeTags: in.ExcludeTags,
		MatchMode:   in.MatchMode,
		LabID:       in.LabID,
		Limit:       in.Limit,
	}

	timeout := t.cfg.RequestTimeout
	if timeout <= 0 {
		timeout = defaultHarnessWritebackTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if t.harnessAPI != nil && t.harnessAPI.service != nil {
		return t.harnessAPI.service.BuildBrief(runCtx, user.ID, req)
	}

	// Fallback when no dedicated HarnessService was wired: compose BriefService
	// directly over the server's brain resolver and hybrid searcher.
	if t.searcher == nil {
		return harness.Brief{}, errors.New("search is not available on this server")
	}

	var opts []harness.BriefOption
	if t.brain != nil && t.brain.service != nil {
		opts = append(opts, harness.WithBrain(t.brain.service))
	}

	fallback := harness.NewBriefService(t.searcher, opts...)
	return fallback.BuildBrief(runCtx, user.ID, req)
}

// ---- 2. harness_discover ----

type harnessDiscoverInput struct {
	Action           string   `json:"action" jsonschema:"discovery action: add_sources, research, or counter_evidence"`
	LabID            string   `json:"lab_id,omitempty" jsonschema:"topic/lab UUID (required for add_sources and research; optional for counter_evidence)"`
	URLs             []string `json:"urls,omitempty" jsonschema:"source URLs to crawl (required for action=add_sources)"`
	Request          string   `json:"request,omitempty" jsonschema:"focus prompt for action=research"`
	Found            *int     `json:"found,omitempty" jsonschema:"max works to screen for action=research"`
	Read             *int     `json:"read,omitempty" jsonschema:"max kept works to crawl for action=research"`
	Work             string   `json:"work,omitempty" jsonschema:"single work UUID for citation-following in action=research"`
	Subtopic         string   `json:"subtopic,omitempty" jsonschema:"single subtopic UUID to focus on in action=research"`
	Claim            string   `json:"claim,omitempty" jsonschema:"claim to challenge (required for action=counter_evidence)"`
	Context          string   `json:"context,omitempty" jsonschema:"optional context for action=counter_evidence"`
	ExcludeURL       string   `json:"exclude_url,omitempty" jsonschema:"optional URL to exclude in action=counter_evidence"`
	IngestChallenges bool     `json:"ingest_challenges,omitempty" jsonschema:"when true with lab_id, ingest up to 3 challenging URLs in action=counter_evidence"`
}

func (t *mcpTools) harnessDiscover(ctx context.Context, user auth.User, call *mcp.CallToolRequest, in harnessDiscoverInput) (string, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "add_sources":
		if strings.TrimSpace(in.LabID) == "" {
			return "", errors.New("lab_id is required for action add_sources")
		}
		if len(in.URLs) == 0 {
			return "", errors.New("urls is required for action add_sources")
		}
		view, err := t.addSources(ctx, user, call, addSourcesInput{Lab: in.LabID, URLs: in.URLs})
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "# Sources Added to Lab %s\n\n", view.Lab.ID)
		fmt.Fprintf(&b, "- Added URLs: %d\n- Total lab sources: %d\n", len(in.URLs), len(view.Sources))
		for _, u := range in.URLs {
			if trimmed := strings.TrimSpace(u); trimmed != "" {
				fmt.Fprintf(&b, "- %s\n", trimmed)
			}
		}
		return b.String(), nil

	case "research":
		if strings.TrimSpace(in.LabID) == "" {
			return "", errors.New("lab_id is required for action research")
		}
		run, err := t.startResearch(ctx, user, call, researchInput{
			Lab:      in.LabID,
			Request:  in.Request,
			Found:    in.Found,
			Read:     in.Read,
			Work:     in.Work,
			Subtopic: in.Subtopic,
		})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("# Research Run Started\n\n- Run ID: %s\n- Lab ID: %s\n- Status: %s\n- Budget: found=%d, read=%d\n",
			run.ID, strings.TrimSpace(in.LabID), run.Status, run.Budget.Found, run.Budget.Read), nil

	case "counter_evidence":
		claim := strings.TrimSpace(in.Claim)
		if claim == "" {
			claim = strings.TrimSpace(in.Request)
		}
		if claim == "" {
			return "", errors.New("claim is required for action counter_evidence")
		}
		return t.findCounterEvidence(ctx, user, call, findCounterEvidenceInput{
			Claim:            claim,
			Context:          in.Context,
			ExcludeURL:       in.ExcludeURL,
			Lab:              in.LabID,
			IngestChallenges: in.IngestChallenges,
		})

	default:
		return "", errors.New("action must be add_sources, research, or counter_evidence")
	}
}

// ---- 3. harness_submit_claims ----

type harnessSubmitClaimsInput struct {
	Claims    []harness.ClaimInput `json:"claims" jsonschema:"list of candidate claims with url, claim, quote, and optional about/agent_name/model"`
	AgentName string               `json:"agent_name,omitempty" jsonschema:"external agent identifier stamped on accepted facts"`
	Model     string               `json:"model,omitempty" jsonschema:"external model name stamped on accepted facts"`
}

func (t *mcpTools) harnessSubmitClaims(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in harnessSubmitClaimsInput) (harness.ClaimGateResult, error) {
	if t.harnessAPI == nil || t.harnessAPI.service == nil {
		return harness.ClaimGateResult{}, errors.New("harness write-back is not available on this server")
	}

	runCtx, cancel := context.WithTimeout(ctx, t.harnessAPI.reqTimeout())
	defer cancel()

	return t.harnessAPI.service.SubmitClaims(runCtx, user.ID, harness.ClaimSubmission{
		Claims:    in.Claims,
		AgentName: in.AgentName,
		Model:     in.Model,
	})
}

// ---- 4. harness_submit_synthesis ----

type harnessSubmitSynthesisInput struct {
	Kind      string   `json:"kind" jsonschema:"write-back destination: thread_turn or encyclopedia"`
	TargetID  string   `json:"target_id" jsonschema:"research thread UUID (for thread_turn) or topic/lab UUID (for encyclopedia)"`
	Question  string   `json:"question,omitempty" jsonschema:"question prompt (thread_turn) or optional entry title (encyclopedia)"`
	Body      string   `json:"body" jsonschema:"grounded markdown body with inline [n] citations matching cited_urls"`
	CitedURLs []string `json:"cited_urls,omitempty" jsonschema:"ordered source URLs corresponding to inline [1]..[n] citations"`
	AgentName string   `json:"agent_name,omitempty" jsonschema:"external agent identifier stamped on the write-back"`
	Model     string   `json:"model,omitempty" jsonschema:"external model name stamped on the write-back"`
}

func (t *mcpTools) harnessSubmitSynthesis(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in harnessSubmitSynthesisInput) (harness.SynthesisGateResult, error) {
	if t.harnessAPI == nil || t.harnessAPI.service == nil {
		return harness.SynthesisGateResult{}, errors.New("harness write-back is not available on this server")
	}

	runCtx, cancel := context.WithTimeout(ctx, t.harnessAPI.reqTimeout())
	defer cancel()

	return t.harnessAPI.service.SubmitSynthesis(runCtx, user.ID, harness.SynthesisSubmission{
		Kind:      in.Kind,
		TargetID:  in.TargetID,
		Question:  in.Question,
		Body:      in.Body,
		CitedURLs: in.CitedURLs,
		AgentName: in.AgentName,
		Model:     in.Model,
	})
}

// ---- 5. harness_conflicts ----

type harnessConflictsInput struct {
	LabID string `json:"lab_id" jsonschema:"topic/lab UUID to inspect for contradictions, health/entropy, and source fragility"`
	Focus string `json:"focus,omitempty" jsonschema:"optional evidence-graph focus: all, contested (default), echo_chambers, single_source, cross_language, or zombies"`
}

func (t *mcpTools) harnessConflicts(ctx context.Context, user auth.User, call *mcp.CallToolRequest, in harnessConflictsInput) (string, error) {
	labID := strings.TrimSpace(in.LabID)
	if labID == "" {
		return "", errors.New("lab_id is required")
	}

	focus := strings.TrimSpace(in.Focus)
	if focus == "" {
		focus = graphFocusContested
	}

	var sections []string

	if t.facts != nil {
		graphText, err := t.evidenceGraph(ctx, user, call, evidenceGraphInput{Lab: labID, Focus: focus})
		if err != nil {
			return "", err
		}
		sections = append(sections, strings.TrimSpace(graphText))
	}

	if t.diagnostics != nil && t.diagnostics.service != nil && t.labs != nil && t.labs.service != nil {
		healthText, err := t.labHealth(ctx, user, call, labHealthInput{Lab: labID})
		if err != nil {
			return "", err
		}
		sections = append(sections, strings.TrimSpace(healthText))
	}

	if len(sections) == 0 {
		return "", errors.New("neither fact ledger nor diagnostics are available on this server")
	}

	return strings.Join(sections, "\n\n---\n\n") + "\n", nil
}

// ---- 6. harness_threads ----

type harnessThreadsInput struct {
	Action      string   `json:"action" jsonschema:"thread action: list, read, create, or ask"`
	ThreadID    string   `json:"thread_id,omitempty" jsonschema:"research thread UUID (required for read; optional for ask)"`
	Title       string   `json:"title,omitempty" jsonschema:"optional thread title (for create or ask when starting a new thread)"`
	Question    string   `json:"question,omitempty" jsonschema:"question to ask inside the thread (required for action=ask)"`
	IncludeTags []string `json:"include_tags,omitempty" jsonschema:"optional scope include tags"`
	ExcludeTags []string `json:"exclude_tags,omitempty" jsonschema:"optional scope exclude tags"`
	MatchMode   string   `json:"match_mode,omitempty" jsonschema:"how multiple include tags combine: any (default) or all"`
	SearchOnly  bool     `json:"search_only,omitempty" jsonschema:"for action=ask, run hybrid retrieval without server LLM generation"`
	Limit       int      `json:"limit,omitempty" jsonschema:"for action=list, max threads to return (1-200)"`
}

func (t *mcpTools) harnessThreads(ctx context.Context, user auth.User, call *mcp.CallToolRequest, in harnessThreadsInput) (string, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "list":
		out, err := t.listThreads(ctx, user, call, listThreadsInput{Limit: in.Limit})
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "# Research Threads (%d)\n\n", len(out.Threads))
		if len(out.Threads) == 0 {
			b.WriteString("No research threads yet.\n")
			return b.String(), nil
		}
		for _, th := range out.Threads {
			title := oneLine(th.Title)
			if title == "" {
				title = "Untitled Research Thread"
			}
			fmt.Fprintf(&b, "- **%s** (`%s`) — %s, %s, scope: %s\n",
				title, th.ID, count(th.TurnCount, "turn"), count(th.SourceCount, "source"),
				formatThreadScope(th.IncludeTags, th.ExcludeTags, th.MatchMode))
		}
		return b.String(), nil

	case "read":
		if strings.TrimSpace(in.ThreadID) == "" {
			return "", errors.New("thread_id is required for action read")
		}
		return t.readThread(ctx, user, call, readThreadInput{Thread: in.ThreadID})

	case "create":
		if t.threads == nil || t.threads.service == nil {
			return "", errors.New("research threads are not available")
		}
		if err := brain.ValidateMatch(in.MatchMode); err != nil {
			return "", err
		}
		runCtx, cancel := context.WithTimeout(ctx, t.threads.reqTimeout())
		defer cancel()

		created, err := t.threads.service.Create(runCtx, user.ID, threads.CreateRequest{
			Title:       strings.TrimSpace(in.Title),
			IncludeTags: in.IncludeTags,
			ExcludeTags: in.ExcludeTags,
			MatchMode:   strings.TrimSpace(in.MatchMode),
		})
		if err != nil {
			return "", t.threadsFailed("create", err)
		}
		return fmt.Sprintf("# Research Thread Created\n\n- ID: %s\n- Title: %s\n- Scope: %s\n",
			created.ID.String(), oneLine(created.Title), formatThreadScope(created.IncludeTags, created.ExcludeTags, created.MatchMode)), nil

	case "ask":
		return t.threadAsk(ctx, user, call, threadAskInput{
			Question:    in.Question,
			Thread:      in.ThreadID,
			Title:       in.Title,
			IncludeTags: in.IncludeTags,
			ExcludeTags: in.ExcludeTags,
			Match:       in.MatchMode,
			SearchOnly:  in.SearchOnly,
		})

	default:
		return "", errors.New("action must be list, read, create, or ask")
	}
}

// ---- 7. harness_atlas ----

type harnessAtlasInput struct {
	Action  string   `json:"action" jsonschema:"atlas action: topics, tags, backlinks, or graph"`
	TopicID string   `json:"topic_id,omitempty" jsonschema:"topic/lab UUID (required for action=backlinks)"`
	Include []string `json:"include,omitempty" jsonschema:"optional topic UUIDs to include (for action=graph)"`
	Exclude []string `json:"exclude,omitempty" jsonschema:"optional topic UUIDs to exclude (for action=graph)"`
	Match   string   `json:"match,omitempty" jsonschema:"how include filters combine for action=graph: any (default) or all"`
}

func (t *mcpTools) harnessAtlas(ctx context.Context, user auth.User, call *mcp.CallToolRequest, in harnessAtlasInput) (string, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "topics":
		if t.brain != nil && t.brain.service != nil {
			runCtx, cancel := context.WithTimeout(ctx, t.brain.reqTimeout())
			defer cancel()

			topics, err := t.brain.service.ListTopics(runCtx, user.ID)
			if err != nil {
				return "", t.brainFailed(err)
			}
			var b strings.Builder
			fmt.Fprintf(&b, "# Topics (%d)\n\n", len(topics))
			if len(topics) == 0 {
				b.WriteString("No topics yet.\n")
				return b.String(), nil
			}
			for _, tp := range topics {
				tagPart := ""
				if len(tp.Tags) > 0 {
					hashed := make([]string, len(tp.Tags))
					for i, tg := range tp.Tags {
						hashed[i] = "#" + tg
					}
					tagPart = " | tags: " + strings.Join(hashed, " ")
				}
				fmt.Fprintf(&b, "- **%s** (`%s`) — %s, %s, %d contested%s\n",
					oneLine(tp.Name), tp.ID.String(), count(tp.PageCount, "source"), count(tp.ClaimCount, "claim"), tp.ContestedCount, tagPart)
			}
			return b.String(), nil
		}

		// Fall back to labs listing when brain service is not configured.
		out, err := t.listLabs(ctx, user, call, struct{}{})
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "# Topics (%d)\n\n", len(out.Labs))
		for _, l := range out.Labs {
			fmt.Fprintf(&b, "- **%s** (`%s`) — %s\n", oneLine(l.Name), l.ID, count(l.Pages, "page"))
		}
		return b.String(), nil

	case "tags":
		if t.brain == nil || t.brain.service == nil {
			return "", errors.New("brain is not available")
		}
		runCtx, cancel := context.WithTimeout(ctx, t.brain.reqTimeout())
		defer cancel()

		tags, err := t.brain.service.ListTags(runCtx, user.ID)
		if err != nil {
			return "", t.brainFailed(err)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "# Tags (%d)\n\n", len(tags))
		if len(tags) == 0 {
			b.WriteString("No tags yet.\n")
			return b.String(), nil
		}
		for _, tg := range tags {
			fmt.Fprintf(&b, "- `#%s` — %s, %s\n", tg.Tag, count(tg.TopicCount, "topic"), count(tg.PageCount, "source"))
		}
		return b.String(), nil

	case "backlinks":
		if strings.TrimSpace(in.TopicID) == "" {
			return "", errors.New("topic_id is required for action backlinks")
		}
		res, err := t.topicBacklinks(ctx, user, call, topicBacklinksInput{Topic: in.TopicID})
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "# Topic Backlinks (%s)\n\n", res.TopicID)
		if len(res.Backlinks) == 0 {
			b.WriteString("No cross-topic backlinks found.\n")
			return b.String(), nil
		}
		for _, bl := range res.Backlinks {
			fmt.Fprintf(&b, "- **%s** (`%s`) — score=%.2f (shared_tags=%d, shared_subjects=%d, shared_sources=%d)\n",
				oneLine(bl.TopicName), bl.TopicID, bl.Score, len(bl.SharedTags), len(bl.SharedSubjects), bl.SharedSources)
		}
		return b.String(), nil

	case "graph":
		return t.atlasGraph(ctx, user, call, atlasGraphInput{
			Include: in.Include,
			Exclude: in.Exclude,
			Match:   in.Match,
		})

	default:
		return "", errors.New("action must be topics, tags, backlinks, or graph")
	}
}

// ---- 8. harness_export ----

type harnessExportInput struct {
	Format string `json:"format" jsonschema:"export format: prisma, obsidian_summary, bibtex, or csljson"`
	LabID  string `json:"lab_id,omitempty" jsonschema:"topic/lab UUID (required for prisma; optional filter for obsidian_summary, bibtex, csljson)"`
}

func (t *mcpTools) harnessExport(ctx context.Context, user auth.User, call *mcp.CallToolRequest, in harnessExportInput) (string, error) {
	format := strings.ToLower(strings.TrimSpace(in.Format))
	switch format {
	case "prisma":
		if strings.TrimSpace(in.LabID) == "" {
			return "", errors.New("lab_id is required for format prisma")
		}
		return t.labProtocol(ctx, user, call, labProtocolInput{Lab: in.LabID})

	case "obsidian_summary", "bibtex", "csljson":
		if t.atlas == nil || t.atlas.atlas == nil {
			return "", errors.New("atlas is not available on this server")
		}

		topicID, ok := optionalID(strings.TrimSpace(in.LabID))
		if !ok {
			return "", labs.ErrNotFound
		}

		runCtx, cancel := context.WithTimeout(ctx, atlasTimeout)
		defer cancel()

		snap, graph, status, msg := t.atlas.loadFilteredExport(runCtx, user.ID, topicID)
		if status != 0 {
			return "", errors.New(msg)
		}

		switch format {
		case "obsidian_summary":
			vault := interop.VaultInputFromAtlas(snap, graph, time.Now().UTC())
			return obsidianSummaryText(vault, topicID), nil
		case "bibtex":
			items := interop.ZoteroItemsFromAtlas(snap, graph)
			return interop.ExportBibTeX(items), nil
		case "csljson":
			items := interop.ZoteroItemsFromAtlas(snap, graph)
			raw, err := interop.ExportCSLJSON(items)
			if err != nil {
				return "", fmt.Errorf("failed to export csljson: %w", err)
			}
			return string(raw), nil
		}
	}

	return "", errors.New("format must be prisma, obsidian_summary, bibtex, or csljson")
}

func obsidianSummaryText(v interop.VaultInput, topicID string) string {
	var b strings.Builder
	b.WriteString("# Obsidian Vault Summary\n\n")
	if topicID != "" {
		fmt.Fprintf(&b, "- Filtered topic: `%s`\n", topicID)
	}
	fmt.Fprintf(&b, "- Topics: %d | Sources: %d | Claims: %d\n", len(v.Topics), len(v.Sources), len(v.Claims))
	if topicID != "" {
		fmt.Fprintf(&b, "- Full ZIP download: `/api/export/obsidian?topic=%s`\n", topicID)
	} else {
		b.WriteString("- Full ZIP download: `/api/export/obsidian`\n")
	}

	if len(v.Topics) > 0 {
		b.WriteString("\n## Topic Notes\n")
		for _, tp := range v.Topics {
			tagStr := ""
			if len(tp.Tags) > 0 {
				tagStr = " (" + strings.Join(tp.Tags, ", ") + ")"
			}
			fmt.Fprintf(&b, "- [[%s]] (`%s`)%s\n", oneLine(tp.Name), tp.ID, tagStr)
		}
	}

	contested := 0
	for _, c := range v.Claims {
		if c.Contested {
			contested++
		}
	}
	if contested > 0 {
		fmt.Fprintf(&b, "\n## Contested Claims\n- %d claims flagged with active contradictions\n", contested)
	}

	return b.String()
}
