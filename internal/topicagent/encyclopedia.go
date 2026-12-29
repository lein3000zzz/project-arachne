package topicagent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/artifacts"
	"web-crawler/internal/llm"
)

const (
	maxFrontierItems  = 12
	maxSynthesisFacts = 30
	maxSynthesisWorks = 8
	encyclopediaScope = "encyclopedia"
	emptyClaimsNotice = "No claims have been extracted for this topic yet."
)

// FrontierItem represents a recent or high-signal work tracked in a topic's Research Map.
type FrontierItem struct {
	WorkID   string `json:"work_id,omitempty"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Site     string `json:"site,omitempty"`
	Year     int    `json:"year,omitempty"`
	CitedBy  int    `json:"cited_by,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Verdict  string `json:"verdict,omitempty"`
	Read     bool   `json:"read"`
	Snippet  string `json:"snippet,omitempty"`
	Subtopic string `json:"subtopic,omitempty"`
}

// ConflictItem records two contradicting claims within a topic.
type ConflictItem struct {
	FactID       string `json:"fact_id"`
	Claim        string `json:"claim"`
	Quote        string `json:"quote,omitempty"`
	URL          string `json:"url"`
	Title        string `json:"title,omitempty"`
	CounterID    string `json:"counter_id,omitempty"`
	Counter      string `json:"counter"`
	CounterQuote string `json:"counter_quote,omitempty"`
	CounterURL   string `json:"counter_url,omitempty"`
	CounterTitle string `json:"counter_title,omitempty"`
	About        string `json:"about,omitempty"`
}

// TopicEntry is the Living Encyclopedia article for a topic/lab.
type TopicEntry struct {
	LabID        string         `json:"lab_id"`
	Title        string         `json:"title"`
	Summary      string         `json:"summary"`
	BodyMarkdown string         `json:"body_markdown"`
	Frontier     []FrontierItem `json:"frontier"`
	Conflicts    []ConflictItem `json:"conflicts"`
	Wikilinks    []string       `json:"wikilinks"`
	Version      int            `json:"version"`
	UpdatedAt    time.Time      `json:"updated_at"`
	UpdatedBy    string         `json:"updated_by"`
}

// FactSnapshot captures one claim from a topic's Fact Ledger.
type FactSnapshot struct {
	ID            string
	Claim         string
	About         string
	Quote         string
	URL           string
	Title         string
	Agree         int
	CrossLanguage bool
	Languages     []string
	Contested     []string
	Stale         bool
	CreatedAt     time.Time
}

// WorkSnapshot captures one discovered work from a topic's Research Map.
type WorkSnapshot struct {
	ID        string
	URL       string
	Kind      string
	Title     string
	Snippet   string
	Site      string
	Year      int
	CitedBy   int
	Verdict   string
	Read      bool
	Subtopic  string
	CreatedAt time.Time
}

// SiblingTopic describes another topic owned by the same user that overlaps with this one.
type SiblingTopic struct {
	LabID          string
	Name           string
	Topic          string
	SharedURLs     []string
	SharedSubjects []string
}

// TopicSnapshot holds all evidence needed to compile an encyclopedia entry,
// compute prompt suggestions, and scan briefings without extra queries.
type TopicSnapshot struct {
	LabID    string
	OwnerID  string
	Name     string
	Topic    string
	Intent   Intent
	PageURLs []string
	// The topic's own sources, whether or not a page came of them.
	SourceURLs []string
	Facts      []FactSnapshot
	Works      []WorkSnapshot
	Siblings   []SiblingTopic
	// The themes nested in it, at any depth: their pages and facts are its own.
	Nested     []string
	Entry      *TopicEntry
	LatestData time.Time
}

type numberedSource struct {
	Num   int
	URL   string
	Title string
}

// CompileDeterministic builds an Obsidian/Zettelkasten-style Living Encyclopedia
// Markdown article directly from the Fact Ledger, Research Map, conflicts, and
// cross-topic overlaps using zero LLM calls.
func CompileDeterministic(snapshot TopicSnapshot) TopicEntry {
	title := topicTitle(snapshot)
	liveFacts := filterLiveFacts(snapshot.Facts)
	frontier := selectFrontier(snapshot.Works, maxFrontierItems)
	conflicts := extractConflicts(liveFacts)
	wikilinks := siblingNames(snapshot.LabID, snapshot.Siblings)
	if wikilinks == nil {
		wikilinks = []string{}
	}

	sources, sourceNum := indexSources(liveFacts, frontier)
	summary := buildDeterministicSummary(title, snapshot.Topic, liveFacts, frontier, conflicts, len(sources))

	var b strings.Builder

	// Group claims by subject, prioritized by independent corroboration & cross-language support.
	groups := groupFactsBySubject(liveFacts)
	if len(groups) > 0 {
		b.WriteString("## Verified Claims & Key Findings\n")
		for _, g := range groups {
			fmt.Fprintf(&b, "\n### %s\n\n", g.subject)
			for _, f := range g.facts {
				num := sourceNum[f.URL]
				anchor := quoteAnchorURL(f.URL, f.Quote)
				badge := claimBadge(f)
				if anchor != "" && num > 0 {
					fmt.Fprintf(&b, "- %s%s [[%d]](<%s>)\n", strings.TrimSpace(f.Claim), badge, num, anchor)
				} else if num > 0 {
					fmt.Fprintf(&b, "- %s%s [%d]\n", strings.TrimSpace(f.Claim), badge, num)
				} else {
					fmt.Fprintf(&b, "- %s%s\n", strings.TrimSpace(f.Claim), badge)
				}
				if quote := truncateText(f.Quote, 180); quote != "" {
					fmt.Fprintf(&b, "  > %q\n", quote)
				}
			}
		}
	} else {
		b.WriteString("## Verified Claims & Key Findings\n\n")
		b.WriteString(emptyClaimsNotice + " Add sources or run a topic agent mission to populate the Fact Ledger.\n")
	}

	appendFrontierSection(&b, frontier)
	appendConflictsSection(&b, conflicts)
	appendWikilinksSection(&b, snapshot.LabID, snapshot.Siblings, wikilinks)
	appendSourcesSection(&b, sources)

	return TopicEntry{
		LabID:        snapshot.LabID,
		Title:        title,
		Summary:      summary,
		BodyMarkdown: strings.TrimSpace(b.String()) + "\n",
		Frontier:     frontier,
		Conflicts:    conflicts,
		Wikilinks:    wikilinks,
		Version:      1,
		UpdatedAt:    time.Now().UTC(),
		UpdatedBy:    updatedByCompiler,
	}
}

// shouldAutoRefreshEntry reports whether a stored deterministic entry is stale
// relative to live snapshot evidence or remains an empty placeholder after
// facts or frontier works have arrived. LLM and agent-authored entries are not
// overwritten automatically.
func shouldAutoRefreshEntry(entry TopicEntry, snap TopicSnapshot) bool {
	updatedBy := strings.TrimSpace(entry.UpdatedBy)
	if updatedBy != "" && updatedBy != "deterministic" {
		return false
	}

	hasLiveFacts := len(filterLiveFacts(snap.Facts)) > 0
	hasFrontier := len(selectFrontier(snap.Works, 1)) > 0
	if !hasLiveFacts && !hasFrontier {
		return false
	}

	if !snap.LatestData.IsZero() && snap.LatestData.After(entry.UpdatedAt) {
		return true
	}

	body := strings.TrimSpace(entry.BodyMarkdown)
	if body == "" {
		return true
	}
	if strings.Contains(body, emptyClaimsNotice) && (hasLiveFacts || (len(entry.Frontier) == 0 && hasFrontier)) {
		return true
	}
	if len(entry.Frontier) == 0 && hasFrontier {
		return true
	}

	return false
}

type synthesisJSON struct {
	Summary      string `json:"summary"`
	BodyMarkdown string `json:"body_markdown"`
}

// polishError is an ErrPolish. Users read its text, so what the provider said,
// and where it is, stays in the cause.
type polishError struct{ cause error }

func (e *polishError) Error() string {
	for _, known := range []error{llm.ErrNoModel, llm.ErrQuota, llm.ErrRateLimit, llm.ErrAuth, context.DeadlineExceeded} {
		if errors.Is(e.cause, known) {
			return ErrPolish.Error() + ": " + known.Error()
		}
	}
	return ErrPolish.Error()
}

func (e *polishError) Unwrap() []error { return []error{ErrPolish, e.cause} }

// SynthesizeEntry asks the chat model in one compact call to polish the Living
// Encyclopedia overview while keeping strict [1]..[N] citations. Without a model
// or evidence to polish it is CompileDeterministic; a model that fails, or returns
// no article, is an error.
func SynthesizeEntry(ctx context.Context, chat llm.Client, snapshot TopicSnapshot, intent Intent) (TopicEntry, error) {
	base := CompileDeterministic(snapshot)
	liveFacts := filterLiveFacts(snapshot.Facts)
	if chat == nil || (len(liveFacts) == 0 && len(base.Frontier) == 0) {
		return base, nil
	}

	sources, sourceNum := indexSources(liveFacts, base.Frontier)
	prompt := buildSynthesisPrompt(base.Title, snapshot.Topic, intent, liveFacts, base.Frontier, base.Conflicts, base.Wikilinks, sources, sourceNum)

	scopedCtx := llm.WithUsageScope(ctx, encyclopediaScope, snapshot.LabID)
	temp := 0.2
	resp, err := chat.Stream(scopedCtx, llm.Request{
		System: "You are an encyclopedia editor. Write a crisp, factual Living Encyclopedia article strictly grounded in the numbered evidence provided. " +
			"Keep inline citations like [1], [2] matching only the provided source numbers. Never invent URLs, claims, or numbers. " +
			"Respond with JSON: {\"summary\": \"1-2 sentence overview\", \"body_markdown\": \"clean Markdown body\"}.",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: prompt},
		},
		MaxTokens:   1400,
		Temperature: &temp,
		JSON:        true,
	}, nil)
	if err != nil {
		return TopicEntry{}, &polishError{err}
	}

	summary, body, ok := parseSynthesisResponse(resp.Text)
	if !ok {
		return TopicEntry{}, &polishError{errors.New("the reply holds no article")}
	}

	if summary == "" {
		summary = base.Summary
	}

	// Preserve deterministic sections (frontier, conflicts, wikilinks, quote-anchored sources)
	// whenever the compact model output did not include them.
	// Strip any redundant leading H1 title, topic blockquote, or duplicate summary paragraph.
	cleanBody := stripLeadingDuplicateIntro(body, base.Title, snapshot.Topic, summary)
	if cleanBody == "" {
		cleanBody = strings.TrimSpace(body)
	}
	var full strings.Builder
	full.WriteString(cleanBody)
	full.WriteString("\n")

	lowerBody := strings.ToLower(cleanBody)
	if len(base.Frontier) > 0 && !strings.Contains(lowerBody, "newest & most relevant") {
		appendFrontierSection(&full, base.Frontier)
	}
	if len(base.Conflicts) > 0 && !strings.Contains(lowerBody, "where sources disagree") {
		appendConflictsSection(&full, base.Conflicts)
	}
	if len(base.Wikilinks) > 0 && !strings.Contains(cleanBody, "[[") {
		appendWikilinksSection(&full, snapshot.LabID, snapshot.Siblings, base.Wikilinks)
	}
	if len(sources) > 0 && !strings.Contains(lowerBody, "## sources") {
		appendSourcesSection(&full, sources)
	}

	modelName := strings.TrimSpace(llm.ModelOf(scopedCtx, chat))
	updatedBy := updatedByPolish
	if modelName != "" {
		updatedBy += ":" + modelName
	}

	out := base
	out.Summary = summary
	out.BodyMarkdown = strings.TrimSpace(full.String()) + "\n"
	out.UpdatedAt = time.Now().UTC()
	out.UpdatedBy = updatedBy
	return out, nil
}

func topicTitle(snap TopicSnapshot) string {
	if s := strings.TrimSpace(snap.Name); s != "" {
		return s
	}
	if s := strings.TrimSpace(snap.Topic); s != "" {
		return s
	}
	return "Untitled Topic"
}

func filterLiveFacts(facts []FactSnapshot) []FactSnapshot {
	out := make([]FactSnapshot, 0, len(facts))
	for _, f := range facts {
		if f.Stale || strings.TrimSpace(f.Claim) == "" {
			continue
		}
		if f.Agree < 1 {
			f.Agree = 1
		}
		out = append(out, f)
	}
	return out
}

type subjectGroup struct {
	subject string
	facts   []FactSnapshot
	score   int
}

func groupFactsBySubject(facts []FactSnapshot) []subjectGroup {
	if len(facts) == 0 {
		return nil
	}

	byKey := make(map[string]*subjectGroup)
	var order []string

	for _, f := range facts {
		subj := strings.TrimSpace(f.About)
		if subj == "" {
			subj = "Key Findings"
		}
		key := strings.ToLower(subj)
		g, ok := byKey[key]
		if !ok {
			g = &subjectGroup{subject: subj}
			byKey[key] = g
			order = append(order, key)
		}
		g.facts = append(g.facts, f)
		g.score += max(f.Agree, 1)
		if f.CrossLanguage {
			g.score += 2
		}
	}

	groups := make([]subjectGroup, 0, len(order))
	for _, k := range order {
		g := byKey[k]
		slices.SortFunc(g.facts, compareFactPriority)
		groups = append(groups, *g)
	}

	slices.SortFunc(groups, func(a, b subjectGroup) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.subject), strings.ToLower(b.subject))
	})

	return groups
}

func compareFactPriority(a, b FactSnapshot) int {
	if a.CrossLanguage != b.CrossLanguage {
		if a.CrossLanguage {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(b.Agree, a.Agree); c != 0 {
		return c
	}
	aContested := len(a.Contested) > 0
	bContested := len(b.Contested) > 0
	if aContested != bContested {
		if !aContested {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(a.Claim, b.Claim); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

func selectFrontier(works []WorkSnapshot, limit int) []FrontierItem {
	items := make([]FrontierItem, 0, len(works))
	for _, w := range works {
		if strings.EqualFold(strings.TrimSpace(w.Verdict), "drop") {
			continue
		}
		title := strings.TrimSpace(w.Title)
		if title == "" {
			title = strings.TrimSpace(w.URL)
		}
		if title == "" {
			continue
		}
		items = append(items, FrontierItem{
			WorkID:   w.ID,
			Title:    title,
			URL:      strings.TrimSpace(w.URL),
			Site:     strings.TrimSpace(w.Site),
			Year:     w.Year,
			CitedBy:  w.CitedBy,
			Kind:     strings.TrimSpace(w.Kind),
			Verdict:  strings.TrimSpace(w.Verdict),
			Read:     w.Read,
			Snippet:  truncateText(w.Snippet, 220),
			Subtopic: strings.TrimSpace(w.Subtopic),
		})
	}

	slices.SortFunc(items, func(a, b FrontierItem) int {
		if c := cmp.Compare(b.Year, a.Year); c != 0 {
			return c
		}
		if c := cmp.Compare(b.CitedBy, a.CitedBy); c != 0 {
			return c
		}
		if a.Read != b.Read {
			if !a.Read {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)); c != 0 {
			return c
		}
		return cmp.Compare(a.URL, b.URL)
	})

	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}

	return items
}

func extractConflicts(liveFacts []FactSnapshot) []ConflictItem {
	byID := make(map[string]FactSnapshot, len(liveFacts))
	for _, f := range liveFacts {
		byID[f.ID] = f
	}

	conflicts := make([]ConflictItem, 0)
	seen := make(map[string]struct{})

	sorted := append([]FactSnapshot(nil), liveFacts...)
	slices.SortFunc(sorted, func(a, b FactSnapshot) int {
		return cmp.Compare(a.ID, b.ID)
	})

	for _, f := range sorted {
		if len(f.Contested) == 0 {
			continue
		}
		contestedIDs := append([]string(nil), f.Contested...)
		slices.Sort(contestedIDs)

		for _, otherID := range contestedIDs {
			pairKey := canonicalPair(f.ID, otherID)
			if _, ok := seen[pairKey]; ok {
				continue
			}
			seen[pairKey] = struct{}{}

			item := ConflictItem{
				FactID:    f.ID,
				Claim:     strings.TrimSpace(f.Claim),
				Quote:     strings.TrimSpace(f.Quote),
				URL:       strings.TrimSpace(f.URL),
				Title:     strings.TrimSpace(f.Title),
				CounterID: otherID,
				About:     strings.TrimSpace(f.About),
			}
			if other, ok := byID[otherID]; ok {
				item.Counter = strings.TrimSpace(other.Claim)
				item.CounterQuote = strings.TrimSpace(other.Quote)
				item.CounterURL = strings.TrimSpace(other.URL)
				item.CounterTitle = strings.TrimSpace(other.Title)
			} else {
				item.Counter = "Contested by another source in the ledger"
			}
			conflicts = append(conflicts, item)
		}
	}

	return conflicts
}

func indexSources(facts []FactSnapshot, frontier []FrontierItem) ([]numberedSource, map[string]int) {
	sourceNum := make(map[string]int)
	sources := make([]numberedSource, 0)

	add := func(rawURL, title string) {
		u := strings.TrimSpace(rawURL)
		if u == "" {
			return
		}
		if _, ok := sourceNum[u]; ok {
			return
		}
		num := len(sources) + 1
		sourceNum[u] = num
		sources = append(sources, numberedSource{
			Num:   num,
			URL:   u,
			Title: strings.TrimSpace(title),
		})
	}

	for _, f := range facts {
		add(f.URL, f.Title)
	}
	for _, w := range frontier {
		add(w.URL, w.Title)
	}

	return sources, sourceNum
}

func quoteAnchorURL(rawURL, quote string) string {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return ""
	}
	if frag := artifacts.TextFragment(u, quote); frag != "" {
		return frag
	}
	return u
}

func claimBadge(f FactSnapshot) string {
	var tags []string
	if f.Agree >= 2 {
		tags = append(tags, fmt.Sprintf("%d independent texts", f.Agree))
	} else {
		tags = append(tags, "single source")
	}
	if f.CrossLanguage {
		tags = append(tags, "cross-language")
	}
	if len(f.Contested) > 0 {
		tags = append(tags, "contested")
	}
	if len(tags) == 0 {
		return ""
	}
	return " *(" + strings.Join(tags, ", ") + ")*"
}

func buildDeterministicSummary(title, topic string, facts []FactSnapshot, frontier []FrontierItem, conflicts []ConflictItem, sourceCount int) string {
	corroborated := 0
	crossLang := 0
	for _, f := range facts {
		if f.Agree >= 2 {
			corroborated++
		}
		if f.CrossLanguage {
			crossLang++
		}
	}

	if len(facts) == 0 && len(frontier) == 0 {
		if t := strings.TrimSpace(topic); t != "" {
			return fmt.Sprintf("%s tracks %s. No verified claims or frontier works have been collected yet.", title, t)
		}
		return fmt.Sprintf("%s has no verified claims or frontier works collected yet.", title)
	}

	var parts []string
	parts = append(parts, fmt.Sprintf("%s synthesizes %d %s across %d %s", title, len(facts), plural(len(facts), "claim", "claims"), sourceCount, plural(sourceCount, "source", "sources")))
	if corroborated > 0 {
		if crossLang > 0 {
			parts = append(parts, fmt.Sprintf("(%d corroborated, %d cross-language)", corroborated, crossLang))
		} else {
			parts = append(parts, fmt.Sprintf("(%d corroborated)", corroborated))
		}
	}
	if len(conflicts) > 0 {
		parts = append(parts, fmt.Sprintf("with %d active %s", len(conflicts), plural(len(conflicts), "conflict", "conflicts")))
	}
	if len(frontier) > 0 {
		unread := 0
		for _, w := range frontier {
			if !w.Read {
				unread++
			}
		}
		parts = append(parts, fmt.Sprintf("and %d frontier %s (%d unread)", len(frontier), plural(len(frontier), "work", "works"), unread))
	}

	return strings.Join(parts, " ") + "."
}

func appendFrontierSection(b *strings.Builder, frontier []FrontierItem) {
	if len(frontier) == 0 {
		return
	}
	b.WriteString("\n## Newest & Most Relevant\n\n")
	for _, w := range frontier {
		status := "unread"
		if w.Read {
			status = "read"
		}
		var meta []string
		if w.Year > 0 {
			meta = append(meta, fmt.Sprintf("%d", w.Year))
		}
		if w.Site != "" {
			meta = append(meta, w.Site)
		}
		if w.CitedBy > 0 {
			meta = append(meta, fmt.Sprintf("%d citations", w.CitedBy))
		}
		meta = append(meta, status)

		if w.URL != "" {
			fmt.Fprintf(b, "- [%s](<%s>) — %s\n", escapeLinkLabel(w.Title), w.URL, strings.Join(meta, " · "))
		} else {
			fmt.Fprintf(b, "- %s — %s\n", w.Title, strings.Join(meta, " · "))
		}
	}
}

func appendConflictsSection(b *strings.Builder, conflicts []ConflictItem) {
	if len(conflicts) == 0 {
		return
	}
	b.WriteString("\n## Where Sources Disagree\n\n")
	for _, c := range conflicts {
		linkA := quoteAnchorURL(c.URL, c.Quote)
		linkB := quoteAnchorURL(c.CounterURL, c.CounterQuote)

		fmt.Fprintf(b, "- **Claim:** %s", c.Claim)
		if linkA != "" {
			fmt.Fprintf(b, " ([source](<%s>))", linkA)
		}
		fmt.Fprintf(b, "\n  **Counter:** %s", c.Counter)
		if linkB != "" {
			fmt.Fprintf(b, " ([source](<%s>))", linkB)
		}
		b.WriteString("\n")
	}
}

func appendWikilinksSection(b *strings.Builder, selfLabID string, siblings []SiblingTopic, wikilinks []string) {
	if len(wikilinks) == 0 {
		return
	}
	reasons := make(map[string]string, len(siblings))
	for _, s := range siblings {
		if s.LabID == selfLabID {
			continue
		}
		name := strings.TrimSpace(s.Name)
		if name == "" {
			continue
		}
		var parts []string
		if n := len(s.SharedURLs); n > 0 {
			parts = append(parts, fmt.Sprintf("%d shared %s", n, plural(n, "source", "sources")))
		}
		if n := len(s.SharedSubjects); n > 0 {
			parts = append(parts, fmt.Sprintf("%d shared %s", n, plural(n, "subject", "subjects")))
		}
		if len(parts) > 0 {
			reasons[name] = strings.Join(parts, ", ")
		}
	}

	b.WriteString("\n## Related Topics\n\n")
	for _, name := range wikilinks {
		if reason := reasons[name]; reason != "" {
			fmt.Fprintf(b, "- [[%s]] — %s\n", name, reason)
		} else {
			fmt.Fprintf(b, "- [[%s]]\n", name)
		}
	}
}

func appendSourcesSection(b *strings.Builder, sources []numberedSource) {
	if len(sources) == 0 {
		return
	}
	b.WriteString("\n## Sources\n\n")
	for _, s := range sources {
		label := s.Title
		if label == "" {
			label = s.URL
		}
		fmt.Fprintf(b, "%d. [%s](<%s>)\n", s.Num, escapeLinkLabel(label), s.URL)
	}
}

func buildSynthesisPrompt(title, topic string, intent Intent, facts []FactSnapshot, frontier []FrontierItem, conflicts []ConflictItem, wikilinks []string, sources []numberedSource, sourceNum map[string]int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Topic: %s\n", title)
	if t := strings.TrimSpace(topic); t != "" {
		fmt.Fprintf(&b, "Description: %s\n", t)
	}
	fmt.Fprintf(&b, "Steering Directive: %s\n\n", PromptDirective(intent))

	sortedFacts := append([]FactSnapshot(nil), facts...)
	slices.SortFunc(sortedFacts, compareFactPriority)
	if len(sortedFacts) > maxSynthesisFacts {
		sortedFacts = sortedFacts[:maxSynthesisFacts]
	}

	if len(sortedFacts) > 0 {
		b.WriteString("Evidence Claims:\n")
		for _, f := range sortedFacts {
			num := sourceNum[f.URL]
			fmt.Fprintf(&b, "- [%d] (%s, agree=%d", num, cmp.Or(strings.TrimSpace(f.About), "general"), f.Agree)
			if f.CrossLanguage {
				b.WriteString(", cross-language")
			}
			if len(f.Contested) > 0 {
				b.WriteString(", contested")
			}
			fmt.Fprintf(&b, ") %s", strings.TrimSpace(f.Claim))
			if q := truncateText(f.Quote, 120); q != "" {
				fmt.Fprintf(&b, " | Quote: %q", q)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	if len(conflicts) > 0 {
		b.WriteString("Active Conflicts:\n")
		for i, c := range conflicts {
			if i >= 6 {
				break
			}
			fmt.Fprintf(&b, "- %s VS %s\n", c.Claim, c.Counter)
		}
		b.WriteString("\n")
	}

	if len(frontier) > 0 {
		b.WriteString("Newest Frontier Works:\n")
		for i, w := range frontier {
			if i >= maxSynthesisWorks {
				break
			}
			num := sourceNum[w.URL]
			fmt.Fprintf(&b, "- [%d] %s (%d, cited_by=%d, read=%v)\n", num, w.Title, w.Year, w.CitedBy, w.Read)
		}
		b.WriteString("\n")
	}

	if len(wikilinks) > 0 {
		b.WriteString("Related Topics (use [[Topic Name]]): ")
		for i, w := range wikilinks {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "[[%s]]", w)
		}
		b.WriteString("\n\n")
	}

	b.WriteString("Sources:\n")
	for _, s := range sources {
		fmt.Fprintf(&b, "[%d] %s (%s)\n", s.Num, cmp.Or(s.Title, s.URL), s.URL)
	}

	return b.String()
}

func parseSynthesisResponse(raw string) (summary, body string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", false
	}

	candidate := stripCodeFence(trimmed)
	var parsed synthesisJSON
	if err := json.Unmarshal([]byte(candidate), &parsed); err == nil {
		body = strings.TrimSpace(parsed.BodyMarkdown)
		summary = strings.TrimSpace(parsed.Summary)
		if body != "" {
			return summary, body, true
		}
	}

	// Some small models emit a JSON block wrapped in prose; try extracting it.
	if start := strings.Index(candidate, "{"); start >= 0 {
		if end := strings.LastIndex(candidate, "}"); end > start {
			if err := json.Unmarshal([]byte(candidate[start:end+1]), &parsed); err == nil {
				body = strings.TrimSpace(parsed.BodyMarkdown)
				summary = strings.TrimSpace(parsed.Summary)
				if body != "" {
					return summary, body, true
				}
			}
		}
	}

	// Plain Markdown fallback if the model ignored JSON mode but returned valid prose.
	if !strings.HasPrefix(candidate, "{") && len(candidate) >= 20 {
		return firstParagraph(candidate), candidate, true
	}

	return "", "", false
}

func stripCodeFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		s = s[nl+1:]
	}
	if end := strings.LastIndex(s, "```"); end >= 0 {
		s = s[:end]
	}
	return strings.TrimSpace(s)
}

func firstParagraph(md string) string {
	for _, block := range strings.Split(md, "\n\n") {
		line := strings.TrimSpace(block)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return truncateText(line, 240)
	}
	return ""
}

func normalizeIntroText(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		l = strings.TrimSpace(l)
		l = strings.TrimPrefix(l, ">")
		lines[i] = strings.TrimSpace(l)
	}
	return strings.ToLower(strings.Join(strings.Fields(strings.Join(lines, " ")), " "))
}

func stripLeadingDuplicateIntro(body, title, topicDesc, summary string) string {
	raw := strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if raw == "" {
		return ""
	}
	normTitle := normalizeIntroText(title)
	normDesc := normalizeIntroText(topicDesc)
	normSum := normalizeIntroText(summary)

	blocks := strings.Split(raw, "\n\n")
	for len(blocks) > 0 {
		head := strings.TrimSpace(blocks[0])
		if head == "" {
			blocks = blocks[1:]
			continue
		}
		// Strip leading single-line H1 heading (e.g. "# Topic Title").
		if strings.HasPrefix(head, "# ") && !strings.Contains(head, "\n") {
			blocks = blocks[1:]
			continue
		}
		// Stop at any H2+ section heading or list/code block.
		if strings.HasPrefix(head, "#") || strings.HasPrefix(head, "- ") || strings.HasPrefix(head, "* ") || strings.HasPrefix(head, "```") {
			break
		}
		normHead := normalizeIntroText(head)
		if (normDesc != "" && normHead == normDesc) ||
			(normSum != "" && normHead == normSum) ||
			(normTitle != "" && normHead == normTitle) {
			blocks = blocks[1:]
			continue
		}
		break
	}
	return strings.TrimSpace(strings.Join(blocks, "\n\n"))
}

func canonicalPair(a, b string) string {
	if a < b {
		return a + "|" + b
	}
	return b + "|" + a
}

func escapeLinkLabel(s string) string {
	s = strings.ReplaceAll(s, "[", `\[`)
	s = strings.ReplaceAll(s, "]", `\]`)
	return s
}
