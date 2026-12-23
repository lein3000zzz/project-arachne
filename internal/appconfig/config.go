package appconfig

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
)

type Config struct {
	Crawler     Crawler     `yaml:"crawler"`
	Chunker     Chunker     `yaml:"chunker"`
	Embedding   Embedding   `yaml:"embedding"`
	VectorStore VectorStore `yaml:"vector_store"`
	Indexer     Indexer     `yaml:"indexer"`
	Retrieval   Retrieval   `yaml:"retrieval"`
	Search      Search      `yaml:"search"`
	Rank        Rank        `yaml:"rank"`
	Chat        Chat        `yaml:"chat"`
	Usage       Usage       `yaml:"usage"`
	Rerank      Rerank      `yaml:"rerank"`
	CrawlAPI    CrawlAPI    `yaml:"crawl_api"`
	Auth        Auth        `yaml:"auth"`
	Labs        Labs        `yaml:"labs"`
	Review      Review      `yaml:"review"`
	Verify      Verify      `yaml:"verify"`
	Artifacts   Artifacts   `yaml:"artifacts"`
	Endpoints   Endpoints   `yaml:"endpoints"`
	WebLookup   WebLookup   `yaml:"weblookup"`
	MCP         MCP         `yaml:"mcp"`
	UI          UI          `yaml:"ui"`
	WebSearch   WebSearch   `yaml:"websearch"`
	Documents   Documents   `yaml:"documents"`
	Research    Research    `yaml:"research"`
	Facts       Facts       `yaml:"facts"`
	Cache       Cache       `yaml:"cache"`
	Queue       Queue       `yaml:"queue"`
	RunState    RunState    `yaml:"run_state"`
	Shutdown    Shutdown    `yaml:"shutdown"`
}

// Facts is the ledger: the pages of labs digested into short claims, each
// resting on sentences of its page, by the server's chat model.
type Facts struct {
	Enabled bool `yaml:"enabled"`
	// Chunks of a page digested as soon as it is indexed; the rest when an
	// answer reads them.
	MaxChunks int `yaml:"max_chunks"`
	// How often pages due for digesting are looked for.
	Every Duration `yaml:"every"`
	// Facts of different pages at least this similar are compared by the
	// model: the same, contradicting, or different.
	Shortlist float64 `yaml:"shortlist"`
	// Facts at least this similar are compared too when they give other
	// numbers: a year or a size apart, the embedder scores them lower.
	NumberShortlist float64 `yaml:"number_shortlist"`
	// Pairs compared per sweep; digesting goes on between.
	PairsPerSweep int `yaml:"pairs_per_sweep"`
	// Pairs compared per sweep across an owner's topics, on top of those within
	// labs; 0 compares facts within labs alone.
	CrossPairsPerSweep int `yaml:"cross_pairs_per_sweep"`
	// Max output tokens per relation-judging call; reasoning models need
	// headroom before emitting the JSON verdict.
	RelateMaxTokens int `yaml:"relate_max_tokens"`
	// Answers read the sentences of a page's facts instead of its passages
	// where the ledger has them; off reads passages as before, for comparing.
	Answers bool `yaml:"answers"`
}

type UI struct {
	// Rows a list on the pages shows at a time.
	ListSize int `yaml:"list_size"`
}

type Crawler struct {
	UserAgent        string   `yaml:"user_agent"`
	TaskWorkers      int      `yaml:"task_workers"`
	RunWorkers       int      `yaml:"run_workers"`
	SaverWorkers     int      `yaml:"saver_workers"`
	ParserEngine     string   `yaml:"parser_engine"`
	SaverSendTimeout Duration `yaml:"saver_send_timeout"`
	FetchTimeout     Duration `yaml:"fetch_timeout"`
	// Regular expressions over the percent-decoded URL. A matching link is
	// recorded in the graph but never followed; a start URL is always crawled.
	Exclude []string `yaml:"exclude"`
}

type Chunker struct {
	MaxRunes         int `yaml:"max_runes"`
	OverlapRunes     int `yaml:"overlap_runes"`
	MinDocumentRunes int `yaml:"min_document_runes"`
}

type Embedding struct {
	Model string `yaml:"model"`
	// 0 keeps the model's native size. Anything else is sent as `dimensions`,
	// which only Matryoshka-trained models can honour.
	Dimensions     int      `yaml:"dimensions"`
	BatchSize      int      `yaml:"batch_size"`
	RequestTimeout Duration `yaml:"request_timeout"`
	MaxRetries     int      `yaml:"max_retries"`
	// Prepended to queries, never to documents. Instruction-tuned embedders such
	// as Qwen3 retrieve markedly worse without it; plain ones need it empty.
	QueryPrefix string `yaml:"query_prefix"`
}

type VectorStore struct {
	CollectionPrefix string `yaml:"collection_prefix"`
}

type Indexer struct {
	Workers        int      `yaml:"workers"`
	QueueSize      int      `yaml:"queue_size"`
	EnqueueTimeout Duration `yaml:"enqueue_timeout"`
	// Text indexed per page, in characters; documents are cut by
	// documents.max_runes before they get here.
	MaxRunes int `yaml:"max_runes"`
}

type Retrieval struct {
	// Chunks taken from each of the dense and BM25 lists before they are folded
	// into pages and fused. Pages with many matching chunks use up several.
	Candidates   int `yaml:"candidates"`
	RRFK         int `yaml:"rrf_k"`
	DefaultLimit int `yaml:"default_limit"`
	MaxLimit     int `yaml:"max_limit"`
	// Weights of page and site PageRank as extra RRF lists. 0 reports the scores
	// without letting them change the order.
	PageRankWeight float64 `yaml:"pagerank_weight"`
	SiteRankWeight float64 `yaml:"siterank_weight"`
}

type Rerank struct {
	// Rerank by default when a reranker endpoint is configured; requests can
	// still ask either way.
	Enabled bool   `yaml:"enabled"`
	Model   string `yaml:"model"`
	// Top fused pages the cross-encoder reorders; its cost grows linearly.
	Candidates     int      `yaml:"candidates"`
	RequestTimeout Duration `yaml:"request_timeout"`
	MaxRetries     int      `yaml:"max_retries"`
}

type Search struct {
	Listen         string   `yaml:"listen"`
	RequestTimeout Duration `yaml:"request_timeout"`
}

type Rank struct {
	Damping       float64 `yaml:"damping"`
	Tolerance     float64 `yaml:"tolerance"`
	MaxIterations int     `yaml:"max_iterations"`
	// Placeholder twins asked about per run before ranking; each is one fetch.
	TwinChecks int `yaml:"twin_checks"`
	// How often the watching ranker checks for crawls finished since it last ran.
	WatchInterval Duration `yaml:"watch_interval"`
}

type Chat struct {
	// openai-compatible (Ollama, vLLM, OpenRouter…), openai, or anthropic. The
	// endpoint and key are in Vault.
	Provider  string `yaml:"provider"`
	Model     string `yaml:"model"`
	MaxTokens int    `yaml:"max_tokens"`
	// Unset sends none: some models accept only their default.
	Temperature    *float64 `yaml:"temperature"`
	RequestTimeout Duration `yaml:"request_timeout"`
	MaxRetries     int      `yaml:"max_retries"`
	// Search results handed to the model as sources, one excerpt each.
	ContextChunks int `yaml:"context_chunks"`
	// Each excerpt is cut to this many runes; 0 keeps the whole chunk.
	SourceRunes int `yaml:"source_runes"`
	// Reranked results scoring below this are left out while any score above it;
	// when none does, the best found are read and the answer is marked weak. In
	// the reranker's own units.
	MinRelevance float64 `yaml:"min_relevance"`
}

// Usage sets optional budget guardrails and background pause state for server
// chat model calls. Zero limits mean unlimited.
type Usage struct {
	MaxCallsPerHour int  `yaml:"max_calls_per_hour"`
	MaxTokensPerDay int  `yaml:"max_tokens_per_day"`
	PauseBackground bool `yaml:"pause_background"`
}

// Review has the chat model look at each new or changed page before it is
// indexed. It needs the chat endpoint the search service uses.
type Review struct {
	Enabled bool `yaml:"enabled"`
	// Empty reviews with chat.model.
	Model        string   `yaml:"model"`
	MaxToolCalls int      `yaml:"max_tool_calls"`
	PartRunes    int      `yaml:"part_runes"`
	MaxTokens    int      `yaml:"max_tokens"`
	Timeout      Duration `yaml:"timeout"`
}

// Verify is checking each answer, after it is written: every sentence that
// cites sources against the excerpts it cites, one short model call each.
type Verify struct {
	Enabled bool `yaml:"enabled"`
	// Empty checks with chat.model.
	Model string `yaml:"model"`
	// Claims past this many are left unchecked.
	MaxClaims int      `yaml:"max_claims"`
	MaxTokens int      `yaml:"max_tokens"`
	Timeout   Duration `yaml:"timeout"`
	// After the claims, one more call asks whether any two sources disagree.
	Conflicts bool `yaml:"conflicts"`
}

// Artifacts are the longer works the model builds inside a lab: research
// reports, written section by section from the lab's documents alone.
type Artifacts struct {
	MaxSections   int      `yaml:"max_sections"`
	SectionTokens int      `yaml:"section_tokens"`
	OutlineTokens int      `yaml:"outline_tokens"`
	Timeout       Duration `yaml:"timeout"`
	// Check each section's claims (with verify's model and limits) when
	// verify.enabled is on.
	Verify bool `yaml:"verify"`
}

// Endpoints are the chat models users bring: an OpenAI- or
// Anthropic-compatible endpoint each, set on their settings page. Their keys
// are sealed with ENDPOINT_KEY from Vault.
type Endpoints struct {
	Enabled bool `yaml:"enabled"`
	// Every address, private ones included: only where all users are trusted
	// with the server's network.
	AllowPrivate bool `yaml:"allow_private_networks"`
	// Hosts reachable whatever their address, and the only ones plain http
	// may be used with: a model server on the host, say.
	AllowedHosts []string `yaml:"allowed_hosts"`
	TestTimeout  Duration `yaml:"test_timeout"`
}

// WebLookup is "Look on the web" on the Look up page: the question searched
// on the web, the results worth reading picked by the model, and those pages
// crawled into the shared base before the answer reads them.
type WebLookup struct {
	Enabled bool `yaml:"enabled"`
	// Results shown to the model, and pages it may pick.
	Results int `yaml:"results"`
	Read    int `yaml:"read"`
	// A page fetched this recently is read from the index, not fetched again.
	FreshFor     Duration `yaml:"fresh_for"`
	Timeout      Duration `yaml:"timeout"`
	ChooseTokens int      `yaml:"choose_tokens"`
}

// MCP is the server agents use at /mcp, signed in with their user's API
// tokens; arachne-mcp brings it to agents that only start local commands.
type MCP struct {
	Enabled bool `yaml:"enabled"`
}

// Documents is reading the documents a lab adds - PDFs, Office files, EPUB,
// scans - with Apache Tika, whose address is in Vault. Off, Tika does not start
// and such documents stay unread. Only a lab's own source is ever read, never
// a document merely linked from a crawled page.
type Documents struct {
	Enabled bool `yaml:"enabled"`
	// Text kept per document: a 300-page book would otherwise be thousands of
	// chunks to embed.
	MaxRunes int      `yaml:"max_runes"`
	Timeout  Duration `yaml:"timeout"`
	// Documents read at once; the crawl workers past them wait their turn.
	Concurrent int `yaml:"concurrent"`
}

// WebSearch is the SearXNG instance labs research with; its address is in Vault.
type WebSearch struct {
	// What a new lab may search unless its creator chooses; names the instance
	// does not offer are dropped.
	DefaultEngines []string `yaml:"default_engines"`
	RequestTimeout Duration `yaml:"request_timeout"`
}

// Research maps what exists on a lab's topic: rounds of finding works by web
// search, OpenAlex and citations, judging each, and reading the kept ones.
type Research struct {
	Enabled bool `yaml:"enabled"`
	// Works judged and read per run when the user does not say, and at most.
	Found    int `yaml:"found"`
	Read     int `yaml:"read"`
	MaxFound int `yaml:"max_found"`
	MaxRead  int `yaml:"max_read"`
	Rounds   int `yaml:"rounds"`
	// Works the model judges at once.
	JudgeBatch int `yaml:"judge_batch"`
	// Results taken per web query and per OpenAlex query, and references or
	// citing works taken per work followed.
	SearchResults int      `yaml:"search_results"`
	PaperResults  int      `yaml:"paper_results"`
	PerWork       int      `yaml:"per_work"`
	MaxTokens     int      `yaml:"max_tokens"`
	RoundWait     Duration `yaml:"round_wait"`
	Timeout       Duration `yaml:"timeout"`
	OpenAlex      OpenAlex `yaml:"openalex"`
}

// OpenAlex is the open index of scholarly works; its key, when there is one,
// is OPENALEX_API_KEY in Vault.
type OpenAlex struct {
	Enabled        bool     `yaml:"enabled"`
	BaseURL        string   `yaml:"base_url"`
	RequestTimeout Duration `yaml:"request_timeout"`
}

type Labs struct {
	MaxSources int `yaml:"max_sources"`
	// An answer from labs with fewer good sources in them than this fills the
	// rest from the shared base.
	MinSources int `yaml:"min_sources"`
}

// CrawlAPI lets the search service start crawls: any signed-in user can then
// make the crawler fetch any site.
type CrawlAPI struct {
	Enabled      bool `yaml:"enabled"`
	DefaultDepth int  `yaml:"default_depth"`
	MaxDepth     int  `yaml:"max_depth"`
	DefaultLinks int  `yaml:"default_links"`
	MaxLinks     int  `yaml:"max_links"`
}

type Auth struct {
	SessionTTL Duration `yaml:"session_ttl"`
	// Failed logins tolerated per username and per client address within
	// FailureWindow; the next one locks them for Lockout, doubling with each
	// further failure up to MaxLockout.
	UserFailures  int      `yaml:"user_failures"`
	IPFailures    int      `yaml:"ip_failures"`
	FailureWindow Duration `yaml:"failure_window"`
	Lockout       Duration `yaml:"lockout"`
	MaxLockout    Duration `yaml:"max_lockout"`
	// Password hashes computed at once; each holds 64 MiB while it runs.
	HashConcurrency int `yaml:"hash_concurrency"`
}

type Cache struct {
	PageTTL         Duration `yaml:"page_ttl"`
	RobotsTTL       Duration `yaml:"robots_ttl"`
	DocumentHashTTL Duration `yaml:"document_hash_ttl"`
	RedisMaxMemory  string   `yaml:"redis_max_memory"`
}

type Queue struct {
	ChannelBuffer  int      `yaml:"channel_buffer"`
	RequestTimeout Duration `yaml:"request_timeout"`
	FlushInterval  Duration `yaml:"flush_interval"`
}

type RunState struct {
	TTL Duration `yaml:"ttl"`
	// A run that makes no progress for this long loses its slot. Any task starting
	// or finishing renews it, on whichever node.
	SlotLease Duration `yaml:"slot_lease"`
}

type Shutdown struct {
	Timeout          Duration `yaml:"timeout"`
	ComponentTimeout Duration `yaml:"component_timeout"`
}

// DefaultExclude keeps crawls out of wiki machinery: MediaWiki's namespace pages
// (talk, user, special, project and file pages, in English and Russian), and
// its edit, history and raw views. An article title may contain a colon, so the
// namespaces are named rather than matched as "anything before a colon".
// On pkg.go.dev the versions, imports and licenses tabs of every package are
// pages of their own, and the versions tab links every old release: crawling
// x/sync for 100 pages once brought 6 of documentation and 47 of those. The
// releases themselves (@v0.1.0) cannot be excluded: the current one is how
// pkg.go.dev links a module's packages, and only the tab leads to the others.
var DefaultExclude = []string{
	`/wiki/(Special|Talk|User|User_talk|Wikipedia|Wikipedia_talk|File|File_talk|Template|Template_talk|Help|Help_talk|Category|Category_talk|Portal|Draft|Module|MediaWiki|TimedText):`,
	`/wiki/(Служебная|Обсуждение|Участник|Участница|Обсуждение_участника|Обсуждение_участницы|Википедия|Обсуждение_Википедии|Файл|Обсуждение_файла|Шаблон|Обсуждение_шаблона|Справка|Обсуждение_справки|Категория|Обсуждение_категории|Портал|Обсуждение_портала|Проект|Модуль|Инкубатор):`,
	`/w/index\.php`,
	`[?&](action|oldid|diff|printable)=`,
	`^https?://pkg\.go\.dev/.*[?&]tab=(versions|imports|importedby|licenses)`,
}

// The instruction the Qwen3 embedding models were trained with for web search.
const Qwen3QueryPrefix = "Instruct: Given a web search query, retrieve relevant passages that answer the query\nQuery: "

const (
	ChatProviderOpenAICompatible = "openai-compatible"
	ChatProviderOpenAI           = "openai"
	ChatProviderAnthropic        = "anthropic"
)

const (
	ParserEngineKatana = "katana"
	ParserEngineLegacy = "legacy"
)

// Milvus stores text in a 65535-byte varchar alongside a title of up to 512
// runes; 12000 runes of worst-case 4-byte UTF-8 still fits with the title.
const maxChunkRunes = 12000

var collectionPrefixPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

func Default() Config {
	return Config{
		Crawler: Crawler{
			UserAgent:        "project-arachne/0.1 (+https://github.com/lein3000zzz/project-arachne)",
			TaskWorkers:      20,
			RunWorkers:       1,
			SaverWorkers:     10,
			ParserEngine:     ParserEngineKatana,
			SaverSendTimeout: Duration(3 * time.Second),
			FetchTimeout:     Duration(30 * time.Second),
			Exclude:          DefaultExclude,
		},
		Chunker: Chunker{
			MaxRunes:         1200,
			OverlapRunes:     150,
			MinDocumentRunes: 80,
		},
		Embedding: Embedding{
			Model:          "qwen3-embedding:0.6b",
			BatchSize:      32,
			RequestTimeout: Duration(2 * time.Minute),
			MaxRetries:     4,
			QueryPrefix:    Qwen3QueryPrefix,
		},
		VectorStore: VectorStore{
			CollectionPrefix: "chunks",
		},
		Indexer: Indexer{
			Workers:        4,
			QueueSize:      2000,
			EnqueueTimeout: Duration(5 * time.Second),
			MaxRunes:       150000,
		},
		Retrieval: Retrieval{
			Candidates:   100,
			RRFK:         60,
			DefaultLimit: 10,
			MaxLimit:     100,
		},
		Search: Search{
			Listen:         ":8090",
			RequestTimeout: Duration(30 * time.Second),
		},
		Rank: Rank{
			Damping:       0.85,
			Tolerance:     1e-9,
			MaxIterations: 100,
			TwinChecks:    500,
			WatchInterval: Duration(30 * time.Second),
		},
		Rerank: Rerank{
			Enabled:        true,
			Model:          "bge-reranker-v2-m3",
			Candidates:     10,
			RequestTimeout: Duration(time.Minute),
			MaxRetries:     2,
		},
		CrawlAPI: CrawlAPI{
			Enabled:      true,
			DefaultDepth: 3,
			MaxDepth:     5,
			DefaultLinks: 100,
			MaxLinks:     2000,
		},
		Review: Review{
			Enabled:      true,
			MaxToolCalls: 1,
			PartRunes:    600,
			MaxTokens:    300,
			Timeout:      Duration(3 * time.Minute),
		},
		Verify: Verify{
			Enabled:   true,
			MaxClaims: 8,
			MaxTokens: 100,
			Timeout:   Duration(3 * time.Minute),
			Conflicts: true,
		},
		WebLookup: WebLookup{
			Enabled:      true,
			Results:      8,
			Read:         4,
			FreshFor:     Duration(7 * 24 * time.Hour),
			Timeout:      Duration(3 * time.Minute),
			ChooseTokens: 200,
		},
		MCP: MCP{Enabled: true},
		UI:  UI{ListSize: 15},
		Facts: Facts{
			Enabled:            true,
			MaxChunks:          12,
			Every:              Duration(30 * time.Second),
			Shortlist:          0.62,
			NumberShortlist:    0.5,
			PairsPerSweep:      40,
			CrossPairsPerSweep: 12,
			RelateMaxTokens:    256,
			Answers:            true,
		},
		Endpoints: Endpoints{
			Enabled:     true,
			TestTimeout: Duration(30 * time.Second),
		},
		Artifacts: Artifacts{
			MaxSections:   7,
			SectionTokens: 600,
			OutlineTokens: 400,
			Timeout:       Duration(30 * time.Minute),
			Verify:        true,
		},
		Documents: Documents{
			MaxRunes:   150000,
			Timeout:    Duration(5 * time.Minute),
			Concurrent: 2,
		},
		WebSearch: WebSearch{
			DefaultEngines: []string{"brave", "google cse", "bing", "wikipedia"},
			RequestTimeout: Duration(15 * time.Second),
		},
		Research: Research{
			Enabled:       true,
			Found:         300,
			Read:          50,
			MaxFound:      2000,
			MaxRead:       300,
			Rounds:        4,
			JudgeBatch:    10,
			SearchResults: 10,
			PaperResults:  25,
			PerWork:       30,
			MaxTokens:     800,
			RoundWait:     Duration(8 * time.Minute),
			Timeout:       Duration(3 * time.Hour),
			OpenAlex:      OpenAlex{Enabled: true, BaseURL: "https://api.openalex.org", RequestTimeout: Duration(20 * time.Second)},
		},
		Labs: Labs{
			MaxSources: 500,
			MinSources: 2,
		},
		Auth: Auth{
			SessionTTL:      Duration(30 * 24 * time.Hour),
			UserFailures:    5,
			IPFailures:      20,
			FailureWindow:   Duration(time.Hour),
			Lockout:         Duration(time.Minute),
			MaxLockout:      Duration(15 * time.Minute),
			HashConcurrency: 2,
		},
		Chat: Chat{
			Provider:       ChatProviderOpenAICompatible,
			Model:          "qwen3:4b-instruct",
			MaxTokens:      1024,
			Temperature:    ptr(0.2),
			RequestTimeout: Duration(5 * time.Minute),
			MaxRetries:     2,
			ContextChunks:  4,
			SourceRunes:    600,
		},
		Usage: Usage{
			MaxCallsPerHour: 0,
			MaxTokensPerDay: 0,
			PauseBackground: false,
		},
		Cache: Cache{
			PageTTL:         Duration(12 * time.Hour),
			RobotsTTL:       Duration(12 * time.Hour),
			DocumentHashTTL: Duration(30 * 24 * time.Hour),
			RedisMaxMemory:  "512mb",
		},
		Queue: Queue{
			ChannelBuffer:  50,
			RequestTimeout: Duration(30 * time.Second),
			FlushInterval:  Duration(time.Second),
		},
		RunState: RunState{
			TTL:       Duration(24 * time.Hour),
			SlotLease: Duration(10 * time.Minute),
		},
		Shutdown: Shutdown{
			Timeout:          Duration(30 * time.Second),
			ComponentTimeout: Duration(10 * time.Second),
		},
	}
}

// RobotsAgent is the product name robots.txt rules are matched against: the
// leading letters, '-' and '_' of the User-Agent, as Google's matcher extracts it.
// The matcher ignores anything that is not such a bare token.
func (c Crawler) RobotsAgent() string {
	end := strings.IndexFunc(c.UserAgent, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_')
	})
	if end < 0 {
		return c.UserAgent
	}

	return c.UserAgent[:end]
}

func (c *Config) Validate() error {
	positive := []struct {
		name  string
		value int
	}{
		{"crawler.task_workers", c.Crawler.TaskWorkers},
		{"crawler.run_workers", c.Crawler.RunWorkers},
		{"crawler.saver_workers", c.Crawler.SaverWorkers},
		{"chunker.max_runes", c.Chunker.MaxRunes},
		{"embedding.batch_size", c.Embedding.BatchSize},
		{"indexer.workers", c.Indexer.Workers},
		{"indexer.queue_size", c.Indexer.QueueSize},
		{"indexer.max_runes", c.Indexer.MaxRunes},
		{"documents.concurrent", c.Documents.Concurrent},
		{"queue.channel_buffer", c.Queue.ChannelBuffer},
		{"retrieval.candidates", c.Retrieval.Candidates},
		{"retrieval.rrf_k", c.Retrieval.RRFK},
		{"retrieval.default_limit", c.Retrieval.DefaultLimit},
		{"retrieval.max_limit", c.Retrieval.MaxLimit},
		{"rank.max_iterations", c.Rank.MaxIterations},
		{"rank.twin_checks", c.Rank.TwinChecks},
		{"chat.max_tokens", c.Chat.MaxTokens},
		{"chat.context_chunks", c.Chat.ContextChunks},
		{"rerank.candidates", c.Rerank.Candidates},
		{"crawl_api.default_depth", c.CrawlAPI.DefaultDepth},
		{"crawl_api.max_depth", c.CrawlAPI.MaxDepth},
		{"crawl_api.default_links", c.CrawlAPI.DefaultLinks},
		{"crawl_api.max_links", c.CrawlAPI.MaxLinks},
		{"auth.user_failures", c.Auth.UserFailures},
		{"auth.ip_failures", c.Auth.IPFailures},
		{"auth.hash_concurrency", c.Auth.HashConcurrency},
		{"labs.max_sources", c.Labs.MaxSources},
		{"review.max_tool_calls", c.Review.MaxToolCalls},
		{"review.part_runes", c.Review.PartRunes},
		{"review.max_tokens", c.Review.MaxTokens},
		{"verify.max_claims", c.Verify.MaxClaims},
		{"ui.list_size", c.UI.ListSize},
		{"facts.max_chunks", c.Facts.MaxChunks},
		{"facts.pairs_per_sweep", c.Facts.PairsPerSweep},
		{"facts.relate_max_tokens", c.Facts.RelateMaxTokens},
		{"verify.max_tokens", c.Verify.MaxTokens},
		{"artifacts.max_sections", c.Artifacts.MaxSections},
		{"weblookup.results", c.WebLookup.Results},
		{"weblookup.read", c.WebLookup.Read},
		{"weblookup.choose_tokens", c.WebLookup.ChooseTokens},
		{"artifacts.section_tokens", c.Artifacts.SectionTokens},
		{"artifacts.outline_tokens", c.Artifacts.OutlineTokens},
		{"research.found", c.Research.Found},
		{"research.read", c.Research.Read},
		{"research.max_found", c.Research.MaxFound},
		{"research.max_read", c.Research.MaxRead},
		{"research.rounds", c.Research.Rounds},
		{"research.judge_batch", c.Research.JudgeBatch},
		{"research.search_results", c.Research.SearchResults},
		{"research.paper_results", c.Research.PaperResults},
		{"research.per_work", c.Research.PerWork},
		{"research.max_tokens", c.Research.MaxTokens},
		{"documents.max_runes", c.Documents.MaxRunes},
	}

	for _, field := range positive {
		if field.value <= 0 {
			return fmt.Errorf("%w: %s must be > 0, got %d", ErrInvalidConfig, field.name, field.value)
		}
	}

	durations := []struct {
		name  string
		value Duration
	}{
		{"crawler.saver_send_timeout", c.Crawler.SaverSendTimeout},
		{"crawler.fetch_timeout", c.Crawler.FetchTimeout},
		{"cache.page_ttl", c.Cache.PageTTL},
		{"cache.robots_ttl", c.Cache.RobotsTTL},
		{"cache.document_hash_ttl", c.Cache.DocumentHashTTL},
		{"embedding.request_timeout", c.Embedding.RequestTimeout},
		{"indexer.enqueue_timeout", c.Indexer.EnqueueTimeout},
		{"queue.request_timeout", c.Queue.RequestTimeout},
		{"queue.flush_interval", c.Queue.FlushInterval},
		{"run_state.ttl", c.RunState.TTL},
		{"run_state.slot_lease", c.RunState.SlotLease},
		{"shutdown.timeout", c.Shutdown.Timeout},
		{"shutdown.component_timeout", c.Shutdown.ComponentTimeout},
		{"search.request_timeout", c.Search.RequestTimeout},
		{"chat.request_timeout", c.Chat.RequestTimeout},
		{"rank.watch_interval", c.Rank.WatchInterval},
		{"rerank.request_timeout", c.Rerank.RequestTimeout},
		{"auth.session_ttl", c.Auth.SessionTTL},
		{"auth.failure_window", c.Auth.FailureWindow},
		{"auth.lockout", c.Auth.Lockout},
		{"auth.max_lockout", c.Auth.MaxLockout},
		{"review.timeout", c.Review.Timeout},
		{"verify.timeout", c.Verify.Timeout},
		{"artifacts.timeout", c.Artifacts.Timeout},
		{"endpoints.test_timeout", c.Endpoints.TestTimeout},
		{"weblookup.fresh_for", c.WebLookup.FreshFor},
		{"weblookup.timeout", c.WebLookup.Timeout},
		{"facts.every", c.Facts.Every},
		{"websearch.request_timeout", c.WebSearch.RequestTimeout},
		{"research.round_wait", c.Research.RoundWait},
		{"research.timeout", c.Research.Timeout},
		{"research.openalex.request_timeout", c.Research.OpenAlex.RequestTimeout},
		{"documents.timeout", c.Documents.Timeout},
	}

	for _, field := range durations {
		if field.value <= 0 {
			return fmt.Errorf("%w: %s must be > 0, got %s", ErrInvalidConfig, field.name, field.value.Std())
		}
	}

	if c.Research.Found > c.Research.MaxFound || c.Research.Read > c.Research.MaxRead {
		return fmt.Errorf("%w: research.found and research.read must not exceed research.max_found and research.max_read", ErrInvalidConfig)
	}

	if c.Crawler.UserAgent == "" || strings.ContainsFunc(c.Crawler.UserAgent, unicode.IsControl) {
		return fmt.Errorf("%w: crawler.user_agent must be a non-empty single line", ErrInvalidConfig)
	}

	for _, pattern := range c.Crawler.Exclude {
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("%w: crawler.exclude %q: %w", ErrInvalidConfig, pattern, err)
		}
	}

	if c.Crawler.RobotsAgent() == "" {
		return fmt.Errorf("%w: crawler.user_agent %q must start with a product name (letters, '-' or '_')",
			ErrInvalidConfig, c.Crawler.UserAgent)
	}

	switch c.Crawler.ParserEngine {
	case ParserEngineKatana, ParserEngineLegacy:
	default:
		return fmt.Errorf("%w: crawler.parser_engine %q must be %q or %q",
			ErrInvalidConfig, c.Crawler.ParserEngine, ParserEngineKatana, ParserEngineLegacy)
	}

	if c.Chunker.MaxRunes > maxChunkRunes {
		return fmt.Errorf("%w: chunker.max_runes must be <= %d, got %d", ErrInvalidConfig, maxChunkRunes, c.Chunker.MaxRunes)
	}

	if c.Embedding.Model == "" {
		return fmt.Errorf("%w: embedding.model must not be empty", ErrInvalidConfig)
	}

	if c.Facts.CrossPairsPerSweep < 0 {
		return fmt.Errorf("%w: facts.cross_pairs_per_sweep must be >= 0, got %d", ErrInvalidConfig, c.Facts.CrossPairsPerSweep)
	}

	if c.Embedding.Dimensions < 0 {
		return fmt.Errorf("%w: embedding.dimensions must be >= 0, got %d", ErrInvalidConfig, c.Embedding.Dimensions)
	}

	if c.Embedding.MaxRetries < 0 {
		return fmt.Errorf("%w: embedding.max_retries must be >= 0, got %d", ErrInvalidConfig, c.Embedding.MaxRetries)
	}

	if !collectionPrefixPattern.MatchString(c.VectorStore.CollectionPrefix) {
		return fmt.Errorf("%w: vector_store.collection_prefix %q must be lowercase letters, digits and underscores, starting with a letter",
			ErrInvalidConfig, c.VectorStore.CollectionPrefix)
	}

	if c.Chunker.OverlapRunes < 0 || c.Chunker.OverlapRunes >= c.Chunker.MaxRunes {
		return fmt.Errorf("%w: chunker.overlap_runes must be in [0, %d), got %d",
			ErrInvalidConfig, c.Chunker.MaxRunes, c.Chunker.OverlapRunes)
	}

	if c.Chunker.MinDocumentRunes < 0 {
		return fmt.Errorf("%w: chunker.min_document_runes must be >= 0, got %d",
			ErrInvalidConfig, c.Chunker.MinDocumentRunes)
	}

	if c.Retrieval.DefaultLimit > c.Retrieval.MaxLimit {
		return fmt.Errorf("%w: retrieval.default_limit (%d) exceeds retrieval.max_limit (%d)",
			ErrInvalidConfig, c.Retrieval.DefaultLimit, c.Retrieval.MaxLimit)
	}

	if c.Rank.Damping <= 0 || c.Rank.Damping >= 1 {
		return fmt.Errorf("%w: rank.damping must be in (0, 1), got %v", ErrInvalidConfig, c.Rank.Damping)
	}

	if c.Rank.Tolerance <= 0 {
		return fmt.Errorf("%w: rank.tolerance must be > 0, got %v", ErrInvalidConfig, c.Rank.Tolerance)
	}

	switch c.Chat.Provider {
	case ChatProviderOpenAICompatible, ChatProviderOpenAI, ChatProviderAnthropic:
	default:
		return fmt.Errorf("%w: chat.provider %q must be %q, %q or %q", ErrInvalidConfig, c.Chat.Provider,
			ChatProviderOpenAICompatible, ChatProviderOpenAI, ChatProviderAnthropic)
	}

	if c.Facts.Shortlist <= 0 || c.Facts.Shortlist >= 1 {
		return fmt.Errorf("%w: facts.shortlist must be in (0, 1)", ErrInvalidConfig)
	}

	if c.Facts.NumberShortlist <= 0 || c.Facts.NumberShortlist > c.Facts.Shortlist {
		return fmt.Errorf("%w: facts.number_shortlist must be in (0, facts.shortlist]", ErrInvalidConfig)
	}

	if c.Retrieval.PageRankWeight < 0 || c.Retrieval.SiteRankWeight < 0 {
		return fmt.Errorf("%w: retrieval.pagerank_weight and siterank_weight must be >= 0", ErrInvalidConfig)
	}

	if c.Rerank.Model == "" || c.Rerank.MaxRetries < 0 {
		return fmt.Errorf("%w: rerank.model must be set and rerank.max_retries >= 0", ErrInvalidConfig)
	}

	if c.CrawlAPI.DefaultDepth > c.CrawlAPI.MaxDepth || c.CrawlAPI.DefaultLinks > c.CrawlAPI.MaxLinks {
		return fmt.Errorf("%w: crawl_api defaults must not exceed their maximums", ErrInvalidConfig)
	}

	if c.Labs.MinSources < 0 || c.Labs.MinSources > c.Chat.ContextChunks {
		return fmt.Errorf("%w: labs.min_sources must be in [0, chat.context_chunks]", ErrInvalidConfig)
	}

	if c.Auth.Lockout > c.Auth.MaxLockout {
		return fmt.Errorf("%w: auth.lockout must not exceed auth.max_lockout", ErrInvalidConfig)
	}

	if c.Chat.Model == "" {
		return fmt.Errorf("%w: chat.model must not be empty", ErrInvalidConfig)
	}

	if c.Chat.SourceRunes < 0 {
		return fmt.Errorf("%w: chat.source_runes must be >= 0, got %d", ErrInvalidConfig, c.Chat.SourceRunes)
	}

	if c.Chat.MaxRetries < 0 {
		return fmt.Errorf("%w: chat.max_retries must be >= 0, got %d", ErrInvalidConfig, c.Chat.MaxRetries)
	}

	if t := c.Chat.Temperature; t != nil && (*t < 0 || *t > 2) {
		return fmt.Errorf("%w: chat.temperature must be in [0, 2], got %v", ErrInvalidConfig, *t)
	}

	if c.Usage.MaxCallsPerHour < 0 {
		return fmt.Errorf("%w: usage.max_calls_per_hour must be >= 0, got %d", ErrInvalidConfig, c.Usage.MaxCallsPerHour)
	}

	if c.Usage.MaxTokensPerDay < 0 {
		return fmt.Errorf("%w: usage.max_tokens_per_day must be >= 0, got %d", ErrInvalidConfig, c.Usage.MaxTokensPerDay)
	}

	if c.Search.Listen == "" {
		return fmt.Errorf("%w: search.listen must not be empty", ErrInvalidConfig)
	}

	if c.Cache.RedisMaxMemory == "" {
		return fmt.Errorf("%w: cache.redis_max_memory must not be empty", ErrInvalidConfig)
	}

	// A component timeout above the overall budget cannot be honoured: StopApp
	// caps every component with the outer deadline.
	if c.Shutdown.ComponentTimeout > c.Shutdown.Timeout {
		return fmt.Errorf("%w: shutdown.component_timeout (%s) exceeds shutdown.timeout (%s)",
			ErrInvalidConfig, c.Shutdown.ComponentTimeout.Std(), c.Shutdown.Timeout.Std())
	}

	return nil
}

func ptr[T any](v T) *T {
	return &v
}
