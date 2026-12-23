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
		`47 full MCP tools · 9-tool harness profile at /mcp?profile=harness`,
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
		`/api/knowledge/crystallize`,
		`Crystallize`,
		`View in Atlas`,
		`include_topic_ids`,
		`question_id`,
		`lab_ids`,
		`/api/knowledge/questions/`,
		`Accept as answer`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("index.html missing expected element %q", want)
		}
	}

	lab := string(labHTML)
	for _, want := range []string{
		`id="agentDriverSelect"`,
		`/api/harness/drivers`,
		`driver_id`,
		`/api/brain/hierarchy`,
		`/overlaps`,
		`/api/knowledge/concepts?topic_id=`,
		`/api/knowledge/bootstrap`,
		`/api/brain/themes/nest`,
		`/api/brain/themes/merge`,
		`id="topicThemeCrumbs"`,
		`id="topicOverlapBanner"`,
		`id="entryConceptsSection"`,
		`v2-overlap-banner`,
		`v2-theme-crumbs`,
	} {
		if !strings.Contains(lab, want) {
			t.Errorf("lab.html missing expected element %q", want)
		}
	}

	atlas := string(atlasHTML)
	for _, want := range []string{
		`data-atlas-mode="overview"`,
		`data-atlas-mode="ideas"`,
		`data-atlas-mode="constellation"`,
		`data-atlas-mode="tree"`,
		`data-atlas-mode="timeline"`,
		`/api/atlas/overview`,
		`/api/atlas/ideas`,
		`/api/knowledge/concepts`,
		`/api/knowledge/edges`,
		`/api/knowledge/bootstrap`,
		`/api/brain/hierarchy`,
		`/api/brain/themes/nest`,
		`/api/brain/themes/merge`,
		`id="atlasOverview"`,
		`id="newNoteModal"`,
		`v2-atlas-overview`,
		`v2-overview-grid`,
		`v2-overview-stats`,
		`v2-bridge-card`,
		`v2-concept-card`,
		`v2-auth-badge`,
		`v2-tree-subtoggle`,
		`v2-note-modal`,
		`/api/knowledge/questions/ledger`,
		`Investigate Bridge`,
		`Mark Resolved / Link Answer`,
		`Lab Gap`,
		`Abstained Turn`,
	} {
		if !strings.Contains(atlas, want) {
			t.Errorf("atlas.html missing expected element %q", want)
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
		".v2-atlas-overview",
		".v2-overview-grid",
		".v2-overview-stats",
		".v2-bridge-card",
		".v2-concept-card",
		".v2-auth-badge",
		".v2-overlap-banner",
		".v2-theme-crumbs",
		".v2-tree-subtoggle",
		".v2-note-modal",
		".v2-question-source",
		".v2-question-resolve",
		".v2-question-actions",
	} {
		if !strings.Contains(css, cls) {
			t.Errorf("v2.css missing expected class %q", cls)
		}
	}
}
