package harness

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestBuildConnectKitClientsAndAliases(t *testing.T) {
	cases := []struct {
		input      string
		wantClient string
		wantWorker bool
	}{
		{"acp", "acp", true},
		{"ACP", "acp", true},
		{"cli", "cli", true},
		{"worker", "cli", true},
		{"grok", "grok", false},
		{"xai", "grok", false},
		{"generic", "generic", false},
		{"mcp", "generic", false},
	}

	origin := "https://research.example.org/"

	for _, tc := range cases {
		kit, err := BuildConnectKit(tc.input, origin)
		if err != nil {
			t.Fatalf("BuildConnectKit(%q): %v", tc.input, err)
		}

		if kit.Client != tc.wantClient {
			t.Errorf("%q: client = %q, want %q", tc.input, kit.Client, tc.wantClient)
		}
		if kit.MCPEndpoint != "https://research.example.org/mcp?profile=harness" {
			t.Errorf("%q: mcp_endpoint = %q", tc.input, kit.MCPEndpoint)
		}
		if kit.FullMCPEndpoint != "https://research.example.org/mcp" {
			t.Errorf("%q: full_mcp_endpoint = %q", tc.input, kit.FullMCPEndpoint)
		}
		if kit.SkillURL != "https://research.example.org/api/harness/skill.md" {
			t.Errorf("%q: skill_url = %q", tc.input, kit.SkillURL)
		}
		if !json.Valid([]byte(kit.MCPConfigJSON)) {
			t.Errorf("%q: invalid MCPConfigJSON: %s", tc.input, kit.MCPConfigJSON)
		}
		if len(kit.Steps) == 0 || kit.Title == "" || kit.Summary == "" {
			t.Errorf("%q: missing title/summary/steps: %+v", tc.input, kit)
		}
		if tc.wantWorker && kit.WorkerCommand == "" {
			t.Errorf("%q: expected WorkerCommand", tc.input)
		}
		if tc.wantWorker && !strings.HasPrefix(kit.WorkerCommand, "arachne-worker connect --server https://research.example.org ") {
			t.Errorf("%q: WorkerCommand = %q", tc.input, kit.WorkerCommand)
		}
		if !tc.wantWorker && kit.WorkerCommand != "" {
			t.Errorf("%q: unexpected WorkerCommand: %q", tc.input, kit.WorkerCommand)
		}
	}

	// Empty origin uses default localhost origin.
	kit, err := BuildConnectKit("generic", "")
	if err != nil {
		t.Fatal(err)
	}
	if kit.MCPEndpoint != defaultOrigin+"/mcp?profile=harness" {
		t.Errorf("default origin mcp_endpoint = %q", kit.MCPEndpoint)
	}

	// Unknown client fails with ErrUnknownClient.
	if _, err := BuildConnectKit("unknown-client", origin); !errors.Is(err, ErrUnknownClient) {
		t.Errorf("unknown client err = %v, want ErrUnknownClient", err)
	}
}

func TestRenderSkillMarkdown(t *testing.T) {
	md := RenderSkillMarkdown("https://arachne.local/")

	required := []string{
		"https://arachne.local/mcp?profile=harness",
		"harness_brief",
		"harness_discover",
		"harness_conflicts",
		"harness_threads",
		"harness_atlas",
		"harness_export",
		"harness_submit_claims",
		"harness_submit_concepts",
		"harness_submit_synthesis",
		"#tag",
		"Ask the user before calling `harness_discover`",
	}

	for _, needle := range required {
		if !strings.Contains(md, needle) {
			t.Errorf("RenderSkillMarkdown missing %q", needle)
		}
	}
}
