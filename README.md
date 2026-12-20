<div align="center">
  <img src="assets/logoTransparent.png" width="220" alt="Project Arachne">
</div>

# Project Arachne

Arachne is a self-hosted research system built in Go. It is designed to make small language models, whether running locally on CPU or behind lightweight external OpenAI-compatible APIs, work reliably over large document collections in English and Russian. Crawling, hybrid retrieval, deduplication, claim verification, contradiction tracking, and persistent knowledge live in application code rather than relying on oversized model context windows.

## Capabilities

- **Research Threads, SSE Streaming, and Live Evidence Rail**: Run persistent multi-turn investigations scoped by `#tags` (`/api/threads`) with automatic follow-up query contextualization, auto-routing across direct answers, multi-hop decomposition, or search-only retrieval, real-time SSE turn streaming (`POST /api/threads/{id}/turns/stream`), and a deterministic Live Evidence Rail aggregating deduplicated sources, source conflicts, and counter-evidence across turns. Weak or missing indexed coverage sets `needs_web_lookup` and suggests tags without ever auto-fetching from the web; users can explicitly trigger web fetch with automatic deterministic page tagging (`POST /api/threads/{id}/fetch`), counter-evidence challenges (`POST /api/threads/{id}/challenge`), Raw RAG vs Harness turn comparison (`POST /api/threads/{id}/turns/{turn}/compare`), or promotion into a persistent Topic (`POST /api/threads/{id}/promote`).
- **Unified Knowledge Brain, Agent-Owned `#tags`, and Personal Bookmarks**: Query across all of your topics at once or narrow any ask or search with tri-state topic and `#tag` algebra: include (`any` union or `all` intersection), exclude (exclusions always override inclusions on overlapping pages), or leave unselected. Canonical `#tags` are deterministically computed with zero LLM calls from topic evidence and fetched pages on creation, promotion, and retag (`POST /api/brain/topics/{id}/retag`), with per-topic tag rejection (`DELETE /api/brain/topics/{id}/tags/{tag}`) so dismissed tags never return. Private personal Bookmarks and reading collections (`/api/bookmarks`) let users save topics, sources, claims, and threads without polluting canonical `#tags`. Preview resolved scopes via `/api/brain/scope/preview`, ask in `answer`, `compare`, or `decompose` mode via `/api/brain/ask`, search via `/api/brain/search`, and trace brain-wide claim provenance across all owned topics via `GET /api/brain/provenance`.
- **Parallel Topic Agents, Living Encyclopedia, and Proactive Briefings**: Steer each topic with an intent preset (`default`, `frontier`, `survey`, `contrarian`, `practical`, or `custom`) via `PUT /api/topics/{id}/intent` and launch concurrent background Topic Agent missions (`POST /api/topics/{id}/agent`) for curation, research sweeps, adversarial counter-evidence, or briefing scans. Every topic maintains a versioned Living Encyclopedia entry (`GET /api/topics/{id}/entry`, `POST /api/topics/{id}/entry/refresh`) compiled deterministically (zero LLM calls) with optional LLM polish, featuring a frontier shelf, active conflicts, and `[[wikilinks]]` to overlapping sibling topics, alongside state-aware prompt suggestions (`GET /api/topics/{id}/suggestions`) and a deduplicated Agent Briefings inbox (`GET /api/briefings`, `POST /api/briefings/scan`).
- **Global Atlas Visualizer, Zettelkasten Backlinks, Quick Capture, and Obsidian / Zotero Interop**: Inspect your entire personal knowledge graph in `GET /api/atlas/graph` (powering interactive Force, Tree, and Timeline views with tri-state scope filtering), highlighting topic hubs, bridge sources, semantic bridges, cross-topic contradictions, and the timeline frontier. Inspect zero-LLM automatic Zettelkasten cross-topic backlinks (`GET /api/topics/{id}/backlinks`) scored by shared tags, subjects, sources, domains, citations, and claims, and sniff pasted URLs, DOIs, BibTeX, or notes with Quick Capture (`POST /api/capture/sniff`). Export your whole brain or a single topic as a clean Obsidian Vault `.zip` with YAML frontmatter and `[[wikilinks]]` (`GET /api/export/obsidian`), export bibliographies in CSL-JSON or BibTeX (`GET /api/export/zotero?format=csljson|bib`), import Zotero CSL-JSON or BibTeX libraries (`POST /api/topics/{id}/import/zotero`), or sync live from the Zotero Web API v3 (`POST /api/topics/{id}/sync/zotero`).
- **Research labs, lineage map, interstitial/title guards, and honest coverage**: Organize private per-user research topics/labs (`/topics/{id}` and `/labs/{id}`) on top of a shared crawled and indexed base. Add individual web pages, site crawls, uploaded documents (PDF, Office files, EPUB, and scanned files via Apache Tika with English and Russian OCR), or run multi-round topic discovery across SearXNG and OpenAlex with reference and citation expansion. Deterministic interstitial/bot-wall guards and title cleaners reject anti-bot challenge pages and scrub noisy site chrome before indexing; reading retries blocked or empty pages via alternate paper URLs and JS-rendered fetches, while coverage combines Chapman/Seber 95% confidence intervals, Chao1 richness estimates, and two-stable-rounds saturation checks. The Research Map Lineage Timeline plots discovered works by publication year, subtopic, and citation links so you can trace how ideas developed and steer keep/drop verdicts.
- **Fact Ledger and Evidence & Contradiction Graph**: Extract short claims in the background, each anchored to verbatim sentences from its source page. MinHash page sketches and quote overlap group copies and reprints so mirrors do not inflate independent-source counts. Related facts are compared across pages to catch contradictions (including numeric discrepancies) and link corroborating claims across English and Russian. The Evidence & Contradiction Graph exposes copy clusters, echo chambers, single-source claims, cross-language corroboration, and zombie claims (older claims still echoed after newer contradicting sources).
- **Hypothesis Workspace**: Track per-lab hypotheses and evaluate each one against the lab's Fact Ledger. Evaluation classifies relevant facts as supporting, challenging, or nuancing, counts independent texts and cross-language coverage, lists evidence gaps, updates the hypothesis status, and exports quote-anchored Markdown (`#:~:text=`), BibTeX, and LaTeX dossiers.
- **Quote-Anchored Evidence Matrices**: Build Source x Column comparison tables across a lab's indexed pages using suggested or custom columns (up to 6). Every populated cell anchors to a verbatim quote verified against the page text, flags conflicting values across sources, and exports to quote-anchored Markdown (`#:~:text=`), CSV, or LaTeX.
- **Grounded answers and claim verification**: Combine dense vector search and BM25 in Milvus with Reciprocal Rank Fusion and a cross-encoder reranker. Answers stream with inline citations, followed by per-claim verification against cited excerpts, source conflict detection, code-gated abstention signals (verified share, term coverage, weak relevance, unresolved conflicts), and a slide-over Evidence Inspector.
- **Counter-evidence search**: Generate disconfirming queries in English and Russian from a claim, deduplicate external web results, classify each result as `challenges`, `nuances`, `supports`, or `unclear`, and optionally ingest challenging sources into a lab.
- **Living research reviews and academic exports**: Build versioned, multi-section reports grounded in lab sources with per-section claim verification. Arachne monitors cited pages for drift, proposes updates for drifted claims, supports opt-in per-lab scheduled watches, and provides quote-anchored academic exports (`#:~:text=` Markdown, BibTeX, and LaTeX across reports/artifacts, matrices, and hypotheses).
- **Research Harness (Protocol, PRISMA, Audit Bundle, Corpus Health, Compare, Multi-Hop, and Claim Provenance)**: Define structured per-lab inclusion/exclusion protocols (`GET`/`PUT /api/labs/{id}/protocol`), track live PRISMA screening funnels (`GET /api/labs/{id}/prisma`), and export self-contained `.zip` reproducibility audit bundles (`GET /api/labs/{id}/audit-bundle`). Inspect Corpus Health & Information-Theoretic Entropy (domain/language Shannon entropy, Pielou evenness, effective domains $2^H$, Gini concentration, copy-inflation ratio, temporal recency, review audit) alongside load-bearing source fragility (`GET /api/labs/{id}/health`), trace any claim's full epistemic provenance chain and downstream impact (`GET /api/labs/{id}/provenance`), benchmark Raw RAG vs Arachne Harness side-by-side (`POST /api/labs/{id}/compare`), and decompose multi-hop questions into verified sub-hops (`POST /api/labs/{id}/decompose`).
- **LLM usage tracking, prompt-prefix caching, and budget guardrails**: Prompts place static instructions and source blocks before variable tails to maximize prefix cache hits. Track global and per-lab call counts and prompt/completion/cached tokens via `/api/usage` and `/api/labs/{id}/usage`, set optional rolling limits in the `usage:` config block (`max_calls_per_hour`, `max_tokens_per_day`, `pause_background`), and pause or resume background LLM loops (`digest`, `relate`) live via `POST /api/usage/background` or MCP `usage_stats`.
- **Persistent search and answer history**: Keep per-user search and answer history with saved snapshots and one-click re-runs.
- **MCP server**: Expose 44 tools over a streamable HTTP endpoint at `/mcp` (authenticated with per-user API tokens) and a local stdio bridge (`cmd/arachne-mcp`).

## Architecture

| Component | Role |
| --- | --- |
| Go 1.26 services (`cmd/`) | `web-crawler` (crawl, parse, index, fact digestion), `search` (web UI, HTTP API, `/mcp`, research threads, unified brain, topic agents, Living Encyclopedia, global Atlas, Obsidian/Zotero interop, answering, verification, labs, hypotheses, matrices, reports, watches), `arachne-lite` (single-process search + crawler with env/file secrets and in-memory queues), `rank` (PageRank and SiteRank), `reembed` (Milvus re-indexing), `user` (account and token CLI), `eval` (retrieval metrics), `arachne-mcp` (stdio MCP bridge) |
| PostgreSQL 18 | Pages, link graph, PageRank/SiteRank, index queue, accounts, personal bookmarks, research threads and turns, topics/labs, multi-topic page memberships, Living Encyclopedia entries, agent missions and briefings, Fact Ledger, hypotheses, evidence matrices, reports, history, watches |
| Milvus 2.6.24 | Standalone vector store (embedded etcd) for dense + BM25 hybrid chunk retrieval |
| Redis | Page cache, `robots.txt` cache, document hashes, crawl run state |
| Apache Kafka | Crawl run and task queues (`arachne.runs`, `arachne.tasks`) |
| HashiCorp Vault | Runtime secrets, service endpoints, and key sealing for user-supplied model keys |
| SearXNG | External web search for lab gathering, web lookup, and counter-evidence (localhost only by default) |
| Apache Tika (`documents` profile) | Text and OCR extraction for PDF, Office, EPUB, and scanned lab files |
| OpenAlex | Academic paper search, reference lookup, and citation expansion (optional free `OPENALEX_API_KEY`) |
| Embedding and chat backends | Bundled Ollama (`qwen3-embedding:0.6b` and `qwen3:4b-instruct` on CPU by default), bundled vLLM CPU (`EMBEDDER=vllm`), or external OpenAI-compatible, OpenAI, and Anthropic APIs |
| Reranker | Bundled llama.cpp server (`bge-reranker-v2-m3` on CPU by default), external `/v1/rerank` API, or disabled (`RERANKER=off`) |
| Jaeger and Kafka UI (`observability` profile) | Optional OpenTelemetry trace viewer and Kafka topic UI; off by default to save RAM on single-node hosts |

## Quick start

Prerequisites: Docker with Compose v2, `make`, `jq`, `python3`, and `curl`.

### Local CPU stack

```bash
make up
make user NAME=admin ADMIN=1
make token NAME=admin
make smoke
```

`make up` starts the infrastructure, initializes and seeds Vault, pulls the default Ollama models, and builds and starts `crawler`, `search`, and `ranker`. Sign-up is closed by default, so create the first account with `make user`. Open `http://localhost:8090` to use the web UI.

### Lite single-node mode

For a smaller single-node footprint without Kafka, Vault, or Jaeger, run `arachne-lite` with env/file secrets and in-memory queues:

```bash
cp configs/lite.env.example lite.env   # set EMBEDDING_BASE_URL and optional keys
make up-lite
make down-lite
```

`docker-compose.lite.yml` starts only PostgreSQL, Redis, Milvus, SearXNG (plus Tika when `documents.enabled: true`), and the single-process `arachne-lite` binary.

### External OpenAI-compatible provider

Overlay a provider config such as `configs/bothub.yml` on top of `configs/config.yml` and pass the endpoint URLs and keys:

```bash
make up \
  CONFIG_PATH=configs/config.yml,configs/bothub.yml \
  EMBEDDING_BASE_URL=https://api.example.com/v1 EMBEDDING_API_KEY=... \
  CHAT_BASE_URL=https://api.example.com/v1 CHAT_API_KEY=... \
  RERANK_BASE_URL=https://api.example.com/v1 RERANK_API_KEY=...
```

Setting `EMBEDDING_BASE_URL`, `CHAT_BASE_URL`, and `RERANK_BASE_URL` switches those roles to external mode, skips starting Ollama and the local reranker container, stores the mode choices in `main.env`, and keeps the URLs and keys in Vault for later `make up` runs. Additional config overlays live in `configs/` (`vllm.yml`, `chat-openai.yml`, `chat-anthropic.yml`, `dmr.yml`).

### Optional observability and port overrides

Jaeger and Kafka UI are behind the `observability` Compose profile and do not start by default. To enable them:

```bash
OBSERVABILITY=1 make up
```

When enabled, Kafka UI listens on `http://localhost:8080` and Jaeger on `http://localhost:16686`. `make down` and `make reset` stop all optional profiles, including `observability`.

To override host ports without editing `docker-compose.yml`, place overrides in a `.env` file in the repository root:

```dotenv
SEARCH_PORT=8090
POSTGRES_PORT=5432
REDIS_PORT=6379
KAFKA_PORT=29092
MILVUS_PORT=19530
VAULT_PORT=8200
SEARXNG_PORT=8888
TIKA_PORT=9998
KAFKA_UI_PORT=8080
JAEGER_UI_PORT=16686
```

### MCP server and stdio bridge

The server exposes 44 tools over streamable HTTP at `/mcp`, authenticated with a per-user bearer token from Settings (or `make token`):

| Area | Tools |
| --- | --- |
| Research Threads | `list_threads`, `read_thread`, `thread_ask` |
| Unified Brain, Global Atlas & Backlinks | `brain_ask`, `brain_scope_preview`, `atlas_graph`, `topic_backlinks` |
| Personal Bookmarks | `list_bookmarks`, `save_bookmark` |
| Topic Agents, Encyclopedia & Briefings | `topic_entry`, `topic_agent_dispatch`, `list_briefings` |
| Search, answers, and history | `search`, `ask`, `save_answer`, `find_counter_evidence`, `list_history`, `read_history` |
| Labs and topic research | `list_labs`, `get_lab`, `create_lab`, `add_sources`, `set_lab_watch`, `research`, `set_work`, `read_map` |
| Research Harness | `lab_protocol`, `lab_health`, `claim_provenance`, `compare_answer`, `decompose_question` |
| Fact Ledger and evidence graph | `find_facts`, `evidence_graph` |
| Hypotheses | `list_hypotheses`, `create_hypothesis`, `evaluate_hypothesis` |
| Evidence matrices | `list_matrices`, `build_matrix`, `read_matrix` |
| Reports | `draft_report`, `write_report`, `read_report`, `report_proposals` |
| Usage and guardrails | `usage_stats` |

For agents that connect over stdio rather than streamable HTTP, install the local bridge and point it at your running server:

```bash
make mcp
ARACHNE_URL=http://localhost:8090 ARACHNE_TOKEN=arachne_... arachne-mcp
```

## Development

Requires Go 1.26.

```bash
go vet ./...
go test -race ./...
```

Run infrastructure in Docker with host-reachable addresses and start the crawler on your machine:

```bash
make dev
make run
```

Install the local MCP bridge into `$(go env GOPATH)/bin`:

```bash
make mcp
```

Run `make help` for the full list of targets (`crawl`, `search`, `rank`, `reembed`, `eval`, `test-integration`, `down`, `reset`).

## License

MIT License. See [LICENSE](LICENSE).
