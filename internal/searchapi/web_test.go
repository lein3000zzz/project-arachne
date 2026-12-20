package searchapi

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

func TestWebTemplatesCSPAndHarnessUI(t *testing.T) {
	t.Parallel()

	forbiddenStyle := regexp.MustCompile(`(?i)<style\b|\bstyle\s*=|\.style\.`)
	pages := map[string][]byte{
		"index.html":    indexHTML,
		"settings.html": settingsHTML,
		"lab.html":      labHTML,
		"atlas.html":    atlasHTML,
	}

	for name, raw := range pages {
		if m := forbiddenStyle.FindString(string(raw)); m != "" {
			t.Errorf("%s violates style-src 'self' CSP: matched %q", name, m)
		}
	}

	settings := string(settingsHTML)
	for _, want := range []string{
		`id="driversCard"`,
		`/api/harness/drivers`,
		`/api/harness/connect/`,
		`/api/harness/skill.md`,
		`/api/harness/jobs?limit=15`,
		`44 full MCP tools · 8-tool harness profile at /mcp?profile=harness`,
		`is-online`,
		`is-offline`,
		`is-configured`,
		`is-error`,
		`data-client="acp"`,
		`data-client="cli"`,
		`data-client="grok"`,
		`data-client="generic"`,
	} {
		if !strings.Contains(settings, want) {
			t.Errorf("settings.html missing expected harness element %q", want)
		}
	}

	index := string(indexHTML)
	for _, want := range []string{
		`id="driverSelect"`,
		`arachne.driver_id`,
		`/api/harness/drivers`,
		`epistemic_stamp`,
		`second-opinion`,
		`second_opinions`,
		`v2-epistemic-stamp`,
		`v2-second-opinion`,
		`v2-second-opinion-picker`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("index.html missing expected harness element %q", want)
		}
	}

	lab := string(labHTML)
	for _, want := range []string{
		`id="agentDriverSelect"`,
		`/api/harness/drivers`,
		`driver_id`,
	} {
		if !strings.Contains(lab, want) {
			t.Errorf("lab.html missing expected harness element %q", want)
		}
	}

	cssBytes, err := fs.ReadFile(webFiles, "web/static/v2.css")
	if err != nil {
		t.Fatalf("read v2.css: %v", err)
	}
	css := string(cssBytes)
	for _, cls := range []string{
		".v2-driver-select",
		".v2-driver-list",
		".v2-driver-row",
		".v2-status-dot",
		".v2-connect-tabs",
		".v2-code-block",
		".v2-epistemic-stamp",
		".v2-second-opinion",
		".v2-second-opinion-picker",
		".v2-job-list",
		".v2-atlas-tree",
		".v2-tree-topic",
		".v2-tree-leaf",
	} {
		if !strings.Contains(css, cls) {
			t.Errorf("v2.css missing expected class %q", cls)
		}
	}
}
