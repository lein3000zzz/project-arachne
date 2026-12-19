package labs

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	minProtocolYear = 1900
	maxProtocolYear = 2100

	maxProtocolQuestionRunes   = 1000
	maxProtocolNotesRunes      = 4000
	maxProtocolCriteria        = 25
	maxProtocolCriterionRunes  = 300
	maxProtocolLanguages       = 20
	maxProtocolLanguageRunes   = 40
	maxProtocolSourceTypes     = 20
	maxProtocolSourceTypeRunes = 80
)

type Protocol struct {
	ResearchQuestion  string   `json:"research_question,omitempty"`
	InclusionCriteria []string `json:"inclusion_criteria,omitempty"`
	ExclusionCriteria []string `json:"exclusion_criteria,omitempty"`
	MinYear           int      `json:"min_year,omitempty"`
	MaxYear           int      `json:"max_year,omitempty"`
	Languages         []string `json:"languages,omitempty"`
	SourceTypes       []string `json:"source_types,omitempty"`
	Notes             string   `json:"notes,omitempty"`
}

func (p Protocol) IsEmpty() bool {
	if strings.TrimSpace(p.ResearchQuestion) != "" || strings.TrimSpace(p.Notes) != "" {
		return false
	}

	if p.MinYear != 0 || p.MaxYear != 0 {
		return false
	}

	for _, list := range [][]string{p.InclusionCriteria, p.ExclusionCriteria, p.Languages, p.SourceTypes} {
		for _, item := range list {
			if strings.TrimSpace(item) != "" {
				return false
			}
		}
	}

	return true
}

// IsZero lets encoding/json omit empty protocols with the omitzero tag.
func (p Protocol) IsZero() bool {
	return p.IsEmpty()
}

func (p Protocol) Normalize() (Protocol, error) {
	var (
		out Protocol
		err error
	)

	out.ResearchQuestion = strings.TrimSpace(p.ResearchQuestion)
	if utf8.RuneCountInString(out.ResearchQuestion) > maxProtocolQuestionRunes {
		return Protocol{}, fmt.Errorf("%w: research_question is at most %d characters", ErrInvalid, maxProtocolQuestionRunes)
	}

	out.Notes = strings.TrimSpace(p.Notes)
	if utf8.RuneCountInString(out.Notes) > maxProtocolNotesRunes {
		return Protocol{}, fmt.Errorf("%w: notes is at most %d characters", ErrInvalid, maxProtocolNotesRunes)
	}

	if out.InclusionCriteria, err = cleanProtocolList("inclusion_criteria", p.InclusionCriteria, maxProtocolCriteria, maxProtocolCriterionRunes); err != nil {
		return Protocol{}, err
	}

	if out.ExclusionCriteria, err = cleanProtocolList("exclusion_criteria", p.ExclusionCriteria, maxProtocolCriteria, maxProtocolCriterionRunes); err != nil {
		return Protocol{}, err
	}

	if out.Languages, err = cleanProtocolList("languages", p.Languages, maxProtocolLanguages, maxProtocolLanguageRunes); err != nil {
		return Protocol{}, err
	}

	if out.SourceTypes, err = cleanProtocolList("source_types", p.SourceTypes, maxProtocolSourceTypes, maxProtocolSourceTypeRunes); err != nil {
		return Protocol{}, err
	}

	if p.MinYear != 0 && (p.MinYear < minProtocolYear || p.MinYear > maxProtocolYear) {
		return Protocol{}, fmt.Errorf("%w: min_year must be between %d and %d", ErrInvalid, minProtocolYear, maxProtocolYear)
	}

	if p.MaxYear != 0 && (p.MaxYear < minProtocolYear || p.MaxYear > maxProtocolYear) {
		return Protocol{}, fmt.Errorf("%w: max_year must be between %d and %d", ErrInvalid, minProtocolYear, maxProtocolYear)
	}

	if p.MinYear != 0 && p.MaxYear != 0 && p.MinYear > p.MaxYear {
		return Protocol{}, fmt.Errorf("%w: min_year (%d) must not exceed max_year (%d)", ErrInvalid, p.MinYear, p.MaxYear)
	}

	out.MinYear = p.MinYear
	out.MaxYear = p.MaxYear

	return out, nil
}

func cleanProtocolList(field string, items []string, maxCount, maxRunes int) ([]string, error) {
	if len(items) == 0 {
		return nil, nil
	}

	seen := make(map[string]bool, len(items))

	var out []string

	for _, raw := range items {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}

		if strings.ContainsFunc(item, unicode.IsControl) {
			return nil, fmt.Errorf("%w: %s items must be single-line text", ErrInvalid, field)
		}

		if utf8.RuneCountInString(item) > maxRunes {
			return nil, fmt.Errorf("%w: %s items are at most %d characters", ErrInvalid, field, maxRunes)
		}

		key := strings.ToLower(item)
		if seen[key] {
			continue
		}

		seen[key] = true
		out = append(out, item)

		if len(out) > maxCount {
			return nil, fmt.Errorf("%w: at most %d %s items", ErrInvalid, maxCount, field)
		}
	}

	if len(out) == 0 {
		return nil, nil
	}

	return out, nil
}
