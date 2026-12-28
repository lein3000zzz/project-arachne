package searchapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/artifacts"
	"web-crawler/internal/auth"
	"web-crawler/internal/labs"
	"web-crawler/internal/questions"
	"web-crawler/internal/research"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/weblookup"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/zap"
)

const mcpPath = "/mcp"

const mcpInstructions = `arachne answers questions from web pages it has crawled, reviewed and indexed, citing each claim by its source; a claim the cited source does not bear out is marked, never hidden.
A lab is a topic with its sources: pages and sites the user (or you) added by address, crawled into the index. Answers and searches can be narrowed to labs, and reports are written from a lab's pages alone.
A lab's pages are digested in the background into facts, each resting on a sentence of its page, and compared across pages: find_facts reads them, with what agrees and what contradicts.
Researching a lab maps what exists on its topic - papers and web works found by search and by following citations, each judged, the kept ones read into the lab - and estimates how much is still unfound.
Use find_counter_evidence to test a claim against web criticism and caveats, and list_history/read_history to recall past searches and answers without re-running them.
Use report_proposals to review update suggestions when a report's cited sources have changed, and set_lab_watch to keep a lab's sources refreshed on a schedule.
Use evidence_graph to inspect a lab's contradictions, copy clusters, echo chambers, and zombie claims, and create_hypothesis/evaluate_hypothesis to test hypotheses against the fact ledger.
Use build_matrix and read_matrix to build and export quote-anchored evidence tables across a lab's sources in Markdown, CSV, or LaTeX.
Use usage_stats to inspect server LLM call/token usage and budget limits (globally or per lab), or to pause/resume background LLM loops live.
Use lab_protocol to read or update a lab's inclusion/exclusion protocol and inspect its PRISMA screening funnel, lab_health for corpus entropy and load-bearing source fragility, claim_provenance to trace a claim's epistemic chain, compare_answer to run Raw RAG vs Arachne Harness side-by-side, and decompose_question to split and verify multi-hop questions.
Use brain_scope_preview and brain_ask to query across the unified knowledge brain with tri-state topic include/exclude algebra (exclude always wins on overlap), topic_entry to read or refresh a topic's Living Encyclopedia (with frontier shelf, conflicts, and [[wikilinks]]), topic_agent_dispatch to launch parallel topic agent missions or list recent missions, list_briefings to review or scan proactive agent briefings, and atlas_graph to inspect the whole-brain Atlas (topic hubs, bridge sources, cross-topic contradictions, timeline frontier).
Use list_threads, read_thread, and thread_ask to conduct persistent multi-turn Research Threads with follow-up contextualization, auto-routing, and an aggregated Live Evidence Rail (sources, conflicts, counter-evidence); thread_ask never auto-fetches from the web and instead flags gaps with needs_web_lookup and suggested #tags.
Use list_bookmarks and save_bookmark for private personal bookmarks and reading collections (strictly separate from canonical agent-owned #tags), and topic_backlinks to inspect zero-LLM automatic Zettelkasten cross-topic links (shared_tags, shared_subjects, shared_sources, score).
Use knowledge_concepts to list, inspect, create, update, delete, bootstrap (zero-LLM from facts), or crystallize concepts and personal notes; use knowledge_graph to inspect the Atlas overview, ideas graph, Swanson-ABC hidden bridges, shortest paths, and create/remove typed concept relations; and use theme_hierarchy to view the theme DAG, detect overlaps, nest/unnest themes, or merge duplicate themes losslessly.
You steer, you never write what a lab knows: add sources by URL, ask, research, request reports. Long work (crawling sources, research, reports, matrices, topic agent missions) runs in the background: check on it with get_lab, read_map, read_report, read_matrix or topic_agent_dispatch.`

// mcpTools are the same services as the pages, as tools for agents that sign
// in with an API token. The token's user is the one acting: the labs, the
// model endpoint and the limits are theirs.
type mcpTools struct {
	logger      *zap.SugaredLogger
	cfg         Config
	searcher    Searcher
	answers     *answerHandler
	labs        *labsHandler
	research    *researchHandler
	artifacts   *artifactsHandler
	counter     *counterHandler
	hypotheses  *hypothesesHandler
	matrices    *matricesHandler
	protocol    *protocolHandler
	diagnostics *diagnosticsHandler
	harness     *harnessAnswerHandler
	harnessAPI  *harnessAPIHandler
	brain       *brainHandler
	topicAgent  *topicAgentHandler
	atlas       *atlasInteropHandler
	threads     *threadsHandler
	bookmarks   *bookmarksHandler
	knowledge   *knowledgeHandler
	history     HistoryService
	facts       FactService
	usage       UsageService
}

// Stateless: every call stands alone, so nothing is kept between calls and
// no session can be taken over by another token.
func newMCPHandler(signIn *authHandler, tools *mcpTools) http.Handler {
	fullServer := mcp.NewServer(&mcp.Implementation{Name: "arachne", Title: "arachne", Version: "1"}, &mcp.ServerOptions{Instructions: mcpInstructions})
	tools.register(fullServer)

	harnessServer := mcp.NewServer(&mcp.Implementation{Name: "arachne-harness", Title: "arachne harness", Version: "1"}, &mcp.ServerOptions{Instructions: harnessMCPInstructions})
	tools.registerHarnessProfile(harnessServer)

	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		if r != nil && strings.EqualFold(r.URL.Query().Get("profile"), "harness") {
			return harnessServer
		}
		return fullServer
	}, &mcp.StreamableHTTPOptions{Stateless: true, PropagateRequestCancellation: true})

	// Signed in already, by signIn.agent: this only hands the user to the
	// tools, the way the SDK passes it.
	user := func(ctx context.Context, _ string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		user, ok := auth.UserFrom(ctx)
		if !ok {
			return nil, mcpauth.ErrInvalidToken
		}

		return &mcpauth.TokenInfo{UserID: user.ID, Extra: map[string]any{mcpUserKey: user}}, nil
	}

	// API tokens do not expire; revoking one is what ends it.
	return signIn.agent(mcpauth.RequireBearerToken(user, &mcpauth.RequireBearerTokenOptions{AllowMissingExpiration: true})(handler))
}

const mcpUserKey = "user"

func mcpUser(call *mcp.CallToolRequest) (auth.User, bool) {
	if call.Extra == nil || call.Extra.TokenInfo == nil {
		return auth.User{}, false
	}

	user, ok := call.Extra.TokenInfo.Extra[mcpUserKey].(auth.User)

	return user, ok
}

// addTool registers a tool whose result is JSON; do's errors must be fit to
// show, as the agent reads them.
func addTool[In, Out any](s *mcp.Server, def *mcp.Tool, do func(ctx context.Context, user auth.User, call *mcp.CallToolRequest, in In) (Out, error)) {
	mcp.AddTool(s, def, func(ctx context.Context, call *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		var none Out

		user, ok := mcpUser(call)
		if !ok {
			return nil, none, errors.New("sign in first")
		}

		out, err := do(auth.WithUser(ctx, user), user, call, in)

		return nil, out, err
	})
}

// addTextTool registers a tool whose result is Markdown for the agent to
// read: an answer or a report, which JSON would only make longer.
func addTextTool[In any](s *mcp.Server, def *mcp.Tool, do func(ctx context.Context, user auth.User, call *mcp.CallToolRequest, in In) (string, error)) {
	mcp.AddTool(s, def, func(ctx context.Context, call *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		user, ok := mcpUser(call)
		if !ok {
			return nil, nil, errors.New("sign in first")
		}

		text, err := do(auth.WithUser(ctx, user), user, call, in)
		if err != nil {
			return nil, nil, err
		}

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	})
}

var no = false

func readOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, OpenWorldHint: &no}
}

// changes: adds to the user's labs or the shared base, never removes; web
// says it reaches out to the web.
func changes(title string, web bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, DestructiveHint: &no, OpenWorldHint: &web}
}

func (t *mcpTools) register(s *mcp.Server) {
	addTool(s, &mcp.Tool{Name: "search", Annotations: readOnly("Search the index"),
		Description: "Search the pages arachne has indexed - hybrid lexical and semantic, reranked - and return the best matches with a snippet each. No model writes anything: use ask for an answer."},
		t.search)
	addTextTool(s, &mcp.Tool{Name: "ask", Annotations: changes("Ask", true),
		Description: "Answer a question from indexed pages, citing them as [n], each claim checked against what it cites. Narrow to labs to answer from their pages first. With web, the web is searched and the best pages are read into the shared index first (minutes). Returns the answer in Markdown, its sources, the claims the sources do not bear out, and an answer id for save_answer."},
		t.ask)
	addTool(s, &mcp.Tool{Name: "list_labs", Annotations: readOnly("List labs"),
		Description: "List the user's labs: topics with their sources and how many pages are indexed."},
		t.listLabs)
	addTool(s, &mcp.Tool{Name: "get_lab", Annotations: readOnly("Show a lab"),
		Description: "Show a lab: how good its material is (usable pages, and what the rest is - set aside, duplicates, one site dominating), its sources and how far each one's crawl has come, its latest research and how complete its map looks, its reports, and the questions asked of it that it could not answer from its own pages."},
		t.getLab)
	addTool(s, &mcp.Tool{Name: "create_lab", Annotations: changes("Create a lab", true),
		Description: "Create a lab on a topic, optionally with sources to crawl (pages or sites, by URL). Crawling and indexing run in the background: check with get_lab."},
		t.createLab)
	addTool(s, &mcp.Tool{Name: "add_sources", Annotations: changes("Add sources to a lab", true),
		Description: "Add pages or sites, by URL, to a lab as sources. Each is crawled, reviewed and indexed in the background: check with get_lab."},
		t.addSources)
	addTool(s, &mcp.Tool{Name: "research", Annotations: changes("Research a lab's topic", true),
		Description: "Map what exists on a lab's topic: rounds of web and OpenAlex search and of following what kept works cite and what cites them; the model judges each work by what it shows, niche or famous, and the kept ones are read into the lab. Runs in the background, often tens of minutes, and stops when new rounds find little new. Give a work to follow that one work's citations alone, or a subtopic to research it alone. Check with get_lab; read the map with read_map."},
		t.startResearch)
	addTool(s, &mcp.Tool{Name: "set_work", Annotations: changes("Steer a work on the map", true),
		Description: "Keep, put aside (maybe) or drop a work on a lab's map, move it to another subtopic, or read it into the lab now. Your verdict stands over the model's, now and in later research."},
		t.setWork)
	addTextTool(s, &mcp.Tool{Name: "read_map", Annotations: readOnly("Read a lab's map"),
		Description: "Read a lab's research map as Markdown: its subtopics, the works kept in each with how they were found and whether they are read, how complete the map looks, and optionally what was dropped and why."},
		t.readMap)
	addTool(s, &mcp.Tool{Name: "draft_report", Annotations: readOnly("Draft a report outline"),
		Description: "Draft the outline of a report on a lab: a title and sections, each with what it is to cover. Nothing is written yet; pass the outline, changed as you like, to write_report."},
		t.draftReport)
	addTool(s, &mcp.Tool{Name: "write_report", Annotations: changes("Write a report", false),
		Description: "Write a report from a lab's pages alone, section by section, each claim checked. Give the sections from draft_report, or none to have them drafted. Runs in the background (minutes): read it with read_report."},
		t.writeReport)
	addTextTool(s, &mcp.Tool{Name: "read_report", Annotations: readOnly("Read a report"),
		Description: "Read a report or a saved answer as Markdown, with its sources and the claims they do not bear out. While it is being written, says how far it has come."},
		t.readReport)
	addTextTool(s, &mcp.Tool{Name: "find_facts", Annotations: readOnly("Find a lab's facts"),
		Description: "Read what a lab's pages assert, without asking a model: claims each resting on a sentence of its page, quoted word for word, with the page and its date. Facts saying the same on different pages come together, with how many independent texts state them (copies and quotations of one text count once) and the facts in the lab that contradict them. Find by meaning across languages, or list those agreed, contested or copied. Far shorter than reading the pages; quote the sentences, not the claims."},
		t.findFacts)
	addTool(s, &mcp.Tool{Name: "save_answer", Annotations: changes("Save an answer to a lab", false),
		Description: "Keep an answer from ask, as given and checked, in a lab, by the answer id ask returned. Answers are kept for an hour."},
		t.saveAnswer)
	addTextTool(s, &mcp.Tool{Name: "find_counter_evidence", Annotations: changes("Find counter-evidence", true),
		Description: "Search the web for criticism, refutations, caveats, and alternative explanations for a claim, grouped by stance (challenges, nuances, unclear, supports). Optionally adds up to 3 challenging URLs to a lab as single-page sources."},
		t.findCounterEvidence)
	addTool(s, &mcp.Tool{Name: "list_history", Annotations: readOnly("List search and answer history"),
		Description: "List the user's saved searches, answers, and web lookups, newest first, optionally filtered by query text, lab, or kind. Pass an entry id to read_history to inspect its saved snapshot."},
		t.listHistory)
	addTextTool(s, &mcp.Tool{Name: "read_history", Annotations: readOnly("Read a saved search or answer"),
		Description: "Read a saved search, answer, or web lookup snapshot as Markdown, by its id from list_history, without re-running retrieval or model calls."},
		t.readHistory)
	addTextTool(s, &mcp.Tool{Name: "report_proposals", Annotations: readOnly("Review drifted-claim update proposals"),
		Description: "Inspect claims in a report whose cited sources have changed since the report was written, returning current source excerpts and suggested updates as Markdown."},
		t.reportProposals)
	addTool(s, &mcp.Tool{Name: "set_lab_watch", Annotations: changes("Configure a lab's scheduled watch", false),
		Description: "Enable, change, or turn off a lab's scheduled source-refresh watch: 0 turns it off, or 24 (daily), 168 (weekly), or 720 (monthly) hours."},
		t.setLabWatch)
	addTextTool(s, &mcp.Tool{Name: "evidence_graph", Annotations: readOnly("Inspect a lab's evidence graph"),
		Description: "Inspect a lab's evidence graph: claim-source counts, contradictions, copy clusters, echo chambers, single-source claims, cross-language corroboration, and zombie claims, with verbatim quotes and source links. Filter with focus."},
		t.evidenceGraph)
	addTool(s, &mcp.Tool{Name: "list_hypotheses", Annotations: readOnly("List a lab's hypotheses"),
		Description: "List a lab's hypotheses with their status, notes, evaluation time, and evidence health counts when evaluated."},
		t.listHypotheses)
	addTool(s, &mcp.Tool{Name: "create_hypothesis", Annotations: changes("Create a lab hypothesis", false),
		Description: "Create a hypothesis in a lab to test against its fact ledger with evaluate_hypothesis."},
		t.createHypothesis)
	addTextTool(s, &mcp.Tool{Name: "evaluate_hypothesis", Annotations: changes("Evaluate a hypothesis against a lab's facts", false),
		Description: "Evaluate a hypothesis against a lab's fact ledger, updating its status and returning the full Markdown evidence dossier with verbatim source quotes."},
		t.evaluateHypothesis)
	addTool(s, &mcp.Tool{Name: "list_matrices", Annotations: readOnly("List a lab's evidence matrices"),
		Description: "List a lab's quote-anchored evidence matrices with their status, column count, and row count."},
		t.listMatrices)
	addTool(s, &mcp.Tool{Name: "build_matrix", Annotations: changes("Build a quote-anchored evidence matrix", false),
		Description: "Build a quote-anchored Source x Column evidence matrix from a lab's indexed pages. If columns are omitted, suggests columns from the lab and prompt first. Runs in the background: read it with read_matrix."},
		t.buildMatrix)
	addTextTool(s, &mcp.Tool{Name: "read_matrix", Annotations: readOnly("Read an evidence matrix"),
		Description: "Read a quote-anchored evidence matrix as Markdown (default, with quote anchors), CSV, or LaTeX. While it is building, reports its status."},
		t.readMatrix)
	addTextTool(s, &mcp.Tool{Name: "usage_stats", Annotations: changes("Show LLM usage and toggle background pause", false),
		Description: "Inspect server LLM call counts, prompt/completion/cached tokens, rolling budget limits, and background pause status (globally or for one lab). Optionally set pause_background to pause or resume background LLM loops (digest, relate) live."},
		t.usageStats)
	addTextTool(s, &mcp.Tool{Name: "lab_protocol", Annotations: changes("Read or update a lab's protocol and PRISMA funnel", false),
		Description: "Read a lab's research inclusion/exclusion protocol and live PRISMA screening funnel summary. When optional protocol fields (research_question, inclusion_criteria, exclusion_criteria, min_year, max_year, languages, source_types, notes) are supplied, updates those fields first."},
		t.labProtocol)
	addTextTool(s, &mcp.Tool{Name: "lab_health", Annotations: readOnly("Inspect a lab's corpus health and source fragility"),
		Description: "Return a lab's Corpus Health & Information-Theoretic Entropy scorecard (domain/language Shannon entropy, evenness, effective domains 2^H, Gini concentration, copy-inflation ratio, temporal recency, review audit, health warnings) and top load-bearing fragile sources."},
		t.labHealth)
	addTextTool(s, &mcp.Tool{Name: "claim_provenance", Annotations: readOnly("Trace a claim's epistemic provenance chain"),
		Description: "Return the unified epistemic provenance chain for a claim in a lab (by fact_id or url plus optional quote): independent support cluster with collapsed duplicates, opposing contradictions, zombie alerts, and downstream hypothesis/report impact."},
		t.claimProvenance)
	addTextTool(s, &mcp.Tool{Name: "compare_answer", Annotations: readOnly("Compare Raw RAG vs Arachne Harness"),
		Description: "Run a side-by-side Raw RAG vs Arachne Harness comparison for a question in a lab, returning both arms, claim verification, conflicts, abstention signals, and a deterministic diff."},
		t.compareAnswer)
	addTextTool(s, &mcp.Tool{Name: "decompose_question", Annotations: readOnly("Decompose and verify a multi-hop question"),
		Description: "Decompose a complex question in a lab into atomic sub-questions, verify each hop against the Fact Ledger (supported, contested, or insufficient), and return the grounded synthesis and per-hop trace."},
		t.decomposeQuestion)
	addTextTool(s, &mcp.Tool{Name: "brain_ask", Annotations: readOnly("Ask the unified knowledge brain"),
		Description: "Ask a question across the user's unified knowledge brain with optional tri-state topic scope algebra (include/exclude/match: any|all, where exclude always overrides include on overlapping sources) and mode (answer, compare, or decompose)."},
		t.brainAsk)
	addTool(s, &mcp.Tool{Name: "brain_scope_preview", Annotations: readOnly("Preview tri-state brain scope"),
		Description: "Preview how a tri-state topic scope (include, exclude, match: any|all) resolves across owned topics, returning matching sources, matching claims, and excluded_overlap_pages."},
		t.brainScopePreview)
	addTextTool(s, &mcp.Tool{Name: "topic_entry", Annotations: changes("Read or refresh a topic's Living Encyclopedia", false),
		Description: "Read a topic's Living Encyclopedia entry with its frontier shelf, active conflicts, and [[wikilinks]]. Set refresh: true to recompile and persist it (deterministic by default; set use_llm: true for optional LLM polish)."},
		t.topicEntry)
	addTool(s, &mcp.Tool{Name: "topic_agent_dispatch", Annotations: changes("Dispatch or list topic agent missions", true),
		Description: "Dispatch a parallel Topic Agent mission on a topic with an instruction, optional action (auto, curate, research, counter_evidence, scan_briefings), and optional intent_preset/custom_intent, or set list_missions: true to inspect recent missions."},
		t.topicAgentDispatch)
	addTool(s, &mcp.Tool{Name: "list_briefings", Annotations: changes("List or scan proactive agent briefings", false),
		Description: "List proactive Agent Briefings (unread first) with optional status (unread|read|dismissed) and topic filters, or set scan: true to run a fresh zero-LLM scan across all owned topics first."},
		t.listBriefings)
	addTextTool(s, &mcp.Tool{Name: "atlas_graph", Annotations: readOnly("Inspect the global knowledge atlas"),
		Description: "Inspect the whole-brain Atlas summary — topic hubs, topic bridges, bridge sources, cross-topic contradictions, and timeline frontier — with optional tri-state include/exclude/match filters."},
		t.atlasGraph)
	addTool(s, &mcp.Tool{Name: "list_threads", Annotations: readOnly("List research threads"),
		Description: "List the user's Research Threads with ID, title, scope #tags, turn count, source count, promoted topic ID, and updated_at."},
		t.listThreads)
	addTextTool(s, &mcp.Tool{Name: "read_thread", Annotations: readOnly("Read a research thread"),
		Description: "Read a Research Thread by ID: all turns, resolved follow-up queries, answers, gap/needs_web_lookup notes, and the aggregated Live Evidence Rail (sources, conflicts, counters)."},
		t.readThread)
	addTextTool(s, &mcp.Tool{Name: "thread_ask", Annotations: changes("Ask inside a research thread", false),
		Description: "Ask a question or follow-up inside a Research Thread (creates a new thread when thread is omitted). Supports include_tags, exclude_tags, match (any|all), and search_only. Never auto-fetches from the web; reports needs_web_lookup and suggested #tags when indexed evidence is weak or missing."},
		t.threadAsk)
	addTool(s, &mcp.Tool{Name: "list_bookmarks", Annotations: readOnly("List personal bookmarks"),
		Description: "List the user's private personal bookmarks and collections, optionally filtered by kind (topic, source, claim, thread) and collection. Personal bookmarks are separate from canonical agent-owned #tags."},
		t.listBookmarks)
	addTool(s, &mcp.Tool{Name: "save_bookmark", Annotations: changes("Save a personal bookmark", false),
		Description: "Save or update a private personal bookmark (topic, source, claim, or thread) with optional URL, collection folder, and note. Personal bookmarks never modify canonical agent-owned #tags."},
		t.saveBookmark)
	addTool(s, &mcp.Tool{Name: "topic_backlinks", Annotations: readOnly("Inspect automatic topic backlinks"),
		Description: "Return zero-LLM automatic Zettelkasten cross-topic backlinks for a topic UUID, scored by shared_tags, shared_subjects, shared_sources, shared_domains, shared_citations, and shared_claims."},
		t.topicBacklinks)
	addTextTool(s, &mcp.Tool{Name: "knowledge_concepts", Annotations: changes("Manage knowledge concepts and user notes", false),
		Description: "Read, write, bootstrap, and crystallize knowledge concepts and personal user notes (action: list, get, create, update, delete, bootstrap, or crystallize). Verified concepts require grounded sources or facts; personal user_note entries remain strictly separated."},
		t.knowledgeConcepts)
	addTextTool(s, &mcp.Tool{Name: "knowledge_graph", Annotations: changes("Inspect and link the knowledge graph", false),
		Description: "Inspect the conceptual knowledge graph and manage typed concept edges (action: overview, ideas, hidden, questions, path, link, or unlink), including Swanson-ABC hidden bridges, the ledger of open questions, and shortest-path discovery."},
		t.knowledgeGraph)
	addTextTool(s, &mcp.Tool{Name: "theme_hierarchy", Annotations: changes("Inspect and organize theme hierarchy", false),
		Description: "Inspect and organize the theme DAG hierarchy (action: hierarchy, overlaps, nest, unnest, or merge) with cycle protection, deterministic overlap detection, and lossless theme merging."},
		t.themeHierarchy)
}

// progressOf reports how a long call is going when the agent asked to hear.
func progressOf(ctx context.Context, call *mcp.CallToolRequest) func(string) {
	token := call.Params.GetProgressToken()
	if token == nil || call.Session == nil {
		return func(string) {}
	}

	var (
		mu sync.Mutex
		n  float64
	)

	return func(message string) {
		mu.Lock()
		defer mu.Unlock()

		n++
		_ = call.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: n, Message: message})
	}
}

// ---- search ----

type searchInput struct {
	Query string   `json:"query" jsonschema:"what to look for"`
	Labs  []string `json:"labs,omitempty" jsonschema:"search only the pages of these labs, by id from list_labs"`
	Site  string   `json:"site,omitempty" jsonschema:"only pages of this host, e.g. go.dev"`
	Limit int      `json:"limit,omitempty" jsonschema:"how many results, 10 by default"`
}

type searchResult struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	Site    string `json:"site"`
	Snippet string `json:"snippet"`
}

type searchOutput struct {
	Results []searchResult `json:"results"`
}

func (t *mcpTools) search(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in searchInput) (searchOutput, error) {
	limit := orDefault(in.Limit, t.cfg.DefaultLimit)
	if limit < 1 || limit > t.cfg.MaxLimit {
		return searchOutput{}, fmt.Errorf("limit must be between 1 and %d", t.cfg.MaxLimit)
	}

	ctx, cancel := context.WithTimeout(ctx, t.cfg.RequestTimeout)
	defer cancel()

	req := retrieval.Request{Query: in.Query, Host: in.Site, Mode: retrieval.ModeHybrid, Limit: limit}

	if len(in.Labs) > 0 {
		urls, err := labPages(ctx, t.labs.service, user.ID, in.Labs)
		if err != nil {
			return searchOutput{}, t.labFailed(err)
		}

		req.URLs = urls
	}

	results, err := t.searcher.Search(ctx, req)
	if err != nil {
		_, message := searchFailure(t.logger, req, err)
		return searchOutput{}, errors.New(message)
	}

	out := searchOutput{Results: make([]searchResult, len(results))}
	for i, r := range results {
		out.Results[i] = searchResult{URL: r.URL, Title: r.Title, Site: r.Host, Snippet: r.Snippet}
	}

	return out, nil
}

func orDefault(v, fallback int) int {
	if v == 0 {
		return fallback
	}

	return v
}

// ---- ask ----

type askInput struct {
	Question string   `json:"question" jsonschema:"the question, in plain words"`
	Labs     []string `json:"labs,omitempty" jsonschema:"answer from these labs' pages first, by id from list_labs; the shared index fills in when they hold too little"`
	Web      bool     `json:"web,omitempty" jsonschema:"search the web and read the best pages into the index before answering; takes minutes"`
	NoCheck  bool     `json:"no_check,omitempty" jsonschema:"skip checking each claim against its sources: faster, but claims the sources do not bear out go unmarked"`
}

func (t *mcpTools) ask(ctx context.Context, user auth.User, call *mcp.CallToolRequest, in askInput) (string, error) {
	a := t.answers

	switch {
	case a.answerer == nil:
		return "", errors.New("answering is not configured")
	case in.Web && a.web == nil:
		return "", weblookup.ErrUnavailable
	}

	timeout := a.timeout
	if in.Web {
		timeout += a.webTimeout
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	progress := progressOf(ctx, call)

	req := answer.Request{Query: strings.TrimSpace(in.Question), OwnerID: user.ID, Mode: retrieval.ModeHybrid}
	if req.Query == "" {
		return "", retrieval.ErrEmptyQuery
	}

	if len(in.Labs) > 0 {
		urls, err := labPages(ctx, t.labs.service, user.ID, in.Labs)
		if err != nil {
			return "", t.labFailed(err)
		}

		req.LabURLs = urls
	}

	var looked webLook

	if in.Web {
		looked = t.lookOnTheWeb(ctx, user, &req, progress)
		if errors.Is(ctx.Err(), context.Canceled) {
			return "", ctx.Err()
		}
	}

	// After any look on the web, whose pages are reviewed with the model.
	defer a.hold(ctx)()

	progress("reading the sources")

	res, err := a.answerer.Answer(ctx, req, answer.Events{Sources: func(list []answer.Source) error {
		progress("writing the answer from " + count(len(list), "source"))
		return nil
	}})

	var labIDs []string
	for _, raw := range in.Labs {
		if id, ok := parseID(raw); ok {
			labIDs = append(labIDs, id)
		}
	}

	a.askedOf(ctx, labIDs, req, res, err)

	if err != nil {
		_, message := a.failure(req, err)
		if in.Web {
			message += "; " + looked.said()
		}

		return "", errors.New(message)
	}

	check := a.answerer.Verifying() && !in.NoCheck
	id := a.recent.add(user.ID, req.Query, res, !check)

	var (
		claims    []answer.Claim
		conflicts []answer.Conflict
		broke     bool
	)

	if check {
		progress("checking the claims")

		done := 0

		v, err := a.answerer.Verify(ctx, res, answer.VerifyEvents{
			Claims: func(_ []answer.Part, list []answer.Claim) error {
				progress("checking " + count(len(list), "claim"))
				return nil
			},
			Claim: func(int, answer.Claim) error {
				done++
				progress("checked " + count(done, "claim"))

				return nil
			},
			Conflicts: func([]answer.Conflict) error {
				progress("compared the sources")
				return nil
			},
		})
		if err != nil {
			t.logger.Warnw("Verifying an answer failed", "error", err)

			broke = true
		}

		claims, conflicts = v.Claims, v.Conflicts
		a.recent.check(id, v)
	}

	return answerText(res, claims, conflicts, check, broke, looked, in.Web, id), nil
}

// webLook is what looking on the web gave: the pages read, or why none.
type webLook struct {
	pages   []string
	failure string
}

func (w webLook) said() string {
	switch {
	case w.failure != "":
		return "looked on the web: " + w.failure
	case len(w.pages) == 0:
		return "looked on the web: no page could be read"
	}

	return "looked on the web: read " + count(len(w.pages), "page")
}

// lookOnTheWeb reads the web for the question into the index and has the
// answer read those pages first. When the web gives nothing, the index
// answers as it would have.
func (t *mcpTools) lookOnTheWeb(ctx context.Context, user auth.User, req *answer.Request, progress func(string)) webLook {
	progress("searching the web")

	pages, err := t.answers.web.Look(ctx, user.ID, req.Query, weblookup.Events{
		Searched: func(_ string, found []weblookup.Found, _ map[string]string) error {
			picked := 0
			for _, f := range found {
				if f.Read {
					picked++
				}
			}

			progress(fmt.Sprintf("searched the web: %d results, reading %d", len(found), picked))

			return nil
		},
		Reading: func(reading []weblookup.Reading) error {
			ended := 0
			for _, r := range reading {
				if weblookup.Ended(r.State) {
					ended++
				}
			}

			progress(fmt.Sprintf("reading the web: %d of %d pages done", ended, len(reading)))

			return nil
		},
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return webLook{}
		}

		return webLook{failure: t.answers.webFailure(err)}
	}

	for _, p := range pages {
		if !slices.Contains(req.LabURLs, p) {
			req.LabURLs = append(req.LabURLs, p)
		}
	}

	req.Fresh = len(pages) > 0

	return webLook{pages: pages}
}

// answerText is the answer as the agent reads it: the Markdown, where each
// source came from, and the claims the sources did not bear out - the marks
// a page shows, in words.
func answerText(res answer.Result, claims []answer.Claim, conflicts []answer.Conflict, checked, broke bool, looked webLook, web bool, id string) string {
	var b strings.Builder

	b.WriteString(strings.TrimSpace(res.Answer))
	b.WriteString("\n\n")

	if res.Weak {
		b.WriteString("Note: nothing clearly relevant was found, so the sources may not answer the question.\n\n")
	}

	if len(res.Sources) > 0 {
		b.WriteString("Sources:\n")

		for _, s := range res.Sources {
			from := "shared index"

			switch {
			case slices.Contains(looked.pages, s.URL):
				from = "web, read just now"
			case s.InLab:
				from = "lab"
			}

			title := s.Title
			if title == "" {
				title = s.URL
			}

			fmt.Fprintf(&b, "[%d] %s <%s> (%s)\n", s.N, oneLine(title), s.URL, from)
		}

		b.WriteString("\n")
	}

	switch {
	case !checked:
		b.WriteString("The claims were not checked against their sources.\n")
	case broke:
		b.WriteString("The claims could not be checked against their sources.\n")
	default:
		b.WriteString(claimSummary(claims))
		b.WriteString(conflictSummary(conflicts))
	}

	if web {
		said := looked.said()
		b.WriteString(strings.ToUpper(said[:1]) + said[1:] + ".\n")
	}

	if id != "" {
		fmt.Fprintf(&b, "\nAnswer id: %s (save_answer keeps it in a lab, for the next hour).\n", id)
	}

	return b.String()
}

// conflictSummary names the sources that say different things about one
// point, each in its own words: the answer may have taken one side.
func conflictSummary(conflicts []answer.Conflict) string {
	if len(conflicts) == 0 {
		return ""
	}

	var b strings.Builder

	b.WriteString("Sources that disagree:\n")

	for _, c := range conflicts {
		fmt.Fprintf(&b, "- on %s: [%d] %q, but [%d] %q\n", c.About, c.A, c.QuoteA, c.B, c.QuoteB)
	}

	return b.String()
}

func claimSummary(claims []answer.Claim) string {
	if len(claims) == 0 {
		return "No sentence cites a source, so there were no claims to check.\n"
	}

	counts := map[answer.Verdict]int{}
	for _, c := range claims {
		counts[c.Verdict]++
	}

	var said []string

	for _, v := range []struct {
		verdict answer.Verdict
		name    string
	}{{answer.Supported, "supported"}, {answer.Partly, "partly supported"}, {answer.Unsupported, "not supported"}, {answer.Unchecked, "unchecked"}} {
		if counts[v.verdict] > 0 {
			said = append(said, fmt.Sprintf("%d %s", counts[v.verdict], v.name))
		}
	}

	var b strings.Builder

	fmt.Fprintf(&b, "Checked %s against what they cite: %s.\n", count(len(claims), "claim"), strings.Join(said, ", "))

	for _, c := range claims {
		if c.Verdict != answer.Unsupported && c.Verdict != answer.Partly {
			continue
		}

		fmt.Fprintf(&b, "- %s: %q %s", map[answer.Verdict]string{answer.Unsupported: "Not supported", answer.Partly: "Partly"}[c.Verdict], c.Text, cites(c.Cites))

		if c.Note != "" {
			fmt.Fprintf(&b, " (%s)", c.Note)
		}

		b.WriteString("\n")
	}

	return b.String()
}

func cites(ns []int) string {
	var b strings.Builder
	for _, n := range ns {
		fmt.Fprintf(&b, "[%d]", n)
	}

	return b.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}

	return strconv.Itoa(n) + " " + noun + "s"
}

// ---- labs ----

type labInput struct {
	Lab string `json:"lab" jsonschema:"the lab's id, from list_labs"`
}

type labSummary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Topic   string `json:"topic"`
	Sources int    `json:"sources"`
	// Indexed or set aside on review.
	Pages     int       `json:"pages"`
	SetAside  int       `json:"set_aside"`
	UpdatedAt time.Time `json:"updated_at"`
}

func summaryOf(l labs.Lab) labSummary {
	return labSummary{ID: l.ID, Name: l.Name, Topic: l.Topic, Sources: l.Sources, Pages: l.Pages, SetAside: l.SetAside, UpdatedAt: l.UpdatedAt}
}

type listLabsOutput struct {
	Labs []labSummary `json:"labs"`
}

func (t *mcpTools) listLabs(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, _ struct{}) (listLabsOutput, error) {
	if t.labs.service == nil {
		return listLabsOutput{}, errors.New("labs are not available")
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	list, err := t.labs.service.List(ctx, user.ID)
	if err != nil {
		return listLabsOutput{}, t.labFailed(err)
	}

	out := listLabsOutput{Labs: make([]labSummary, len(list))}
	for i, l := range list {
		out.Labs[i] = summaryOf(l)
	}

	return out, nil
}

type sourceView struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	URL   string `json:"url"`
	Pages int    `json:"pages"`
	// The latest crawl's status: queued, running, indexing, finished, dropped
	// or stalled; empty before the first.
	Crawl string `json:"crawl,omitempty"`
	Note  string `json:"note,omitempty"`
}

type researchView struct {
	Status  string `json:"status"`
	Stopped string `json:"stopped,omitempty"`
	Error   string `json:"error,omitempty"`
	Rounds  int    `json:"rounds"`
	Works   int    `json:"works"`
	Kept    int    `json:"kept"`
	Pending int    `json:"not_yet_judged"`
	Read    int    `json:"read"`
	InIndex int    `json:"in_index"`
	// The estimated share of the kept works that exist that are found: rough,
	// and likely optimistic.
	Coverage *float64 `json:"coverage,omitempty"`
}

func researchOf(m research.Map) *researchView {
	if m.Run == nil {
		return nil
	}

	c := m.Coverage
	v := &researchView{Status: m.Run.Status, Stopped: m.Run.Stopped, Error: m.Run.Error, Rounds: len(m.Run.Rounds), Works: c.Works, Kept: c.Kept,
		Pending: c.Pending, Read: c.Read, InIndex: c.In}

	if c.Estimate != nil {
		v.Coverage = &c.Estimate.Share
	}

	return v
}

type reportView struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Status    string    `json:"status,omitempty"`
	Version   int       `json:"version,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

func reportOf(a artifacts.Artifact) reportView {
	r := reportView{ID: a.ID, Kind: string(a.Kind), Title: a.Title, UpdatedAt: a.UpdatedAt}
	if a.Latest != nil {
		r.Status, r.Version = string(a.Latest.Status), a.Latest.Number
	}

	return r
}

type labView struct {
	Lab      labSummary    `json:"lab"`
	Quality  *qualityView  `json:"quality,omitempty"`
	Sources  []sourceView  `json:"sources"`
	Research *researchView `json:"research,omitempty"`
	Reports  []reportView  `json:"reports"`
	// Questions asked of the lab that it could not answer from its pages.
	Gaps []questions.Question `json:"gaps,omitempty"`
}

// qualityView is how good the lab's material is, for an agent to weigh what
// the lab's answers rest on.
type qualityView struct {
	Verdict string   `json:"verdict"`
	Usable  int      `json:"usable_pages"`
	Pages   int      `json:"pages"`
	Notes   []string `json:"notes"`
}

func (t *mcpTools) getLab(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in labInput) (labView, error) {
	if t.labs.service == nil {
		return labView{}, errors.New("labs are not available")
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	lab, ok := parseID(in.Lab)
	if !ok {
		return labView{}, t.labFailed(labs.ErrNotFound)
	}

	detail, err := t.labs.service.Get(ctx, user.ID, lab)
	if err != nil {
		return labView{}, t.labFailed(err)
	}

	return t.viewOf(ctx, user, detail)
}

// viewOf is a lab with its research and its reports, those that can be had:
// the lab is what was asked for.
func (t *mcpTools) viewOf(ctx context.Context, user auth.User, detail labs.Detail) (labView, error) {
	view := labView{Lab: summaryOf(detail.Lab), Sources: make([]sourceView, len(detail.Sources)), Reports: []reportView{}}

	for i, s := range detail.Sources {
		view.Sources[i] = sourceView{ID: s.ID, Kind: s.Kind, URL: s.URL, Pages: s.Pages}
		if s.Run != nil {
			view.Sources[i].Crawl, view.Sources[i].Note = string(s.Run.Status), s.Run.Note
		}
	}

	if q, err := t.labs.service.Quality(ctx, user.ID, detail.ID); err == nil {
		view.Quality = &qualityView{Verdict: q.Verdict, Usable: q.Usable, Pages: q.Pages, Notes: q.Notes}
	} else {
		t.logger.Warnw("Reading a lab's quality failed", "lab", detail.ID, "error", err)
	}

	if t.research.service != nil {
		m, err := t.research.service.Map(ctx, user.ID, detail.ID)
		if err != nil {
			t.logger.Warnw("Reading a lab's research failed", "lab", detail.ID, "error", err)
		}

		view.Research = researchOf(m)
	}

	if t.answers.questions != nil {
		gaps, err := t.answers.questions.Gaps(ctx, user.ID, detail.ID)
		if err != nil {
			t.logger.Warnw("Reading a lab's gaps failed", "lab", detail.ID, "error", err)
		}

		view.Gaps = gaps
	}

	if t.artifacts.service != nil {
		list, err := t.artifacts.service.List(ctx, user.ID, detail.ID)
		if err != nil {
			t.logger.Warnw("Listing a lab's artifacts failed", "lab", detail.ID, "error", err)
		}

		for _, a := range list {
			view.Reports = append(view.Reports, reportOf(a))
		}
	}

	return view, nil
}

type createLabInput struct {
	Name  string   `json:"name" jsonschema:"a short name, unique among the user's labs"`
	Topic string   `json:"topic" jsonschema:"what the lab is about, in a sentence: research and reports go by it"`
	URLs  []string `json:"urls,omitempty" jsonschema:"pages or sites to crawl as its first sources"`
}

func (t *mcpTools) createLab(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in createLabInput) (labView, error) {
	if t.labs.service == nil {
		return labView{}, errors.New("labs are not available")
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	detail, err := t.labs.service.Create(ctx, user.ID, in.Name, in.Topic, sourceRequests(in.URLs), nil)
	if err != nil {
		return labView{}, t.labFailed(err)
	}
	t.labs.autoTag(ctx, user.ID, detail.ID)

	return t.viewOf(ctx, user, detail)
}

type addSourcesInput struct {
	Lab  string   `json:"lab" jsonschema:"the lab's id, from list_labs"`
	URLs []string `json:"urls" jsonschema:"pages or sites to crawl"`
}

func (t *mcpTools) addSources(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in addSourcesInput) (labView, error) {
	if t.labs.service == nil {
		return labView{}, errors.New("labs are not available")
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	lab, ok := parseID(in.Lab)
	if !ok {
		return labView{}, t.labFailed(labs.ErrNotFound)
	}

	detail, err := t.labs.service.AddSources(ctx, user.ID, lab, sourceRequests(in.URLs))
	if err != nil {
		return labView{}, t.labFailed(err)
	}

	return t.viewOf(ctx, user, detail)
}

// sourceRequests leaves scope, depth and pages to the lab's defaults, as the
// pages do for a link pasted alone.
func sourceRequests(urls []string) []labs.SourceRequest {
	out := make([]labs.SourceRequest, len(urls))
	for i, u := range urls {
		out[i] = labs.SourceRequest{URL: strings.TrimSpace(u)}
	}

	return out
}

type researchInput struct {
	Lab      string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Request  string `json:"request,omitempty" jsonschema:"what to look for, when not the lab's topic as a whole: newer work, another community, benchmarks"`
	Found    *int   `json:"found,omitempty" jsonschema:"how many works to judge at most; the server's default when absent"`
	Read     *int   `json:"read,omitempty" jsonschema:"how many kept works to read into the lab at most, 0 to map without reading; the server's default when absent"`
	Work     string `json:"work,omitempty" jsonschema:"follow this one work's citations alone, both ways, by its id from read_map"`
	Subtopic string `json:"subtopic,omitempty" jsonschema:"research this one subtopic further, by its id from read_map"`
}

type runView struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Budget research.Budget `json:"budget"`
}

func (t *mcpTools) startResearch(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in researchInput) (runView, error) {
	if t.research.service == nil {
		return runView{}, errors.New("research is not available")
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	lab, labOK := parseID(in.Lab)
	work, workOK := optionalID(in.Work)
	subtopic, subtopicOK := optionalID(in.Subtopic)

	switch {
	case !labOK:
		return runView{}, t.labFailed(labs.ErrNotFound)
	case !workOK:
		return runView{}, research.ErrWorkNotFound
	case !subtopicOK:
		return runView{}, research.ErrSubtopicNotFound
	}

	run, err := t.research.service.Start(ctx, user.ID, lab, research.Ask{Request: in.Request, Found: in.Found, Read: in.Read,
		Focus: research.Focus{Work: work, Subtopic: subtopic}})
	if err != nil {
		return runView{}, t.labFailed(err)
	}

	return runView{ID: run.ID, Status: run.Status, Budget: run.Budget}, nil
}

type setWorkInput struct {
	Lab      string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Work     string `json:"work" jsonschema:"the work's id, from read_map"`
	Verdict  string `json:"verdict,omitempty" jsonschema:"keep, maybe or drop: stands over the model's verdict, now and in later research"`
	Subtopic string `json:"subtopic,omitempty" jsonschema:"move it to this subtopic, by its id from read_map"`
	Read     bool   `json:"read,omitempty" jsonschema:"read it into the lab now: crawled, reviewed and indexed in the background"`
}

type workView struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Verdict  string `json:"verdict"`
	Subtopic string `json:"subtopic,omitempty"`
	// How far it is read, once it is.
	Read string `json:"read,omitempty"`
}

func (t *mcpTools) setWork(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in setWorkInput) (workView, error) {
	if t.research.service == nil {
		return workView{}, errors.New("research is not available")
	}

	if in.Verdict == "" && !in.Read {
		return workView{}, errors.New("give a verdict, read: true, or both")
	}

	lab, labOK := parseID(in.Lab)
	work, workOK := parseID(in.Work)
	subtopic, subtopicOK := optionalID(in.Subtopic)

	switch {
	case !labOK:
		return workView{}, t.labFailed(labs.ErrNotFound)
	case !workOK:
		return workView{}, research.ErrWorkNotFound
	case !subtopicOK:
		return workView{}, research.ErrSubtopicNotFound
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	var (
		w   research.Work
		err error
	)

	if in.Verdict != "" {
		if w, err = t.research.service.SetVerdict(ctx, user.ID, lab, work, in.Verdict, subtopic); err != nil {
			return workView{}, t.labFailed(err)
		}
	}

	if in.Read {
		if w, err = t.research.service.ReadWork(ctx, user.ID, lab, work); err != nil {
			return workView{}, t.labFailed(err)
		}
	}

	read := w.Read
	if w.SourceID != "" && read == "" {
		read = research.ReadReading
	}

	return workView{ID: w.ID, Title: workTitle(w), URL: w.URL, Verdict: w.Verdict, Subtopic: w.SubtopicID, Read: read}, nil
}

type readMapInput struct {
	Lab     string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Dropped bool   `json:"dropped,omitempty" jsonschema:"also list the works dropped, with why"`
}

func (t *mcpTools) readMap(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in readMapInput) (string, error) {
	if t.research.service == nil || t.labs.service == nil {
		return "", errors.New("research is not available")
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	id, ok := parseID(in.Lab)
	if !ok {
		return "", t.labFailed(labs.ErrNotFound)
	}

	lab, err := t.labs.service.Get(ctx, user.ID, id)
	if err != nil {
		return "", t.labFailed(err)
	}

	m, err := t.research.service.Map(ctx, user.ID, id)
	if err != nil {
		return "", t.labFailed(err)
	}

	return mapText(lab.Name, m, in.Dropped), nil
}

// labFailed is what the agent is told of a lab request that failed: what the
// pages would say, never the error itself.
func (t *mcpTools) labFailed(err error) error {
	switch {
	case errors.Is(err, research.ErrRunning), errors.Is(err, research.ErrNoChannels), errors.Is(err, research.ErrUnavailable),
		errors.Is(err, research.ErrWorkNotFound), errors.Is(err, research.ErrSubtopicNotFound), errors.Is(err, research.ErrNothingToFollow):
		return err
	}

	_, message := labFailure(t.logger, err)

	return errors.New(message)
}

// ---- reports ----

type draftReportInput struct {
	Lab     string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Request string `json:"request" jsonschema:"what the report is to be about"`
}

type plannedSection struct {
	Heading string `json:"heading" jsonschema:"the section's heading"`
	Focus   string `json:"focus" jsonschema:"what it covers, in the words the lab's pages would use: the section's search looks for this"`
}

type outlineView struct {
	Title    string           `json:"title"`
	Sections []plannedSection `json:"sections"`
}

func (t *mcpTools) draftReport(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in draftReportInput) (outlineView, error) {
	outline, err := t.draft(ctx, user, in.Lab, in.Request)
	if err != nil {
		return outlineView{}, err
	}

	out := outlineView{Title: outline.Title, Sections: make([]plannedSection, len(outline.Sections))}
	for i, s := range outline.Sections {
		out.Sections[i] = plannedSection{Heading: s.Heading, Focus: s.Focus}
	}

	return out, nil
}

func (t *mcpTools) draft(ctx context.Context, user auth.User, lab, request string) (artifacts.Outline, error) {
	if t.artifacts.service == nil {
		return artifacts.Outline{}, artifacts.ErrUnavailable
	}

	lab, ok := parseID(lab)
	if !ok {
		return artifacts.Outline{}, t.reportFailed(labs.ErrNotFound)
	}

	ctx, cancel := context.WithTimeout(ctx, t.artifacts.draftTimeout)
	defer cancel()

	outline, err := t.artifacts.service.Draft(ctx, user.ID, lab, request)
	if err != nil {
		return artifacts.Outline{}, t.reportFailed(err)
	}

	return outline, nil
}

type writeReportInput struct {
	Lab      string           `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Request  string           `json:"request" jsonschema:"what the report is to be about"`
	Title    string           `json:"title,omitempty" jsonschema:"the report's title, with sections; drafted when there are none"`
	Sections []plannedSection `json:"sections,omitempty" jsonschema:"the sections to write, in order, as draft_report gave them or changed; drafted when none"`
}

func (t *mcpTools) writeReport(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in writeReportInput) (reportView, error) {
	lab, ok := parseID(in.Lab)
	if !ok {
		return reportView{}, t.reportFailed(labs.ErrNotFound)
	}

	outline := artifacts.Outline{Title: in.Title}
	for _, s := range in.Sections {
		outline.Sections = append(outline.Sections, artifacts.Planned{Heading: s.Heading, Focus: s.Focus})
	}

	if len(outline.Sections) == 0 {
		drafted, err := t.draft(ctx, user, lab, in.Request)
		if err != nil {
			return reportView{}, err
		}

		outline = drafted
	}

	ctx, cancel := context.WithTimeout(ctx, artifactsTimeout)
	defer cancel()

	a, err := t.artifacts.service.Build(ctx, user.ID, lab, in.Request, outline)
	if err != nil {
		return reportView{}, t.reportFailed(err)
	}

	return reportOf(a), nil
}

type readReportInput struct {
	Report  string `json:"report" jsonschema:"the report's id, from get_lab or write_report"`
	Version int    `json:"version,omitempty" jsonschema:"an earlier version's number; the latest by default"`
}

func (t *mcpTools) readReport(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in readReportInput) (string, error) {
	if t.artifacts.service == nil {
		return "", artifacts.ErrUnavailable
	}

	ctx, cancel := context.WithTimeout(ctx, artifactsTimeout)
	defer cancel()

	report, ok := parseID(in.Report)
	if !ok {
		return "", t.reportFailed(artifacts.ErrNotFound)
	}

	a, v, _, err := t.artifacts.service.Get(ctx, user.ID, report, in.Version)
	if err != nil {
		return "", t.reportFailed(err)
	}

	return reportText(a, v), nil
}

// reportText is the report's Markdown; one still being written says how far
// it has come, and shows the sections written so far.
func reportText(a artifacts.Artifact, v artifacts.Version) string {
	switch v.Status {
	case artifacts.StatusDone:
		if v.Markdown != "" {
			return v.Markdown
		}
	case artifacts.StatusFailed:
		return fmt.Sprintf("Version %d of %q failed: %s\n", v.Number, a.Title, v.Error)
	}

	done := 0
	sections := slices.Clone(v.Sections)

	for i := range sections {
		switch sections[i].State {
		case artifacts.StateDone, artifacts.StateThin, artifacts.StateFailed:
			done++
		default:
			sections[i].Note = "still being written."
		}
	}

	v.Sections = sections

	return fmt.Sprintf("Still being written: %d of %d sections done. Read it again later for the rest.\n\n", done, len(sections)) +
		artifacts.Markdown(a, v)
}

type saveAnswerInput struct {
	Lab    string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Answer string `json:"answer_id" jsonschema:"the answer id ask returned"`
}

func (t *mcpTools) saveAnswer(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in saveAnswerInput) (reportView, error) {
	if t.artifacts.service == nil {
		return reportView{}, artifacts.ErrUnavailable
	}

	lab, labOK := parseID(in.Lab)
	if !labOK {
		return reportView{}, t.reportFailed(labs.ErrNotFound)
	}

	kept, ok := t.artifacts.recent.get(user.ID, in.Answer)

	switch {
	case !ok:
		return reportView{}, errors.New("that answer is no longer kept: ask again")
	case !kept.checked:
		return reportView{}, errors.New("the answer is still being checked")
	}

	ctx, cancel := context.WithTimeout(ctx, artifactsTimeout)
	defer cancel()

	a, err := t.artifacts.service.SaveAnswer(ctx, user.ID, lab, artifacts.SavedAnswer{
		Question: kept.query, Text: kept.res.Answer, Sources: kept.res.Sources, Claims: kept.claims, Conflicts: kept.conflicts, Model: kept.res.Model,
	})
	if err != nil {
		return reportView{}, t.reportFailed(err)
	}

	return reportOf(a), nil
}

func (t *mcpTools) reportFailed(err error) error {
	_, message := t.artifacts.failure(err)
	return errors.New(message)
}
