// Package catalog holds the types of catalog format v1 (docs/catalog-v1.md), its validator, and
// the generations that store it under the public directory.
package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
)

const Schema = 1

// TopicID is the pattern every topic id matches.
var TopicID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

type Index struct {
	Schema      int          `json:"schema"`
	GeneratedAt string       `json:"generatedAt"`
	Name        string       `json:"name"`
	Topics      []IndexTopic `json:"topics"`
}

type IndexTopic struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Days        []DayRef `json:"days"`
}

type DayRef struct {
	Date   string `json:"date"`
	Path   string `json:"path"`
	Count  int    `json:"count"`
	SHA256 string `json:"sha256"`
}

type Day struct {
	Schema int     `json:"schema"`
	Topic  string  `json:"topic"`
	Date   string  `json:"date"`
	Papers []Paper `json:"papers"`
}

type Paper struct {
	ID         string             `json:"id"`
	Source     string             `json:"source"`
	Title      string             `json:"title"`
	Abstract   string             `json:"abstract"`
	Authors    []string           `json:"authors"`
	Categories []string           `json:"categories"`
	Published  string             `json:"published"`
	URL        string             `json:"url"`
	PDFURL     *string            `json:"pdfUrl"`
	Importance int                `json:"importance"`
	Tags       []string           `json:"tags"`
	Why        string             `json:"why"`
	Signals    map[string]float64 `json:"signals"`
}

// Candidate is a paper a source returned, before it is rated.
type Candidate struct {
	ID         string
	Source     string
	Title      string
	Abstract   string
	Authors    []string
	Categories []string
	Published  string
	URL        string
	PDFURL     *string
	Signals    map[string]float64
	// Work is the OpenAlex work id of a paper OpenAlex returned under its arXiv id, since a topic
	// may have published the work as openalex:<Work> before OpenAlex linked it to arXiv.
	Work string
}

// Rating is what the LLM says about one paper for one topic.
type Rating struct {
	Importance int
	Tags       []string
	Why        string
}

func (c Candidate) Rated(r Rating) Paper {
	signals := c.Signals
	if signals == nil {
		signals = map[string]float64{}
	}
	return Paper{
		ID: c.ID, Source: c.Source, Title: c.Title, Abstract: c.Abstract,
		Authors: nonNil(c.Authors), Categories: nonNil(c.Categories),
		Published: c.Published, URL: c.URL, PDFURL: c.PDFURL,
		Importance: r.Importance, Tags: r.Tags, Why: r.Why, Signals: signals,
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Collapse trims s and turns every run of whitespace into one space.
func Collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// DayPath is a day file's path relative to v1/, as the index lists it.
func DayPath(topic, date string) string { return "topics/" + topic + "/" + date + ".json" }

// Ref is the index's entry for the topic's day file at date, which holds day as raw.
func Ref(topic, date string, day Day, raw []byte) DayRef {
	sum := sha256.Sum256(raw)
	return DayRef{Date: date, Path: DayPath(topic, date), Count: len(day.Papers), SHA256: hex.EncodeToString(sum[:])}
}

// Encode renders v as the catalog's JSON: indented, with <, > and & left as they are, and a final newline.
func Encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
