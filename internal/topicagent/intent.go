package topicagent

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalid        = errors.New("invalid topic agent request")
	ErrNotFound       = errors.New("topic agent record not found")
	ErrMissionRunning = errors.New("a mission is already running for this topic")
	ErrUnavailable    = errors.New("topic agent service unavailable")
	ErrPolish         = errors.New("the model could not polish the encyclopedia entry")
)

const maxCustomIntentRunes = 1000

// IntentPreset names a research steering profile for a topic agent.
type IntentPreset string

const (
	IntentDefault    IntentPreset = "default"
	IntentFrontier   IntentPreset = "frontier"
	IntentSurvey     IntentPreset = "survey"
	IntentContrarian IntentPreset = "contrarian"
	IntentPractical  IntentPreset = "practical"
	IntentCustom     IntentPreset = "custom"
)

// Intent pairs a normalized preset with an optional custom steering prompt.
type Intent struct {
	Preset IntentPreset `json:"preset"`
	Custom string       `json:"custom,omitempty"`
}

// IntentInfo describes one selectable intent preset for UIs and agents.
type IntentInfo struct {
	ID          IntentPreset `json:"id"`
	Label       string       `json:"label"`
	Description string       `json:"description"`
	Directive   string       `json:"directive"`
}

var intentCatalog = []IntentInfo{
	{
		ID:          IntentDefault,
		Label:       "Balanced Research",
		Description: "Broad coverage and verification with no directional bias.",
		Directive:   "Prioritize balanced coverage, independent corroboration, and explicit attribution without favoring any single angle.",
	},
	{
		ID:          IntentFrontier,
		Label:       "Frontier & Latest",
		Description: "Newest and most relevant articles and papers first.",
		Directive:   "Prioritize the most recent papers, releases, and primary updates; highlight what changed recently over older background.",
	},
	{
		ID:          IntentSurvey,
		Label:       "Foundational Survey",
		Description: "Deep foundational survey tracing classic-to-modern citation lineage.",
		Directive:   "Trace the foundational works and citation lineage from seminal papers to modern consensus, noting how definitions evolved.",
	},
	{
		ID:          IntentContrarian,
		Label:       "Contrarian Stress-Test",
		Description: "Adversarial stress-test focusing on counter-evidence, edge cases, and conflicts.",
		Directive:   "Actively foreground counter-evidence, contested claims, failure modes, and boundary conditions where consensus breaks down.",
	},
	{
		ID:          IntentPractical,
		Label:       "Practical & Benchmarks",
		Description: "Implementations, benchmarks, code, and real-world trade-offs.",
		Directive:   "Focus on concrete implementations, measured benchmarks, operational trade-offs, and reproducible engineering constraints.",
	},
	{
		ID:          IntentCustom,
		Label:       "Custom Steering",
		Description: "User-provided steering prompt tailored to a specific angle.",
		Directive:   "Follow the user's custom steering directive while keeping every claim strictly grounded in cited sources.",
	},
}

// IntentCatalog returns a fresh copy of all supported intent presets.
func IntentCatalog() []IntentInfo {
	out := make([]IntentInfo, len(intentCatalog))
	copy(out, intentCatalog)
	return out
}

// NormalizeIntent validates and canonicalizes a preset and optional custom text.
func NormalizeIntent(preset, custom string) (Intent, error) {
	p := IntentPreset(strings.ToLower(strings.TrimSpace(preset)))
	c := strings.TrimSpace(custom)

	if utf8.RuneCountInString(c) > maxCustomIntentRunes {
		return Intent{}, fmt.Errorf("%w: custom_intent must be at most %d characters", ErrInvalid, maxCustomIntentRunes)
	}

	if p == "" {
		if c != "" {
			p = IntentCustom
		} else {
			p = IntentDefault
		}
	}

	switch p {
	case IntentDefault, IntentFrontier, IntentSurvey, IntentContrarian, IntentPractical:
		return Intent{Preset: p, Custom: c}, nil
	case IntentCustom:
		if c == "" {
			return Intent{}, fmt.Errorf("%w: custom intent requires non-empty custom_intent", ErrInvalid)
		}
		return Intent{Preset: IntentCustom, Custom: c}, nil
	default:
		return Intent{}, fmt.Errorf("%w: unknown intent preset %q", ErrInvalid, preset)
	}
}

// PromptDirective returns a compact steering instruction suited for small models.
func PromptDirective(intent Intent) string {
	custom := strings.TrimSpace(intent.Custom)
	if intent.Preset == IntentCustom {
		if custom == "" {
			return intentCatalog[0].Directive
		}
		return "Custom research focus: " + custom + " Keep every claim grounded in cited sources."
	}

	base := intentCatalog[0].Directive
	for _, info := range intentCatalog {
		if info.ID == intent.Preset {
			base = info.Directive
			break
		}
	}

	if custom != "" {
		return base + " Additional focus: " + custom
	}

	return base
}
