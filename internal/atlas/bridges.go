package atlas

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// TopicBacklink represents a cross-topic Zettelkasten link derived from hard
// shared-URL/claim/citation bridges and 0-LLM semantic bridges.
type TopicBacklink struct {
	TopicID         string   `json:"topic_id"`
	TopicName       string   `json:"topic_name"`
	Reason          string   `json:"reason"`
	SharedTags      []string `json:"shared_tags,omitempty"`
	SharedSubjects  []string `json:"shared_subjects,omitempty"`
	SharedSources   int      `json:"shared_sources,omitempty"`
	SharedDomains   []string `json:"shared_domains,omitempty"`
	SharedCitations int      `json:"shared_citations,omitempty"`
	SharedClaims    int      `json:"shared_claims,omitempty"`
	Score           float64  `json:"score"`
}

type semanticClaim struct {
	id       string
	subject  string
	topicIDs []string
}

type semanticCite struct {
	from string
	to   string
}

func computeSemanticBridges(
	activeTopicOrder []TopicRecord,
	activeTopics map[string]TopicRecord,
	survivingSourceOrder []string,
	survivingSources map[string]*SourceRecord,
	mergedSources map[string]*SourceRecord,
	validCites []semanticCite,
	claims []semanticClaim,
) []AtlasEdge {
	if len(activeTopicOrder) < 2 {
		return nil
	}

	topicTags := make(map[string]map[string]bool, len(activeTopicOrder))
	topicDomainURLs := make(map[string]map[string]map[string]bool, len(activeTopicOrder))
	topicCitedFrom := make(map[string]map[string]map[string]bool, len(activeTopicOrder))
	topicSubjectClaims := make(map[string]map[string]map[string]bool, len(activeTopicOrder))

	for _, t := range activeTopicOrder {
		tags := make(map[string]bool, len(t.Tags))
		for _, tag := range t.Tags {
			tags[tag] = true
		}
		topicTags[t.ID] = tags
		topicDomainURLs[t.ID] = make(map[string]map[string]bool)
		topicCitedFrom[t.ID] = make(map[string]map[string]bool)
		topicSubjectClaims[t.ID] = make(map[string]map[string]bool)
	}

	addNested := func(outer map[string]map[string]map[string]bool, tid, key, member string) {
		byKey := outer[tid]
		if byKey == nil {
			return
		}
		members := byKey[key]
		if members == nil {
			members = make(map[string]bool)
			byKey[key] = members
		}
		members[member] = true
	}

	for _, u := range survivingSourceOrder {
		src := survivingSources[u]
		// Use pre-inheritance source tags so shared bridge sources do not leak
		// one topic's tags onto another topic.
		var ownTags []string
		if raw, ok := mergedSources[u]; ok {
			ownTags = raw.Tags
		}

		domain := normalizeBridgeDomain(src.Domain, src.URL)

		for _, tid := range src.TopicIDs {
			if _, ok := activeTopics[tid]; !ok {
				continue
			}
			for _, tag := range ownTags {
				topicTags[tid][tag] = true
			}
			if domain != "" {
				addNested(topicDomainURLs, tid, domain, src.URL)
			}
		}
	}

	for _, c := range validCites {
		fromSrc := survivingSources[c.from]
		toSrc := survivingSources[c.to]
		if fromSrc == nil || toSrc == nil {
			continue
		}
		targetDomain := normalizeBridgeDomain(toSrc.Domain, toSrc.URL)
		for _, tid := range fromSrc.TopicIDs {
			if _, ok := activeTopics[tid]; !ok {
				continue
			}
			addNested(topicCitedFrom, tid, c.to, c.from)
			if targetDomain != "" {
				addNested(topicDomainURLs, tid, targetDomain, c.to)
			}
		}
	}

	for _, cg := range claims {
		subj := normalizeSubject(cg.subject)
		if subj == "" {
			continue
		}
		for _, tid := range cg.topicIDs {
			if _, ok := activeTopics[tid]; !ok {
				continue
			}
			addNested(topicSubjectClaims, tid, subj, cg.id)
		}
	}

	topicIDs := make([]string, len(activeTopicOrder))
	for i, t := range activeTopicOrder {
		topicIDs[i] = t.ID
	}
	slices.Sort(topicIDs)

	var edges []AtlasEdge
	for i := range topicIDs {
		for j := i + 1; j < len(topicIDs); j++ {
			a, b := topicIDs[i], topicIDs[j]

			sharedTags := intersectBoolSets(topicTags[a], topicTags[b])
			sharedDomains := intersectDistinctMemberKeys(topicDomainURLs[a], topicDomainURLs[b])
			sharedSubjects := intersectDistinctMemberKeys(topicSubjectClaims[a], topicSubjectClaims[b])
			coCitations := countDistinctMemberKeys(topicCitedFrom[a], topicCitedFrom[b])

			if len(sharedTags) == 0 && len(sharedDomains) == 0 && len(sharedSubjects) == 0 && coCitations == 0 {
				continue
			}

			weight := len(sharedTags)*3 + len(sharedSubjects)*3 + coCitations*2 + len(sharedDomains)*2
			edges = append(edges, AtlasEdge{
				ID:              fmt.Sprintf("semantic_bridge:%s:%s", a, b),
				From:            topicNodeID(a),
				To:              topicNodeID(b),
				Kind:            EdgeSemanticBridge,
				Weight:          weight,
				CrossTopic:      true,
				SharedCitations: coCitations,
				SharedTags:      sharedTags,
				SharedDomains:   sharedDomains,
				SharedSubjects:  sharedSubjects,
			})
		}
	}

	return edges
}

// BacklinksForTopic extracts all hard and semantic cross-topic bridges connected
// to topicID from graph, merged per peer topic and sorted descending by score.
func BacklinksForTopic(graph AtlasGraph, topicID uuid.UUID) []TopicBacklink {
	if topicID == uuid.Nil {
		return []TopicBacklink{}
	}

	targetID := strings.ToLower(topicID.String())
	targetNode := topicNodeID(targetID)

	topicNames := make(map[string]string)
	targetExists := false
	for _, n := range graph.Nodes {
		if n.Kind != NodeTopic {
			continue
		}
		tid := strings.ToLower(strings.TrimSpace(n.TopicID))
		if tid == "" {
			tid = strings.TrimPrefix(n.ID, "topic:")
		}
		topicNames[tid] = n.Label
		if tid == targetID || n.ID == targetNode {
			targetExists = true
		}
	}

	if !targetExists {
		return []TopicBacklink{}
	}

	type peerAcc struct {
		topicID         string
		topicName       string
		sharedSources   int
		sharedCitations int
		sharedClaims    int
		tags            map[string]bool
		subjects        map[string]bool
		domains         map[string]bool
	}

	peers := make(map[string]*peerAcc)
	getPeer := func(peerID string) *peerAcc {
		acc := peers[peerID]
		if acc == nil {
			acc = &peerAcc{
				topicID:   peerID,
				topicName: topicNames[peerID],
				tags:      make(map[string]bool),
				subjects:  make(map[string]bool),
				domains:   make(map[string]bool),
			}
			peers[peerID] = acc
		}
		return acc
	}

	for _, e := range graph.Edges {
		if e.Kind != EdgeBridge && e.Kind != EdgeSemanticBridge {
			continue
		}

		var peerNode string
		switch {
		case e.From == targetNode && e.To != targetNode:
			peerNode = e.To
		case e.To == targetNode && e.From != targetNode:
			peerNode = e.From
		default:
			continue
		}

		peerID := strings.TrimPrefix(peerNode, "topic:")
		if peerID == "" || peerID == targetID {
			continue
		}

		acc := getPeer(peerID)
		if e.Kind == EdgeBridge {
			acc.sharedSources += e.SharedSources
			acc.sharedClaims += e.SharedClaims
		}
		acc.sharedCitations += e.SharedCitations

		for _, tag := range e.SharedTags {
			acc.tags[tag] = true
		}
		for _, subj := range e.SharedSubjects {
			acc.subjects[subj] = true
		}
		for _, dom := range e.SharedDomains {
			acc.domains[dom] = true
		}
	}

	out := make([]TopicBacklink, 0, len(peers))
	for _, acc := range peers {
		tags := sortedKeys(acc.tags)
		subjects := sortedKeys(acc.subjects)
		domains := sortedKeys(acc.domains)

		score := float64(acc.sharedSources)*5.0 +
			float64(acc.sharedClaims)*4.0 +
			float64(acc.sharedCitations)*3.0 +
			float64(len(subjects))*3.0 +
			float64(len(tags))*2.5 +
			float64(len(domains))*1.5

		if score <= 0 {
			continue
		}

		out = append(out, TopicBacklink{
			TopicID:         acc.topicID,
			TopicName:       acc.topicName,
			Reason:          formatBacklinkReason(acc.sharedSources, acc.sharedClaims, acc.sharedCitations, tags, subjects, domains),
			SharedTags:      tags,
			SharedSubjects:  subjects,
			SharedSources:   acc.sharedSources,
			SharedDomains:   domains,
			SharedCitations: acc.sharedCitations,
			SharedClaims:    acc.sharedClaims,
			Score:           score,
		})
	}

	slices.SortFunc(out, func(a, b TopicBacklink) int {
		return cmp.Or(
			cmp.Compare(b.Score, a.Score),
			cmp.Compare(strings.ToLower(a.TopicName), strings.ToLower(b.TopicName)),
			cmp.Compare(a.TopicID, b.TopicID),
		)
	})

	return out
}

func formatBacklinkReason(sources, claims, citations int, tags, subjects, domains []string) string {
	var parts []string
	if sources > 0 {
		parts = append(parts, pluralCount(sources, "shared source", "shared sources"))
	}
	if claims > 0 {
		parts = append(parts, pluralCount(claims, "shared claim", "shared claims"))
	}
	if citations > 0 {
		parts = append(parts, pluralCount(citations, "shared citation", "shared citations"))
	}
	if len(tags) > 0 {
		formatted := make([]string, len(tags))
		for i, t := range tags {
			formatted[i] = "#" + t
		}
		parts = append(parts, "tags: "+strings.Join(formatted, ", "))
	}
	if len(subjects) > 0 {
		parts = append(parts, "subjects: "+strings.Join(subjects, ", "))
	}
	if len(domains) > 0 {
		parts = append(parts, "domains: "+strings.Join(domains, ", "))
	}
	return strings.Join(parts, "; ")
}

func pluralCount(n int, singular, plural string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", singular)
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func normalizeSubject(raw string) string {
	s := strings.Join(strings.Fields(strings.ToLower(raw)), " ")
	s = strings.TrimFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if utf8.RuneCountInString(s) < 2 {
		return ""
	}
	return s
}

func normalizeBridgeDomain(domain, rawURL string) string {
	d := strings.ToLower(strings.TrimSpace(domain))
	if d == "" && rawURL != "" {
		d = URLDomain(rawURL)
	}
	d = strings.TrimPrefix(d, "www.")
	if d == "" || !strings.Contains(d, ".") {
		return ""
	}
	return d
}

func intersectBoolSets(a, b map[string]bool) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	var out []string
	for k := range a {
		if b[k] {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// intersectDistinctMemberKeys returns sorted keys present in both maps where the
// backing member sets contain at least two distinct entries across a and b.
func intersectDistinctMemberKeys(a, b map[string]map[string]bool) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	var out []string
	for k, ma := range a {
		mb := b[k]
		if len(mb) == 0 {
			continue
		}
		if hasDistinctPair(ma, mb) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func countDistinctMemberKeys(a, b map[string]map[string]bool) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	count := 0
	for k, ma := range a {
		mb := b[k]
		if len(mb) == 0 {
			continue
		}
		if hasDistinctPair(ma, mb) {
			count++
		}
	}
	return count
}

func hasDistinctPair(a, b map[string]bool) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	if len(a) > 1 || len(b) > 1 {
		return true
	}
	for ka := range a {
		for kb := range b {
			return ka != kb
		}
	}
	return false
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
