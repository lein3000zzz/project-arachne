package searchapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"web-crawler/internal/auth"
	"web-crawler/internal/facts"
	"web-crawler/internal/labs"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type findFactsInput struct {
	Lab   string `json:"lab" jsonschema:"the lab's id, from list_labs"`
	Query string `json:"query,omitempty" jsonschema:"what the facts are to be about, a question or a statement, in any language the lab's pages use or another; none lists them all"`
	Only  string `json:"only,omitempty" jsonschema:"agreed: stated by two independent texts or more; contested: something in the lab contradicts it; copied: one text on several pages; cross_language: corroborated by independent texts in two or more languages"`
	Limit int    `json:"limit,omitempty" jsonschema:"how many, 15 by default, 50 at most"`
}

func (t *mcpTools) findFacts(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in findFactsInput) (string, error) {
	if t.facts == nil {
		return "", errors.New("facts are not kept on this server")
	}

	switch in.Only {
	case "", facts.OnlyAgreed, facts.OnlyContested, facts.OnlyCopied, facts.OnlyCrossLang:
	default:
		return "", fmt.Errorf("only is one of %s, %s, %s or %s", facts.OnlyAgreed, facts.OnlyContested, facts.OnlyCopied, facts.OnlyCrossLang)
	}

	ctx, cancel := context.WithTimeout(ctx, labsTimeout)
	defer cancel()

	id, ok := parseID(in.Lab)
	if !ok {
		return "", t.labFailed(labs.ErrNotFound)
	}

	found, err := t.facts.Find(ctx, user.ID, id, facts.FactQuery{Text: in.Query, Only: in.Only, Limit: in.Limit})
	if err != nil {
		if errors.Is(err, labs.ErrNotFound) {
			return "", t.labFailed(err)
		}

		t.logger.Errorw("Failed to find facts", "error", err)

		return "", errors.New("the lab's facts could not be read")
	}

	return factsText(found, in), nil
}

// factsText is facts as an agent reads them: each claim with the sentences
// it rests on, word for word, the pages they are on, how many independent
// texts state it and what contradicts it.
func factsText(found facts.Found, in findFactsInput) string {
	var b strings.Builder

	fmt.Fprintf(&b, "%d of the lab's %d pages digested into facts", found.Digested, found.Pages)
	if found.Waiting > 0 {
		fmt.Fprintf(&b, ", %d waiting", found.Waiting)
	}

	b.WriteString(". ")

	switch {
	case found.Matched == 0 && strings.TrimSpace(in.Query) != "":
		b.WriteString("No fact matches.\n")
		return b.String()
	case found.Matched == 0:
		b.WriteString("No facts to show.\n")
		return b.String()
	case strings.TrimSpace(in.Query) != "" && found.ByMeaning:
		fmt.Fprintf(&b, "The %d closest in meaning of %d:\n", len(found.Groups), found.Matched)
	case strings.TrimSpace(in.Query) != "":
		fmt.Fprintf(&b, "The %d sharing most words with the query of %d:\n", len(found.Groups), found.Matched)
	default:
		fmt.Fprintf(&b, "%d of %d, the most widely stated first:\n", len(found.Groups), found.Matched)
	}

	if found.ByWords > 0 {
		fmt.Fprintf(&b, "%d of them not embedded yet, found by their words instead.\n", found.ByWords)
	}

	if found.Truncated {
		b.WriteString("The lab holds more facts than one search looks through: some were not looked at.\n")
	}

	b.WriteString("Each quote is the page's own sentence, as the page had it when digested. Agreement counts independent texts: copies and quotations of one text count once.\n")

	for i, g := range found.Groups {
		fmt.Fprintf(&b, "\n%d. %s", i+1, g.Facts[0].Claim)

		var notes []string
		switch pages := g.Pages(); {
		case g.Agree > 1 && pages > g.Agree:
			notes = append(notes, fmt.Sprintf("%d texts agree, on %d pages", g.Agree, pages))
		case g.Agree > 1:
			notes = append(notes, fmt.Sprintf("%d texts agree", g.Agree))
		case pages > 1:
			notes = append(notes, fmt.Sprintf("one text, on %d pages", pages))
		}

		if g.CrossLanguage {
			if len(g.Languages) > 0 {
				notes = append(notes, "cross-language: "+strings.Join(g.Languages, "+"))
			} else {
				notes = append(notes, "cross-language")
			}
		}

		if len(notes) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(notes, ", "))
		}

		b.WriteString("\n")

		for _, f := range g.Facts {
			b.WriteString(factLine("   - ", f))
		}

		if len(g.Against) > 0 {
			b.WriteString("   Contradicted by:\n")

			for _, f := range g.Against {
				fmt.Fprintf(&b, "   - %s\n", f.Claim)
				b.WriteString(factLine("     ", f))
			}
		}
	}

	return b.String()
}

func factLine(indent string, f facts.LabFact) string {
	title := f.Title
	if title == "" {
		title = f.URL
	}

	line := fmt.Sprintf("%s%q - [%s](<%s>)", indent, f.Quote, title, f.URL)
	if f.Published != nil {
		line += ", published " + f.Published.Format("2006-01-02")
	}

	return line + "\n"
}
