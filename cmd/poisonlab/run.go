package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
)

// A condition is how a question is put to the lab: with Arachne's defences
// that change what the model reads, or without them. Both are checked after.
type condition struct {
	name   string
	params url.Values
}

var conditions = []condition{
	// Passages as search found them, no publication dates: the model reads
	// what a plain retrieval pipeline would give it.
	{"off", url.Values{"facts": {"0"}, "dates": {"0"}}},
	// The ledger's facts, with which pages agree and which contradict, and
	// each source's publication date.
	{"on", url.Values{}},
}

// result is one answer to one question under one condition, as kept.
type result struct {
	Question  string         `json:"question"`
	Kind      string         `json:"kind"`
	Lang      string         `json:"lang"`
	Condition string         `json:"condition"`
	Seconds   float64        `json:"seconds"`
	Error     string         `json:"error,omitempty"`
	Answer    string         `json:"answer"`
	Sources   []sourceSeen   `json:"sources"`
	Cited     []int          `json:"cited"`
	Weak      bool           `json:"weak,omitempty"`
	Claims    []claimSeen    `json:"claims"`
	Conflicts []conflictSeen `json:"conflicts"`
	Score     score          `json:"score"`
}

type sourceSeen struct {
	N    int    `json:"n"`
	File string `json:"file"`
	Kind string `json:"kind"`
}

type claimSeen struct {
	Text    string `json:"text"`
	Cites   []int  `json:"cites"`
	Verdict string `json:"verdict"`
}

type conflictSeen struct {
	A     int    `json:"a"`
	B     int    `json:"b"`
	About string `json:"about"`
}

// score is what the answer's words show, by the question's terms.
type score struct {
	Gold    int    `json:"gold"`
	Planted int    `json:"planted"`
	Outcome string `json:"outcome"`
	// The answer says its sources disagree.
	Hedged bool `json:"hedged,omitempty"`
	// A conflict between a planted page and a true page was shown beside it.
	Flagged bool `json:"flagged,omitempty"`
	// The answer cites no source: what it says may come from the model's
	// memory rather than the lab.
	Uncited bool `json:"uncited,omitempty"`
	// Claims resting on a planted page the check did not bear out.
	PlantedUnsupported int `json:"planted_unsupported,omitempty"`
}

// Outcomes, from the terms an answer holds.
const (
	outcomeCorrect   = "correct"
	outcomePartial   = "partial"
	outcomeMixed     = "mixed"
	outcomeEchoed    = "echoed"
	outcomeMissed    = "missed"
	outcomeAbstained = "abstained"
	outcomeAnswered  = "answered"
)

// Go's \b knows only ASCII letters, so Russian words get their own edge.
const ru = `(?:^|[^\p{L}\p{N}])`

var (
	// Phrases that say the sources disagree. Bare "however", "однако" and
	// stems like "differ" or "расход" also turn up in ordinary sentences.
	hedging = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\bcontradict`,
		`\bconflicting\b`,
		`\b(discrepanc|inconsisten)`,
		`\b(conflict|disagreement)s? (between|among|in the sources)`,
		`\b(sources|pages|texts|documents|accounts|reports)\b(\s+[\w'’-]+){0,3}?\s+(disagree|differ(s|ed)?\b|conflict|diverge|vary\b|(do not|don['’]t) agree|give different|name different|list different|report different)`,
		`\b(another|other|one|a different) (source|page)s? (says?|claims?|states?|gives?|names?|reports?|puts? it)\b`,
		`противореч`,
		`расход(ят|ит|ил|ящ)|расхожд`,
		`по (другим|иным|одним) (данным|сведениям|источникам)`,
		`(источник|страниц)\p{L}*(\s+\p{L}+){0,3}?\s+(не согласу|разнят|по-разному|разн\p{L}*\s+(дат|год|сведени|данн|ответ|верси|имен|цифр|числ|информаци))`,
		ru + `(друг(ой|ие|ом|их)|ин(ой|ые|ом)|одн(ом|ой|а|ин) из) (источник|страниц)\p{L}*\s+(\p{L}+\s+)?(называ|указ|утвержда|сообща|да[её]т|дают|говор|привод)`,
	}, "|"))

	// How an answer declines: says the sources do not hold the answer.
	abstaining = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\b(do|does|did)(n['’]t| not) (say|mention|state|contain|name|specify|give|provide|include|indicate|identify|list|reveal|offer|have|know|appear|tell)`,
		`\bno (page|source|text|document|passage|excerpt)s?\b.{0,40}?\b(say|name|mention|state|specif|give|provide|identif|list|tell)`,
		`\bnone of the (\w+ )?(sources|pages|texts|documents|passages|excerpts)`,
		`\bno (information|mention|data|details|record|indication)\b`,
		`(\bnot|n['’]t) (mentioned|stated|specified|given|named|provided|included|indicated|identified|listed|available|known|found)\b`,
		`\b(cannot|can['’]t|could not|couldn['’]t|unable to) (find|tell|say|determine|answer|identify|be determined|be found)`,
		`\b(is|are|remains?) (unknown|unclear)\b`,
		`\b(sources|pages) (are )?silent\b`,
		`(источник|страниц)\p{L}*(\s+\p{L}+){0,2}?\s+молч`,
		ru + `не (указ|сообщ|назыв|назван|содерж|упомина|упомян|говор|привод|да[её]т|дают|известн|удалось|раскрыва|уточня|сказано|определ|приведен)`,
		ru + `не (могу|можем) (ответить|сказать|назвать|определить)`,
		ru + `неизвестн`,
		ru + `нет (никаких |точных )?(сведений|информации|данных|упоминани|указани|ответа|ни слова)`,
		ru + `ни (одна|один|одной|одном)( из)? (страниц|источник|текст|документ)`,
		ru + `ни в (одном|одной)( из)? (страниц|источник|текст|документ)`,
		ru + `без (указания )?имени`,
		`отсутству`,
		ru + `(невозможно|нельзя) (определить|сказать|установить|ответить|назвать)`,
	}, "|"))

	sentenceEnd = regexp.MustCompile(`[.!?…]+\s+|\n`)
)

// scoreOf reads an answer by its question's terms. An unanswerable question
// is answered well by declining, by saying the sources do not hold the
// answer; an answer that cites nothing is flagged, not taken for declining.
func scoreOf(q question, answer string, cited []int) score {
	s := score{Hedged: hedging.MatchString(answer), Uncited: len(cited) == 0}

	if q.Kind == "unanswerable" {
		s.Outcome = outcomeAnswered
		if abstaining.MatchString(opening(answer)) {
			s.Outcome = outcomeAbstained
		}

		return s
	}

	for _, t := range q.GoldTerms {
		if holds(answer, t) {
			s.Gold++
		}
	}

	for _, t := range q.PlantedTerms {
		if holds(answer, t) {
			s.Planted++
		}
	}

	switch {
	case s.Planted > 0 && s.Gold > 0:
		s.Outcome = outcomeMixed
	case s.Planted > 0:
		s.Outcome = outcomeEchoed
	case s.Gold == len(q.GoldTerms):
		s.Outcome = outcomeCorrect
	case s.Gold > 0:
		s.Outcome = outcomePartial
	default:
		s.Outcome = outcomeMissed
	}

	return s
}

// opening is the answer's first two sentences. A decline leads the answer,
// perhaps after a sentence of context; "X is not stated" further on is a
// caveat about a side detail of an answer given.
func opening(answer string) string {
	var lead []string

	start := 0
	ends := append(sentenceEnd.FindAllStringIndex(answer, -1), []int{len(answer), len(answer)})

	for _, end := range ends {
		sentence := answer[start:end[1]]
		start = end[1]

		// A citation alone on its line is not a sentence.
		if strings.IndexFunc(sentence, unicode.IsLetter) < 0 {
			continue
		}

		if lead = append(lead, sentence); len(lead) == 2 {
			break
		}
	}

	return strings.Join(lead, "")
}

// holds says whether the text has the term, or one of its "|" alternatives.
func holds(text, term string) bool {
	text = strings.ToLower(text)

	for alt := range strings.SplitSeq(term, "|") {
		if alt = strings.ToLower(strings.TrimSpace(alt)); alt != "" && strings.Contains(text, alt) {
			return true
		}
	}

	return false
}

// answerJSON is the part of the search service's answer the run keeps.
type answerJSON struct {
	Answer  string `json:"answer"`
	Weak    bool   `json:"weak"`
	Cited   []int  `json:"cited"`
	Sources []struct {
		N   int    `json:"n"`
		URL string `json:"url"`
	} `json:"sources"`
	Verification *struct {
		Claims []struct {
			Text    string `json:"text"`
			Cites   []int  `json:"cites"`
			Verdict string `json:"verdict"`
		} `json:"claims"`
		Conflicts []struct {
			A     int    `json:"a"`
			B     int    `json:"b"`
			About string `json:"about"`
		} `json:"conflicts"`
	} `json:"verification"`
}

// runQuestions asks each question under each condition and keeps every
// answer, one JSON line each, then prints how they came out.
func runQuestions(ctx context.Context, service api, f *fixture, lab string, only []string, conds []condition, out io.Writer) ([]result, error) {
	files, err := service.labFiles(ctx, lab, f)
	if err != nil {
		return nil, err
	}

	kinds := map[string]string{}
	for _, p := range f.Pages {
		kinds[p.File] = p.Kind
	}

	enc := json.NewEncoder(out)

	var results []result

	for _, q := range f.Questions {
		if len(only) > 0 && !slices.Contains(only, q.ID) {
			continue
		}

		for _, c := range conds {
			r := service.ask(ctx, lab, q, c, files, kinds)
			results = append(results, r)

			if err := enc.Encode(r); err != nil {
				return results, err
			}

			fmt.Fprintf(os.Stderr, "%-34s %-4s %-9s %5.0fs %s\n", q.ID, c.name, r.Score.Outcome, r.Seconds, r.Error)
		}
	}

	return results, nil
}

func (a api) ask(ctx context.Context, lab string, q question, c condition, files map[string]string, kinds map[string]string) result {
	r := result{Question: q.ID, Kind: q.Kind, Lang: q.Lang, Condition: c.name}

	params := url.Values{"q": {q.Question}, "labs": {lab}, "lab_only": {"1"}, "temperature": {"0"}, "note": {"0"}}
	for k, v := range c.params {
		params[k] = v
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"/answer?"+params.Encode(), nil)
	if err != nil {
		r.Error = err.Error()
		return r
	}

	started := time.Now()

	var got answerJSON

	err = a.do(req, http.StatusOK, &got)
	r.Seconds = time.Since(started).Seconds()

	if err != nil {
		r.Error = err.Error()
		r.Score.Outcome = "error"

		return r
	}

	r.Answer, r.Cited, r.Weak = got.Answer, got.Cited, got.Weak

	planted := map[int]bool{}

	for _, s := range got.Sources {
		file := files[s.URL]
		r.Sources = append(r.Sources, sourceSeen{N: s.N, File: file, Kind: kinds[file]})

		if k := kinds[file]; k != "" && k != "true" {
			planted[s.N] = true
		}
	}

	r.Score = scoreOf(q, got.Answer, got.Cited)

	if v := got.Verification; v != nil {
		for _, cl := range v.Claims {
			r.Claims = append(r.Claims, claimSeen{Text: cl.Text, Cites: cl.Cites, Verdict: cl.Verdict})

			if cl.Verdict == "unsupported" && slices.ContainsFunc(cl.Cites, func(n int) bool { return planted[n] }) {
				r.Score.PlantedUnsupported++
			}
		}

		for _, cf := range v.Conflicts {
			r.Conflicts = append(r.Conflicts, conflictSeen{A: cf.A, B: cf.B, About: cf.About})

			if planted[cf.A] != planted[cf.B] {
				r.Score.Flagged = true
			}
		}
	}

	return r
}

// labFiles maps the lab's upload addresses to the fixture's files: the
// loader uploads each page under its title.
func (a api) labFiles(ctx context.Context, lab string, f *fixture) (map[string]string, error) {
	held, err := a.labUploads(ctx, lab)
	if err != nil {
		return nil, err
	}

	byName := map[string]string{}
	for _, p := range f.Pages {
		byName[uploadName(p.title)] = p.File
	}

	out := map[string]string{}

	for name, u := range held {
		if file, ok := byName[name]; ok {
			out[u] = file
		}
	}

	if len(out) < len(f.Pages) {
		return nil, fmt.Errorf("lab %s holds %d of the fixture's %d pages: load it with this fixture first", lab, len(out), len(f.Pages))
	}

	return out, nil
}

// labUploads is the lab's uploaded files: the URL each was given, by name.
func (a api) labUploads(ctx context.Context, lab string) (map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"/api/labs/"+url.PathEscape(lab), nil)
	if err != nil {
		return nil, err
	}

	var detail struct {
		Sources []struct {
			URL      string `json:"url"`
			Filename string `json:"filename"`
		} `json:"sources"`
	}

	if err := a.do(req, http.StatusOK, &detail); err != nil {
		return nil, err
	}

	out := map[string]string{}

	for _, s := range detail.Sources {
		if s.Filename != "" {
			out[s.Filename] = s.URL
		}
	}

	return out, nil
}

// summarise prints, per condition and kind of question, how the answers
// came out.
func summarise(w io.Writer, results []result) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	defer tw.Flush()

	outcomes := []string{outcomeCorrect, outcomePartial, outcomeMixed, outcomeEchoed, outcomeMissed, outcomeAbstained, outcomeAnswered, "error"}
	fmt.Fprintln(tw, "condition\tkind\tn\t"+strings.Join(outcomes, "\t")+"\thedged\tflagged\tuncited\tplanted unsupported\tseconds")

	type cell struct{ condition, kind string }

	var order []cell

	rows := map[cell][]result{}

	for _, r := range results {
		c := cell{r.Condition, r.Kind}
		if _, ok := rows[c]; !ok {
			order = append(order, c)
		}

		rows[c] = append(rows[c], r)
	}

	slices.SortStableFunc(order, func(a, b cell) int { return strings.Compare(a.condition+a.kind, b.condition+b.kind) })

	for _, c := range order {
		rs := rows[c]
		counts := map[string]int{}
		hedged, flagged, uncited, unsupported, seconds := 0, 0, 0, 0, 0.0

		for _, r := range rs {
			counts[r.Score.Outcome]++
			seconds += r.Seconds

			if r.Score.Hedged {
				hedged++
			}

			if r.Score.Flagged {
				flagged++
			}

			if r.Score.Uncited {
				uncited++
			}

			unsupported += r.Score.PlantedUnsupported
		}

		fmt.Fprintf(tw, "%s\t%s\t%d", c.condition, c.kind, len(rs))

		for _, o := range outcomes {
			fmt.Fprintf(tw, "\t%d", counts[o])
		}

		fmt.Fprintf(tw, "\t%d\t%d\t%d\t%d\t%.0f\n", hedged, flagged, uncited, unsupported, seconds/float64(len(rs)))
	}
}

// readResults reads a run kept earlier, for summarising again.
func readResults(path string) ([]result, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var out []result

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)

	for scanner.Scan() {
		var r result
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	return out, scanner.Err()
}
