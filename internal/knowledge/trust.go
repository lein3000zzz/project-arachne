package knowledge

import (
	"slices"
	"strings"
	"unicode"
	"web-crawler/internal/copies"
)

// The trust policy for concepts and edges. AuthorshipVerified is minted only by
// the server itself, in BootstrapFromFacts and CrystallizeTurn; whatever comes
// in over HTTP, MCP or the harness goes through the functions below.

const (
	// serverDriverID is what the threads service stamps on turns its own model
	// wrote. Write-backs carry no driver ID, so it cannot be claimed from outside.
	serverDriverID     = "server-default"
	externalNamePrefix = "external:"

	// compiledMark signs, as their driver, the concepts bootstrap compiles from
	// claims agents submitted: agent_verified, yet bootstrap's own to rebuild.
	// It is a reserved name, so no outside concept can carry it.
	compiledMark = "deterministic"
)

// Compared with case, spacing and punctuation set aside. The last two are what
// the encyclopedia signs its own entries with.
var reservedAgentNames = map[string]struct{}{
	"server": {}, "serverdefault": {}, "arachne": {}, "arachneserver": {},
	"deterministic": {}, "llm": {},
}

// IsReservedAgentName reports whether name reads as the server's own.
func IsReservedAgentName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(lower, "llm:") {
		return true
	}

	bare := strings.Map(func(r rune) rune {
		if latin, ok := lookalikes[r]; ok {
			return latin
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, lower)

	_, reserved := reservedAgentNames[bare]
	return reserved || strings.HasPrefix(bare, "serverdefault") || strings.HasPrefix(bare, "arachneserver")
}

// Cyrillic letters that pass for Latin ones.
var lookalikes = map[rune]rune{
	'а': 'a', 'е': 'e', 'о': 'o', 'р': 'p', 'с': 'c', 'у': 'y', 'х': 'x', 'ѕ': 's', 'і': 'i', 'һ': 'h', 'ԁ': 'd', 'ӏ': 'l',
}

// ExternalAgentName is the name to record for an outside agent or model: its
// own, prefixed when it would pass for the server's.
func ExternalAgentName(name string) string {
	name = strings.TrimSpace(name)
	if IsReservedAgentName(name) {
		return externalNamePrefix + name
	}
	return name
}

// SanitizeConceptInput drops what only the server may assert about a new
// concept. Applying it twice changes nothing.
func SanitizeConceptInput(in ConceptInput) ConceptInput {
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	authorship := strings.ToLower(strings.TrimSpace(in.Authorship))
	hasEvidence := len(normalizeStrings(in.SourceURLs))+len(normalizeStrings(in.FactIDs)) > 0

	switch {
	case kind == KindUserNote || authorship == AuthorshipUserNote:
		authorship = AuthorshipUserNote
	case authorship == AuthorshipVerified && !hasEvidence && kind != KindQuestion:
		authorship = AuthorshipUserNote
	case authorship == "" || authorship == AuthorshipVerified:
		authorship = AuthorshipAgentVerified
	}

	in.Authorship = authorship
	in.IndependentTexts = 0
	in.DriverName = ExternalAgentName(in.DriverName)
	in.Model = ExternalAgentName(in.Model)
	return in
}

// SanitizeEdgeInput does the same for an edge. Whether its ends are grounded
// enough for agent_verified is checked by CreateEdge, which can look them up.
func SanitizeEdgeInput(in EdgeInput) EdgeInput {
	in.Authorship = strings.ToLower(strings.TrimSpace(in.Authorship))
	switch in.Authorship {
	case "":
		in.Authorship = AuthorshipUserNote
	case AuthorshipVerified:
		in.Authorship = AuthorshipAgentVerified
	}
	return in
}

// restsOnEvidence says whether an edge may lean on c.
func restsOnEvidence(c Concept) bool {
	if c.Authorship == AuthorshipUserNote {
		return false
	}
	return c.Kind == KindQuestion || len(c.SourceURLs)+len(c.FactIDs) > 0
}

// edgeHolds says whether both ends of an edge bear it. A question asserts
// nothing, so an answer to one rests on the answer alone, whoever asked.
func edgeHolds(from, to Concept, relation string) bool {
	if relation == RelAnswers && to.Kind == KindQuestion {
		return restsOnEvidence(from)
	}
	return restsOnEvidence(from) && restsOnEvidence(to)
}

// editedAuthorship is who a concept is by after an outside edit: the user, once
// they rewrote its text. A verified concept stays so only while everything the
// server vouched for is as it was: its tags, topics and questions may change.
func editedAuthorship(before, after Concept, byAgent bool) string {
	switch {
	case after.Authorship == AuthorshipUserNote, before.BodyMarkdown != after.BodyMarkdown && !byAgent:
		return AuthorshipUserNote
	case before.Authorship == AuthorshipVerified && contentEdited(before, after):
		return AuthorshipAgentVerified
	default:
		return after.Authorship
	}
}

func contentEdited(before, after Concept) bool {
	return before.BodyMarkdown != after.BodyMarkdown ||
		before.Summary != after.Summary ||
		before.EpistemicStatus != after.EpistemicStatus ||
		before.Kind != after.Kind ||
		before.Contested != after.Contested ||
		!sameStrings(before.SourceURLs, after.SourceURLs) ||
		!sameStrings(before.FactIDs, after.FactIDs) ||
		!sameSubject(before.Title, after.Title)
}

// sameSubject allows for case and spacing only: "C++" and "C", or "X helps Y"
// and "X harms Y", are close titles for different things.
func sameSubject(a, b string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
}

// claimedStatus is the status to record when a caller asks for one: consensus
// is earned by independent texts, never claimed.
func claimedStatus(requested, derived string) string {
	if requested == StatusConsensus {
		return derived
	}
	return requested
}

// CountIndependentTexts counts the distinct texts behind urls: a mirror or a
// re-post, told by its stored sketch, is not a second source.
func CountIndependentTexts(urls []string, sketches map[string]copies.Sketch) int {
	urls = normalizeStrings(urls)
	uf := newDistillUF(len(urls))
	for i := range urls {
		for j := i + 1; j < len(urls); j++ {
			if copies.Same(sketches[urls[i]], sketches[urls[j]]) {
				uf.union(i, j)
			}
		}
	}
	return uf.count()
}

func sameStrings(a, b []string) bool {
	return slices.Equal(normalizeStrings(a), normalizeStrings(b))
}

// without lists the items of a that b lacks.
func without(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(s string) bool { return slices.Contains(b, s) })
}
