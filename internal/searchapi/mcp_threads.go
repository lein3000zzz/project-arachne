package searchapi

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/brain"
	"web-crawler/internal/threads"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---- list_threads ----

type listThreadsInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"maximum research threads to return (1-200, default 50)"`
}

type threadSummaryView struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Tags        []string `json:"tags"`
	IncludeTags []string `json:"include_tags"`
	ExcludeTags []string `json:"exclude_tags"`
	MatchMode   string   `json:"match_mode"`
	// The topics its answers are drawn from.
	IncludeTopicIDs []string  `json:"include_topic_ids"`
	TopicID         string    `json:"topic_id,omitempty"`
	TurnCount       int       `json:"turn_count"`
	SourceCount     int       `json:"source_count"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type listThreadsOutput struct {
	Threads []threadSummaryView `json:"threads"`
}

func (t *mcpTools) listThreads(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in listThreadsInput) (listThreadsOutput, error) {
	if t.threads == nil || t.threads.service == nil {
		return listThreadsOutput{}, errors.New("research threads are not available")
	}

	if in.Limit < 0 || in.Limit > maxThreadsListLimit {
		return listThreadsOutput{}, fmt.Errorf("limit must be an integer in [1, %d]", maxThreadsListLimit)
	}

	runCtx, cancel := context.WithTimeout(ctx, t.threads.reqTimeout())
	defer cancel()

	list, err := t.threads.service.List(runCtx, user.ID, in.Limit)
	if err != nil {
		return listThreadsOutput{}, t.threadsFailed("list", err)
	}

	out := listThreadsOutput{Threads: make([]threadSummaryView, len(list))}
	for i, th := range list {
		out.Threads[i] = threadSummaryOf(th)
	}

	return out, nil
}

func threadSummaryOf(th threads.Thread) threadSummaryView {
	inc := nonEmptySlice(th.IncludeTags)
	exc := nonEmptySlice(th.ExcludeTags)

	var topicID string
	if th.TopicID != nil && *th.TopicID != uuid.Nil {
		topicID = th.TopicID.String()
	}

	return threadSummaryView{
		ID:              th.ID.String(),
		Title:           th.Title,
		Tags:            formatHashTags(inc, exc),
		IncludeTags:     inc,
		ExcludeTags:     exc,
		MatchMode:       brain.NormalizeMatch(th.MatchMode),
		IncludeTopicIDs: uuidStrings(th.IncludeTopicIDs),
		TopicID:         topicID,
		TurnCount:       th.TurnCount,
		SourceCount:     th.SourceCount,
		UpdatedAt:       th.UpdatedAt,
	}
}

// ---- read_thread ----

type readThreadInput struct {
	Thread string `json:"thread" jsonschema:"the research thread UUID, from list_threads or thread_ask"`
}

func (t *mcpTools) readThread(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in readThreadInput) (string, error) {
	if t.threads == nil || t.threads.service == nil {
		return "", errors.New("research threads are not available")
	}

	threadID, ok := parseThreadUUID(strings.TrimSpace(in.Thread))
	if !ok {
		return "", threads.ErrNotFound
	}

	runCtx, cancel := context.WithTimeout(ctx, t.threads.reqTimeout())
	defer cancel()

	th, err := t.threads.service.Get(runCtx, user.ID, threadID)
	if err != nil {
		return "", t.threadsFailed("get", err)
	}

	return readThreadText(th), nil
}

// ---- thread_ask ----

type threadAskInput struct {
	Question    string   `json:"question" jsonschema:"the question or follow-up to ask inside the research thread (supports inline #tag and -#tag overrides)"`
	Thread      string   `json:"thread,omitempty" jsonschema:"optional existing research thread UUID from list_threads or thread_ask; omit to create a new thread"`
	Title       string   `json:"title,omitempty" jsonschema:"optional title when creating a new thread (auto-derived from the first question if omitted)"`
	IncludeTags []string `json:"include_tags,omitempty" jsonschema:"optional user tags to include in scope (exclude always overrides include on overlap)"`
	ExcludeTags []string `json:"exclude_tags,omitempty" jsonschema:"optional user tags to exclude from scope"`
	Match       string   `json:"match,omitempty" jsonschema:"how multiple included tags combine: any (union, default) or all (intersection)"`
	SearchOnly  bool     `json:"search_only,omitempty" jsonschema:"when true, run hybrid KB retrieval only without generating an LLM answer"`
}

func (t *mcpTools) threadAsk(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in threadAskInput) (string, error) {
	if t.threads == nil || t.threads.service == nil {
		return "", errors.New("research threads are not available")
	}

	question := strings.TrimSpace(in.Question)
	if question == "" {
		return "", errors.New("question is required")
	}

	match := strings.TrimSpace(in.Match)
	if err := brain.ValidateMatch(match); err != nil {
		return "", err
	}

	runCtx, cancel := context.WithTimeout(ctx, t.threads.ansTimeout())
	defer cancel()

	var (
		threadID   uuid.UUID
		createdNew bool
	)

	rawThread := strings.TrimSpace(in.Thread)
	if rawThread == "" {
		created, err := t.threads.service.Create(runCtx, user.ID, threads.CreateRequest{
			Title:       strings.TrimSpace(in.Title),
			IncludeTags: in.IncludeTags,
			ExcludeTags: in.ExcludeTags,
			MatchMode:   match,
		})
		if err != nil {
			return "", t.threadsFailed("create", err)
		}
		threadID = created.ID
		createdNew = true
	} else {
		id, ok := parseThreadUUID(rawThread)
		if !ok {
			return "", threads.ErrNotFound
		}
		threadID = id

		if in.IncludeTags != nil || in.ExcludeTags != nil || match != "" {
			existing, err := t.threads.service.Get(runCtx, user.ID, threadID)
			if err != nil {
				return "", t.threadsFailed("get", err)
			}

			inc := existing.IncludeTags
			if in.IncludeTags != nil {
				inc = in.IncludeTags
			}
			exc := existing.ExcludeTags
			if in.ExcludeTags != nil {
				exc = in.ExcludeTags
			}
			mode := existing.MatchMode
			if match != "" {
				mode = match
			}

			if _, err := t.threads.service.UpdateScope(runCtx, user.ID, threadID, threads.ScopeUpdate{IncludeTags: inc, ExcludeTags: exc, MatchMode: mode}); err != nil {
				return "", t.threadsFailed("update_scope", err)
			}
		}
	}

	// Preserve auth user on ctx so per-user endpoints resolve cleanly during turn hold and contextualization.
	defer t.threads.hold(ctx)()

	turn, err := t.threads.service.Ask(runCtx, user.ID, threadID, threads.AskRequest{
		Question:   question,
		SearchOnly: in.SearchOnly,
	})
	if err != nil {
		return "", t.threadsFailed("ask", err)
	}

	return threadAskText(threadID, createdNew, turn), nil
}

// ---- formatting helpers ----

func readThreadText(th threads.Thread) string {
	var b strings.Builder

	title := oneLine(th.Title)
	if title == "" {
		title = "Untitled Research Thread"
	}
	fmt.Fprintf(&b, "# Research Thread: %s\n\n", title)

	meta := []string{
		"id=" + th.ID.String(),
		"scope=" + formatThreadScope(uuidStrings(th.IncludeTopicIDs), th.IncludeTags, th.ExcludeTags, th.MatchMode),
		count(th.TurnCount, "turn"),
		count(th.SourceCount, "source"),
	}
	if th.TopicID != nil && *th.TopicID != uuid.Nil {
		meta = append(meta, "promoted_topic="+th.TopicID.String())
	}
	if !th.UpdatedAt.IsZero() {
		meta = append(meta, "updated_at="+th.UpdatedAt.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(&b, "_%s_\n", strings.Join(meta, " | "))

	b.WriteString("\n## Turns\n")
	if len(th.Turns) == 0 {
		b.WriteString("No turns yet.\n")
	} else {
		for _, turn := range th.Turns {
			writeThreadTurn(&b, turn, true)
		}
	}

	writeEvidenceRail(&b, th.Evidence)

	return b.String()
}

func threadAskText(threadID uuid.UUID, createdNew bool, turn threads.Turn) string {
	var b strings.Builder

	header := fmt.Sprintf("# Thread %s — Turn %d [%s / %s]", threadID.String(), turn.Seq, turn.Kind, turn.RoutedMode)
	if createdNew {
		header += " (new thread)"
	}
	b.WriteString(header + "\n\n")

	if scope := oneLine(turn.ScopeSummary); scope != "" {
		fmt.Fprintf(&b, "_Scope: %s_\n\n", scope)
	}

	if turn.ResolvedQuery != "" && oneLine(turn.ResolvedQuery) != oneLine(turn.Question) {
		fmt.Fprintf(&b, "_Resolved query: %s_\n\n", oneLine(turn.ResolvedQuery))
	}

	if ans := strings.TrimSpace(turn.AnswerText); ans != "" {
		b.WriteString(ans + "\n\n")
	}

	writeTurnGapNotice(&b, threadID, turn)
	writeTurnDetails(&b, turn)

	fmt.Fprintf(&b, "\nThread id: %s (pass `thread` to `thread_ask` for contextualized follow-ups, or `read_thread` for the Live Evidence Rail).\n", threadID.String())

	return b.String()
}

func writeThreadTurn(b *strings.Builder, turn threads.Turn, heading bool) {
	if heading {
		fmt.Fprintf(b, "\n### Turn %d [%s / %s]\n", turn.Seq, turn.Kind, turn.RoutedMode)
	}
	if turn.ID != uuid.Nil {
		meta := []string{"turn_id=" + turn.ID.String()}
		if turn.Model != "" {
			meta = append(meta, "model="+oneLine(turn.Model))
		}
		if turn.DurationMs > 0 {
			meta = append(meta, fmt.Sprintf("%dms", turn.DurationMs))
		}
		fmt.Fprintf(b, "_%s_\n\n", strings.Join(meta, " | "))
	}

	fmt.Fprintf(b, "**Question:** %s\n", oneLine(turn.Question))
	if turn.ResolvedQuery != "" && oneLine(turn.ResolvedQuery) != oneLine(turn.Question) {
		fmt.Fprintf(b, "**Resolved query:** %s\n", oneLine(turn.ResolvedQuery))
	}
	if scope := oneLine(turn.ScopeSummary); scope != "" {
		fmt.Fprintf(b, "**Scope:** %s\n", scope)
	}
	b.WriteString("\n")

	if ans := strings.TrimSpace(turn.AnswerText); ans != "" {
		b.WriteString(ans + "\n\n")
	}

	writeTurnGapNotice(b, turn.ThreadID, turn)
	writeTurnDetails(b, turn)
}

func writeTurnGapNotice(b *strings.Builder, threadID uuid.UUID, turn threads.Turn) {
	if turn.NeedsWebLookup {
		var flags []string
		if turn.Weak {
			flags = append(flags, "weak")
		}
		if turn.Abstained {
			flags = append(flags, "abstained")
		}
		flags = append(flags, "needs_web_lookup=true")

		fmt.Fprintf(b, "> **Gap (%s):** Indexed evidence in this scope was insufficient. Arachne did not automatically fetch from the web — run an explicit web fetch on thread `%s` or broaden the tag scope.\n",
			strings.Join(flags, ", "), threadID.String())

		if len(turn.SuggestedTags) > 0 {
			fmt.Fprintf(b, "> **Suggested tags:** %s\n", strings.Join(prefixTags(turn.SuggestedTags, "#"), ", "))
		}
		b.WriteString("\n")
		return
	}

	if turn.Weak || turn.Abstained {
		var flags []string
		if turn.Weak {
			flags = append(flags, "weak")
		}
		if turn.Abstained {
			flags = append(flags, "abstained")
		}
		fmt.Fprintf(b, "> **Note (%s):** Retrieved sources may not fully answer the question.\n\n", strings.Join(flags, ", "))
	}
}

func writeTurnDetails(b *strings.Builder, turn threads.Turn) {
	if len(turn.Hops) > 0 {
		b.WriteString("Sub-hops:\n")
		for _, hop := range turn.Hops {
			fmt.Fprintf(b, "- Hop %d [%s]: %s\n", hop.Index, hop.Status, oneLine(hop.Question))
		}
		b.WriteString("\n")
	}

	if len(turn.Sources) > 0 {
		b.WriteString("Sources:\n")
		for _, s := range turn.Sources {
			title := fallbackTitle(s.Title, s.URL)
			if turn.Kind == threads.KindSearch && strings.TrimSpace(s.Snippet) != "" {
				fmt.Fprintf(b, "[%d] %s <%s> — %s\n", s.N, title, s.URL, oneLine(s.Snippet))
			} else {
				fmt.Fprintf(b, "[%d] %s <%s>\n", s.N, title, s.URL)
			}
		}
		b.WriteString("\n")
	}

	if turn.Verification != nil && len(turn.Verification.Claims) > 0 {
		b.WriteString(claimSummary(turn.Verification.Claims))
	}

	conflicts := turn.Conflicts
	if len(conflicts) == 0 && turn.Verification != nil && len(turn.Verification.Conflicts) > 0 {
		conflicts = turn.Verification.Conflicts
	}
	if len(conflicts) > 0 {
		b.WriteString(conflictSummary(conflicts))
	}

	if len(turn.Counter) > 0 {
		b.WriteString("Counter-evidence:\n")
		for _, c := range turn.Counter {
			title := fallbackTitle(c.Title, c.URL)
			note := oneLine(c.Reason)
			if note == "" {
				note = oneLine(c.Snippet)
			}
			if note != "" {
				fmt.Fprintf(b, "- [%s] %s — %s\n", c.Stance, mdLink(title, c.URL), note)
			} else {
				fmt.Fprintf(b, "- [%s] %s\n", c.Stance, mdLink(title, c.URL))
			}
		}
		b.WriteString("\n")
	}
}

func writeEvidenceRail(b *strings.Builder, rail threads.EvidenceRail) {
	b.WriteString("\n## Live Evidence Rail\n")
	if rail.TotalVerified > 0 {
		fmt.Fprintf(b, "Verified claims: %d (%d supported, %d unsupported)\n",
			rail.TotalVerified, rail.TotalSupported, rail.TotalUnsupported)
	}

	fmt.Fprintf(b, "\n### Sources (%d)\n", len(rail.Sources))
	if len(rail.Sources) == 0 {
		b.WriteString("None.\n")
	} else {
		for i, src := range rail.Sources {
			title := fallbackTitle(src.Title, src.URL)
			var meta []string
			if src.Domain != "" {
				meta = append(meta, src.Domain)
			}
			if src.PublishedAt != nil && !src.PublishedAt.IsZero() {
				meta = append(meta, src.PublishedAt.UTC().Format("2006-01-02"))
			}
			if len(src.CitedInTurns) > 0 {
				meta = append(meta, "turns "+formatTurnNums(src.CitedInTurns))
			}
			if src.VerifiedCount > 0 {
				meta = append(meta, fmt.Sprintf("%d verified", src.VerifiedCount))
			}
			line := fmt.Sprintf("%d. %s", i+1, mdLink(title, src.URL))
			if len(meta) > 0 {
				line += " (" + strings.Join(meta, "; ") + ")"
			}
			b.WriteString(line + "\n")
		}
	}

	fmt.Fprintf(b, "\n### Conflicts (%d)\n", len(rail.Conflicts))
	if len(rail.Conflicts) == 0 {
		b.WriteString("None.\n")
	} else {
		for i, c := range rail.Conflicts {
			fmt.Fprintf(b, "%d. Turn %d — %s: [%d] %q vs [%d] %q\n",
				i+1, c.TurnSeq, oneLine(c.About), c.A, oneLine(c.QuoteA), c.B, oneLine(c.QuoteB))
		}
	}

	fmt.Fprintf(b, "\n### Counter-Evidence (%d)\n", len(rail.Counters))
	if len(rail.Counters) == 0 {
		b.WriteString("None.\n")
	} else {
		for i, c := range rail.Counters {
			title := fallbackTitle(c.Title, c.URL)
			note := oneLine(c.Reason)
			if note == "" {
				note = oneLine(c.Snippet)
			}
			if note != "" {
				fmt.Fprintf(b, "%d. Turn %d [%s] %s — %s\n", i+1, c.TurnSeq, c.Stance, mdLink(title, c.URL), note)
			} else {
				fmt.Fprintf(b, "%d. Turn %d [%s] %s\n", i+1, c.TurnSeq, c.Stance, mdLink(title, c.URL))
			}
		}
	}
}

func formatHashTags(include, exclude []string) []string {
	out := make([]string, 0, len(include)+len(exclude))
	for _, tag := range include {
		if clean := brain.NormalizeTag(tag); clean != "" {
			out = append(out, "#"+clean)
		}
	}
	for _, tag := range exclude {
		if clean := brain.NormalizeTag(tag); clean != "" {
			out = append(out, "-#"+clean)
		}
	}
	return out
}

func formatThreadScope(topicIDs, include, exclude []string, match string) string {
	parts := append(prefixTags(topicIDs, "topic:"), formatHashTags(include, exclude)...)
	if len(parts) == 0 {
		return "all sources"
	}
	return fmt.Sprintf("%s (match=%s)", strings.Join(parts, " "), brain.NormalizeMatch(match))
}

func uuidStrings(ids []uuid.UUID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

func prefixTags(tags []string, prefix string) []string {
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		clean := strings.TrimSpace(tag)
		if clean == "" {
			continue
		}
		if !strings.HasPrefix(clean, prefix) {
			clean = prefix + clean
		}
		out = append(out, clean)
	}
	return out
}

func formatTurnNums(nums []int) string {
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

func nonEmptySlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (t *mcpTools) threadsFailed(op string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	_, msg := t.threads.mapError(op, err)
	return errors.New(msg)
}
