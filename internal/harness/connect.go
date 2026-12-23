package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var ErrUnknownClient = errors.New("unknown connect client; expected one of acp, cli, grok, generic")

const defaultOrigin = "http://localhost:8080"

// ConnectKit contains ready-to-paste configuration and onboarding instructions
// for connecting an external agent or provider to the research harness.
type ConnectKit struct {
	Client          string   `json:"client"`
	Title           string   `json:"title"`
	Summary         string   `json:"summary"`
	MCPEndpoint     string   `json:"mcp_endpoint"`
	FullMCPEndpoint string   `json:"full_mcp_endpoint"`
	MCPConfigJSON   string   `json:"mcp_config_json"`
	WorkerCommand   string   `json:"worker_command,omitempty"`
	Steps           []string `json:"steps"`
	SkillURL        string   `json:"skill_url"`
}

func normalizeOrigin(origin string) string {
	o := strings.TrimRight(strings.TrimSpace(origin), "/")
	if o == "" {
		return defaultOrigin
	}
	return o
}

func canonicalClient(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "acp":
		return "acp", nil
	case "cli", "worker":
		return "cli", nil
	case "grok", "xai":
		return "grok", nil
	case "generic", "mcp":
		return "generic", nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownClient, raw)
	}
}

// workerCommand is what cmd/arachne-worker parses; a test there holds it to that.
func workerCommand(server, name, adapter string) string {
	return fmt.Sprintf("arachne-worker connect --server %s --token <ARACHNE_API_TOKEN> --name %s --adapter %s --cmd <AGENT_BINARY>", server, name, adapter)
}

func BuildConnectKit(client, origin string) (ConnectKit, error) {
	kind, err := canonicalClient(client)
	if err != nil {
		return ConnectKit{}, err
	}

	base := normalizeOrigin(origin)
	mcpEndpoint := base + "/mcp?profile=harness"
	fullMCPEndpoint := base + "/mcp"
	skillURL := base + "/api/harness/skill.md"

	mcpConfig := marshalIndented(map[string]any{
		"mcpServers": map[string]any{
			"arachne-harness": map[string]any{
				"type": "http",
				"url":  mcpEndpoint,
				"headers": map[string]string{
					"Authorization": "Bearer <ARACHNE_API_TOKEN>",
				},
			},
		},
	})

	switch kind {
	case "acp":
		workerCmd := workerCommand(base, "local-acp", "acp")
		return ConnectKit{
			Client:          "acp",
			Title:           "ACP Agent (MCP + Local Worker)",
			Summary:         "Connect an Agent Client Protocol (ACP) runtime to the scoped 9-tool MCP harness and optionally bridge it into Web Chat as a live worker driver.",
			MCPEndpoint:     mcpEndpoint,
			FullMCPEndpoint: fullMCPEndpoint,
			MCPConfigJSON:   mcpConfig,
			WorkerCommand:   workerCmd,
			SkillURL:        skillURL,
			Steps: []string{
				"Create a personal API token in Settings -> API Tokens (prefix arachne_).",
				"Add the MCP server configuration JSON to your ACP client and replace <ARACHNE_API_TOKEN>.",
				"Download or reference the research contract at " + skillURL + " so the agent follows the harness workflow.",
				"(Optional) Run the worker command with your ACP agent in place of <AGENT_BINARY>: it registers itself as a worker_acp driver and accepts research turns directly from Web Chat.",
			},
		}, nil

	case "cli":
		workerCmd := workerCommand(base, "local-cli", "cli")
		return ConnectKit{
			Client:          "cli",
			Title:           "CLI / Local Worker Agent",
			Summary:         "Connect a terminal or headless CLI agent over Streamable HTTP MCP and optionally run a local worker bridge for queued chat turns.",
			MCPEndpoint:     mcpEndpoint,
			FullMCPEndpoint: fullMCPEndpoint,
			MCPConfigJSON:   mcpConfig,
			WorkerCommand:   workerCmd,
			SkillURL:        skillURL,
			Steps: []string{
				"Create a personal API token in Settings -> API Tokens (prefix arachne_).",
				"Configure your CLI client with the MCP server JSON pointing at " + mcpEndpoint + ".",
				"Fetch the harness skill contract from " + skillURL + " into your agent's instructions directory.",
				"(Optional) Run the worker command with your CLI agent in place of <AGENT_BINARY>: it registers itself as a worker_cli driver and handles queued jobs.",
			},
		}, nil

	case "grok":
		xaiDriverSnippet := marshalIndented(map[string]any{
			"driver": map[string]any{
				"name":     "xAI Grok",
				"kind":     string(KindHTTPXAI),
				"base_url": DefaultXAIBaseURL,
				"model":    DefaultXAIModel,
				"api_key":  "<XAI_API_KEY>",
			},
			"mcpServers": map[string]any{
				"arachne-harness": map[string]any{
					"type": "http",
					"url":  mcpEndpoint,
					"headers": map[string]string{
						"Authorization": "Bearer <ARACHNE_API_TOKEN>",
					},
				},
			},
		})
		return ConnectKit{
			Client:          "grok",
			Title:           "xAI Grok (Direct HTTP Driver + MCP)",
			Summary:         "Use xAI Grok directly in Web Chat via an encrypted http_xai driver (default grok-3-mini) or connect an xAI tool-calling client via MCP.",
			MCPEndpoint:     mcpEndpoint,
			FullMCPEndpoint: fullMCPEndpoint,
			MCPConfigJSON:   xaiDriverSnippet,
			SkillURL:        skillURL,
			Steps: []string{
				"Create an xAI API key and register a driver via POST /api/harness/drivers with kind \"http_xai\" (base_url defaults to " + DefaultXAIBaseURL + ", model defaults to " + DefaultXAIModel + ").",
				"Test the driver with POST /api/harness/drivers/{id}/test and optionally mark it as your default.",
				"To call harness tools from an external Grok workflow, configure Streamable HTTP MCP at " + mcpEndpoint + " with a personal API token.",
				"Attach the contract at " + skillURL + " to enforce brief-first retrieval and verified write-backs.",
			},
		}, nil

	default:
		return ConnectKit{
			Client:          "generic",
			Title:           "Generic MCP Client",
			Summary:         "Connect any MCP-capable client to the compact 9-tool research harness profile over Streamable HTTP.",
			MCPEndpoint:     mcpEndpoint,
			FullMCPEndpoint: fullMCPEndpoint,
			MCPConfigJSON:   mcpConfig,
			SkillURL:        skillURL,
			Steps: []string{
				"Create a personal API token in Settings -> API Tokens (prefix arachne_).",
				"Paste the MCP server JSON into your client configuration and set the Bearer token.",
				"Load the research harness contract from " + skillURL + " into your agent's system prompt or skills directory.",
				"Use " + fullMCPEndpoint + " only if your workflow explicitly needs administrative or non-harness tools.",
			},
		}, nil
	}
}

func marshalIndented(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b)
}

// RenderSkillMarkdown generates the concise SKILL.md research harness contract
// for any connected agent.
func RenderSkillMarkdown(origin string) string {
	base := normalizeOrigin(origin)
	mcpURL := base + "/mcp?profile=harness"

	var sb strings.Builder
	sb.WriteString("---\n")
	sb.WriteString("name: arachne-research-harness\n")
	sb.WriteString("description: Grounded research workflow contract for the Arachne 9-tool MCP harness.\n")
	sb.WriteString("---\n\n")
	sb.WriteString("# Arachne Research Harness Contract\n\n")
	sb.WriteString("Connect via Streamable HTTP MCP at `" + mcpURL + "` with `Authorization: Bearer <ARACHNE_API_TOKEN>`.\n\n")
	sb.WriteString("## Operating Rules\n\n")
	sb.WriteString("1. **Always call `harness_brief` first.** Read existing coverage, verified claims, open conflicts, and active topic scope before running any search or drafting a synthesis.\n")
	sb.WriteString("2. **Respect `#tag` algebra everywhere.** Propagate included tags (`#tag`), excluded tags (`-#tag`), and `match_mode` (`any` or `all`) across every search, read, and write-back call. Never silently widen scope.\n")
	sb.WriteString("3. **Leads are not evidence.** The `leads` block of a brief (concepts, hidden bridges, open questions) may shape your queries and scope. Never cite it or state anything on its word: follow a concept's `fact_ids` and `source_urls` to the evidence, and treat `user_note` concepts as unverified personal notes.\n")
	sb.WriteString("4. **Ask the user before calling `harness_discover`.** External web and scholarly discovery triggers crawling and indexing. State the exact gap, proposed query, and target tags, and wait for user approval.\n")
	sb.WriteString("5. **Surface conflicts explicitly.** When evidence disagrees, inspect it with `harness_conflicts` and report supporting vs. contradicting sources side by side rather than averaging them away.\n")
	sb.WriteString("6. **Write back verified findings.** Persist atomic, source-grounded claims with `harness_submit_claims`, concepts and typed relations resting on those facts with `harness_submit_concepts`, and structured, cited syntheses with `harness_submit_synthesis` so future turns and agents build on verified state.\n")
	sb.WriteString("7. **Abstain when evidence is insufficient.** Distinguish verified claims from hypotheses, cite concrete source URLs/IDs, and state clearly what could not be verified.\n\n")
	sb.WriteString("## The 9 Harness Tools\n\n")
	sb.WriteString("| Tool | Purpose | Gate |\n")
	sb.WriteString("| --- | --- | --- |\n")
	sb.WriteString("| `harness_brief` | Load scoped research state: ranked passages, verified claims, conflicts, and non-citable leads | Call first |\n")
	sb.WriteString("| `harness_discover` | Run external web/scholar search and ingest new sources | **Ask user first** |\n")
	sb.WriteString("| `harness_conflicts` | Inspect contradictions, corpus health, and fragile sources of a topic | Local read |\n")
	sb.WriteString("| `harness_threads` | List, read, create, and ask in research threads | Local read |\n")
	sb.WriteString("| `harness_atlas` | Navigate topics, tags, concepts, hidden bridges, and the open-question ledger | Local read |\n")
	sb.WriteString("| `harness_export` | Export PRISMA, Obsidian summary, BibTeX, or CSL-JSON | Local read |\n")
	sb.WriteString("| `harness_submit_claims` | Write back verified, source-cited claims into the fact ledger | Write-back |\n")
	sb.WriteString("| `harness_submit_concepts` | Write back concepts resting on ledger facts, and typed relations between them | Write-back |\n")
	sb.WriteString("| `harness_submit_synthesis` | Write back a grounded research synthesis with citations and open conflicts | Write-back |\n\n")
	sb.WriteString("## Tag Scope Syntax\n\n")
	sb.WriteString("- Include tags: `#systems`, `#rag` (matches pages/topics tagged with these terms).\n")
	sb.WriteString("- Exclude tags: `-#draft`, `-#deprecated` (removes matching pages/topics before retrieval).\n")
	sb.WriteString("- Match mode: `any` (union of included tags) or `all` (intersection of included tags).\n")

	return sb.String()
}
