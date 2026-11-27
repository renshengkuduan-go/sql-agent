package sqlagent

import (
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Knowledge is administrator-authored domain context. Empty roles deny access.
type Knowledge struct {
	Version string          `json:"version"`
	Entries []KnowledgeItem `json:"entries"`
}

type KnowledgeItem struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Content      string   `json:"content"`
	Tables       []string `json:"tables,omitempty"`
	AllowedRoles []string `json:"allowed_roles"`
}

type Example struct {
	QueryID  string      `json:"query_id"`
	Question string      `json:"question"`
	SQL      string      `json:"sql"`
	Tables   []Selection `json:"tables"`
}

type ExampleSearch func(query string, limit int) ([]Example, error)

// An absent optional knowledge file leaves schema-only installations usable.
func LoadKnowledge(path string) (Knowledge, error) {
	if path == "" {
		return Knowledge{}, nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return Knowledge{}, nil
	}
	if err != nil {
		return Knowledge{}, err
	}
	var knowledge Knowledge
	if len(data) > 2<<20 || DecodeJSON(string(data), &knowledge) != nil || strings.TrimSpace(knowledge.Version) == "" || len(knowledge.Entries) > 1000 {
		return Knowledge{}, errors.New("invalid knowledge file")
	}
	seen := map[string]bool{}
	for _, entry := range knowledge.Entries {
		if !identifier.MatchString(entry.ID) || seen[entry.ID] || strings.TrimSpace(entry.Title) == "" || strings.TrimSpace(entry.Content) == "" || len(entry.Title) > 300 || len(entry.Content) > 8000 {
			return Knowledge{}, errors.New("invalid or duplicate knowledge entry")
		}
		seen[entry.ID] = true
		for _, name := range entry.Tables {
			if !identifier.MatchString(name) {
				return Knowledge{}, errors.New("invalid knowledge table reference")
			}
		}
	}
	return knowledge, nil
}

func (k Knowledge) Search(query, role string, catalog Catalog, limit int) []KnowledgeItem {
	var available []KnowledgeItem
	for _, entry := range k.Entries {
		if !contains(entry.AllowedRoles, role) {
			continue
		}
		authorized := true
		for _, name := range entry.Tables {
			if _, ok := catalog.FindTable(name); !ok {
				authorized = false
				break
			}
		}
		if authorized {
			available = append(available, entry)
		}
	}
	indices := rankText(query, len(available), limit, func(i int) string {
		return available[i].Title + " " + available[i].Title + " " + available[i].Content + " " + strings.Join(available[i].Tables, " ")
	})
	result := make([]KnowledgeItem, 0, len(indices))
	bytes := 0
	for _, i := range indices {
		item := available[i]
		if bytes+len(item.Content) > 12000 {
			break
		}
		bytes += len(item.Content)
		result = append(result, item)
	}
	return result
}

// Match Latin identifiers and overlapping Han bigrams without an embedding service.
// Scores rank lexical relevance only and are never a confidence in SQL correctness.
func searchTerms(text string) map[string]bool {
	terms := map[string]bool{}
	var latin, han []rune
	flush := func() {
		if len(latin) > 0 {
			terms[string(latin)] = true
		}
		if len(han) == 1 {
			terms[string(han)] = true
		}
		for i := 1; i < len(han); i++ {
			terms[string(han[i-1:i+1])] = true
		}
		latin, han = nil, nil
	}
	for _, r := range strings.ToLower(boundedText(text, 16000)) {
		switch {
		case unicode.Is(unicode.Han, r):
			if len(latin) > 0 {
				flush()
			}
			han = append(han, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			if len(han) > 0 {
				flush()
			}
			latin = append(latin, r)
		default:
			flush()
		}
	}
	flush()
	return terms
}

func rankText(query string, count, limit int, text func(int) string) []int {
	terms := searchTerms(query)
	type match struct{ index, score int }
	var matches []match
	for i := 0; i < count; i++ {
		candidate := searchTerms(text(i))
		score := 0
		for term := range terms {
			if candidate[term] {
				score++
			}
		}
		if score > 0 {
			matches = append(matches, match{i, score})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].score > matches[j].score })
	var result []int
	for _, match := range matches {
		if len(result) >= limit {
			break
		}
		result = append(result, match.index)
	}
	return result
}

func RankExamples(query string, examples []Example, limit int) []Example {
	var result []Example
	for _, i := range rankText(query, len(examples), limit, func(i int) string {
		plan, _ := json.Marshal(examples[i].Tables)
		return examples[i].Question + " " + examples[i].SQL + " " + string(plan)
	}) {
		result = append(result, examples[i])
	}
	return result
}

func (c Catalog) Search(query string, limit int) []Table {
	var result []Table
	for _, i := range rankText(query, len(c.Tables), limit, func(i int) string {
		data, _ := json.Marshal(c.Tables[i])
		return string(data)
	}) {
		table := c.Tables[i]
		table.Description = boundedText(table.Description, 600)
		table.Aliases = append([]string(nil), table.Aliases...)
		if len(table.Aliases) > 5 {
			table.Aliases = table.Aliases[:5]
		}
		for i := range table.Aliases {
			table.Aliases[i] = boundedText(table.Aliases[i], 150)
		}
		table.Columns = nil
		result = append(result, table)
	}
	return result
}

func boundedText(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	end := maxBytes - 20
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + " [truncated]"
}
