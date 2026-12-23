package topicagent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/labs"
	"web-crawler/internal/weblookup"
)

// Sources a counter-evidence briefing offers to add at once.
const maxCounterSources = 5

// CounterTrigger searches the web for what argues against a claim.
type CounterTrigger interface {
	FindCounter(ctx context.Context, userID string, req weblookup.CounterRequest) (weblookup.CounterResult, error)
}

// counterRequest puts the claim in its topic, and leaves out the page it is from.
func counterRequest(claim string, snap TopicSnapshot) weblookup.CounterRequest {
	req := weblookup.CounterRequest{Claim: claim, Context: topicTitle(snap)}
	if topic := strings.TrimSpace(snap.Topic); topic != "" && !strings.EqualFold(topic, req.Context) {
		req.Context += ": " + topic
	}
	for _, f := range filterLiveFacts(snap.Facts) {
		if f.Claim == claim {
			req.ExcludeURL = f.URL
			break
		}
	}
	return req
}

// cleanFindings drops the NULs a page or a model may slip in: the database takes
// none, and would refuse the findings with them.
func cleanFindings(findings []weblookup.CounterFinding) []weblookup.CounterFinding {
	out := slices.Clone(findings)
	for i := range out {
		for _, text := range []*string{&out[i].URL, &out[i].Title, &out[i].Snippet, &out[i].Engine, &out[i].Query, &out[i].Reason} {
			*text = strings.ReplaceAll(*text, "\x00", "")
		}
	}
	return out
}

func stanceCounts(findings []weblookup.CounterFinding) string {
	counts := map[weblookup.Stance]int{}
	for _, f := range findings {
		counts[f.Stance]++
	}

	var parts []string
	for _, s := range []struct {
		stance weblookup.Stance
		name   string
	}{
		{weblookup.StanceChallenges, "challenging"},
		{weblookup.StanceNuances, "qualifying"},
		{weblookup.StanceSupports, "supporting"},
		{weblookup.StanceUnclear, "unclear"},
	} {
		if n := counts[s.stance]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, s.name))
		}
	}
	return strings.Join(parts, ", ")
}

func counterSummary(claim string, findings []weblookup.CounterFinding) string {
	claim = truncateText(claim, 160)
	if len(findings) == 0 {
		return fmt.Sprintf("Tested “%s”: the web search found nothing on it", claim)
	}
	return fmt.Sprintf("Tested “%s”: %d %s (%s)", claim, len(findings), plural(len(findings), "result", "results"), stanceCounts(findings))
}

// counterSources is what may argue against the claim and the topic does not
// hold yet. Results no model has judged are offered too.
func counterSources(findings []weblookup.CounterFinding, held []string) []labs.SourceRequest {
	var out []labs.SourceRequest
	for _, f := range findings {
		unjudged := f.Stance == weblookup.StanceUnclear && f.Reason == ""
		if f.Stance != weblookup.StanceChallenges && f.Stance != weblookup.StanceNuances && !unjudged {
			continue
		}
		if slices.Contains(held, f.URL) {
			continue
		}
		out = append(out, labs.SourceRequest{URL: f.URL, Scope: labs.ScopePage})
		if len(out) == maxCounterSources {
			break
		}
	}
	return out
}

// counterBriefing keeps what a mission found. Each mission has its own: a claim
// tested again later may meet other evidence.
func counterBriefing(m Mission, snap TopicSnapshot, claim string, findings []weblookup.CounterFinding) Briefing {
	sources := counterSources(findings, slices.Concat(snap.PageURLs, snap.SourceURLs))

	severity := SeverityInfo
	if slices.ContainsFunc(findings, func(f weblookup.CounterFinding) bool { return f.Stance == weblookup.StanceChallenges }) {
		severity = SeverityMedium
	}

	var body strings.Builder
	body.WriteString(counterSummary(claim, findings) + ".")
	for _, f := range findings {
		title := truncateText(f.Title, 120)
		if title == "" {
			title = f.URL
		}
		fmt.Fprintf(&body, "\n- [%s] %s (%s)", f.Stance, title, f.URL)
		if why := truncateText(f.Reason, 200); why != "" {
			body.WriteString(": " + why)
		} else if why := truncateText(f.Snippet, 200); why != "" {
			body.WriteString(": " + why)
		}
	}

	action := &BriefingAction{Kind: BriefingActionReview, Claim: claim, Findings: findings}
	prompt := fmt.Sprintf("Research whether %q holds in %s.", truncateText(claim, 200), topicTitle(snap))
	if len(sources) > 0 {
		action.Kind, action.Sources = BriefingActionAddSources, sources
		prompt += " Start from:"
		for _, src := range sources {
			if len(prompt)+len(src.URL) < maxInstructionRunes {
				prompt += " " + src.URL
			}
		}
	}

	return Briefing{
		ID:           newUUID(),
		OwnerID:      m.OwnerID,
		LabID:        m.LabID,
		Kind:         BriefingCounterEvidence,
		Severity:     severity,
		Title:        fmt.Sprintf("Counter-evidence on “%s” (%s)", truncateText(claim, 100), stanceCounts(findings)),
		Body:         body.String(),
		ActionPrompt: prompt,
		Action:       action,
		Status:       BriefingUnread,
		DedupeKey:    fmt.Sprintf("%s:%s:%s", BriefingCounterEvidence, m.LabID, m.ID),
		CreatedAt:    time.Now().UTC(),
	}
}
