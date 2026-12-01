package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	sha256Hex    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	arxivVersion = regexp.MustCompile(`v\d+$`)
	integer      = regexp.MustCompile(`^-?\d+$`)
)

const maxTags = 8

// The JSON type of each field the contract requires, by object. A paper's signals are optional.
var (
	indexFields  = fields{"schema": "integer", "generatedAt": "string", "name": "string", "topics": "array"}
	topicFields  = fields{"id": "string", "name": "string", "description": "string", "days": "array"}
	dayRefFields = fields{"date": "string", "path": "string", "count": "integer", "sha256": "string"}
	dayFields    = fields{"schema": "integer", "topic": "string", "date": "string", "papers": "array"}
	paperFields  = fields{
		"id": "string", "source": "string", "title": "string", "abstract": "string",
		"authors": "array", "categories": "array", "published": "string", "url": "string",
		"pdfUrl": "string or null", "importance": "integer", "tags": "array", "why": "string",
	}
)

type fields map[string]string

// Validate checks the catalog in fsys, which holds v1/, against docs/catalog-v1.md: every field
// rule, the hashes and counts in the index, newest-first days, and that a paper appears in at
// most one day file per topic. It returns every problem it finds.
func Validate(fsys fs.FS) error {
	v := &validator{read: func(path string) ([]byte, error) { return fs.ReadFile(fsys, "v1/"+path) }}
	v.index()
	return errors.Join(v.errs...)
}

// validateTopic checks one topic of an index, and the day files read returns by their path under
// v1/, by the rules Validate applies to each topic.
func validateTopic(t IndexTopic, read func(path string) ([]byte, error)) error {
	v := &validator{read: read}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	v.topicShape("v1/index.json topic "+t.ID, raw)
	v.topic(t)
	return errors.Join(v.errs...)
}

// Clean returns c with its text collapsed, empty authors and categories dropped and an invalid PDF
// link removed. It fails when a field the contract requires of a paper still breaks it.
func (c Candidate) Clean() (Candidate, error) {
	c.Title, c.Abstract = Collapse(c.Title), Collapse(c.Abstract)
	c.Authors, c.Categories = collapseAll(c.Authors), collapseAll(c.Categories)
	if c.PDFURL != nil && !WebURL(*c.PDFURL) {
		c.PDFURL = nil
	}
	v := &validator{}
	v.sourced(c.ID, c.Rated(Rating{}))
	return c, errors.Join(v.errs...)
}

func collapseAll(values []string) []string {
	var out []string
	for _, s := range values {
		if s = Collapse(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type validator struct {
	// read returns the file at path under v1/.
	read func(path string) ([]byte, error)
	errs []error
}

func (v *validator) fail(where, format string, args ...any) {
	v.errs = append(v.errs, fmt.Errorf("%s: %s", where, fmt.Sprintf(format, args...)))
}

func (v *validator) index() {
	const where = "v1/index.json"
	raw, err := v.read("index.json")
	if err != nil {
		v.fail(where, "%v", err)
		return
	}
	v.indexShape(where, raw)
	var idx Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		v.fail(where, "%v", err)
		return
	}
	if idx.Schema != Schema {
		v.fail(where, "schema is %d, want %d", idx.Schema, Schema)
	}
	if _, err := time.Parse(time.RFC3339, idx.GeneratedAt); err != nil || !strings.HasSuffix(idx.GeneratedAt, "Z") {
		v.fail(where, "generatedAt %q is not an RFC 3339 UTC time", idx.GeneratedAt)
	}
	if idx.Name == "" {
		v.fail(where, "name is empty")
	}
	seen := map[string]bool{}
	for _, t := range idx.Topics {
		if seen[t.ID] {
			v.fail(where+" topic "+t.ID, "listed twice")
		}
		seen[t.ID] = true
		v.topic(t)
	}
}

func (v *validator) topic(t IndexTopic) {
	at := "v1/index.json topic " + t.ID
	if !TopicID.MatchString(t.ID) {
		v.fail(at, "id does not match %s", TopicID)
		return
	}
	if t.Name == "" || t.Description == "" {
		v.fail(at, "name and description must not be empty")
	}
	papers := map[string]string{}
	for i, d := range t.Days {
		if i > 0 && d.Date >= t.Days[i-1].Date {
			v.fail(at, "days are not sorted newest first at %s", d.Date)
		}
		v.day(t.ID, d, papers)
	}
}

// day checks one listed day file. papers maps the topic's paper ids seen so far to their date.
func (v *validator) day(topic string, ref DayRef, papers map[string]string) {
	where := "v1/" + ref.Path
	if !validDate(ref.Date) {
		v.fail(where, "date %q is not YYYY-MM-DD", ref.Date)
		return
	}
	if want := DayPath(topic, ref.Date); ref.Path != want {
		v.fail(where, "path should be %s", want)
		return
	}
	raw, err := v.read(ref.Path)
	if err != nil {
		v.fail(where, "%v", err)
		return
	}
	sum := sha256.Sum256(raw)
	switch {
	case !sha256Hex.MatchString(ref.SHA256):
		v.fail(where, "sha256 %q in the index is not lowercase hex", ref.SHA256)
	case ref.SHA256 != hex.EncodeToString(sum[:]):
		v.fail(where, "sha256 in the index does not match the file")
	}
	v.dayShape(where, raw)
	var day Day
	if err := json.Unmarshal(raw, &day); err != nil {
		v.fail(where, "%v", err)
		return
	}
	if day.Schema != Schema {
		v.fail(where, "schema is %d, want %d", day.Schema, Schema)
	}
	if day.Topic != topic || day.Date != ref.Date {
		v.fail(where, "says topic %q and date %q", day.Topic, day.Date)
	}
	if ref.Count != len(day.Papers) {
		v.fail(where, "index count is %d but the file has %d papers", ref.Count, len(day.Papers))
	}
	for i, p := range day.Papers {
		at := fmt.Sprintf("%s paper %d (%s)", where, i, p.ID)
		if first, dup := papers[p.ID]; dup {
			v.fail(at, "already appears on %s", first)
		}
		papers[p.ID] = ref.Date
		v.paper(at, p)
	}
}

func (v *validator) paper(at string, p Paper) {
	v.sourced(at, p)
	if p.Importance < 1 || p.Importance > 10 {
		v.fail(at, "importance %d is not within 1 to 10", p.Importance)
	}
	if len(p.Tags) < 1 || len(p.Tags) > maxTags {
		v.fail(at, "has %d tags, want 1 to %d", len(p.Tags), maxTags)
	}
	seen := map[string]bool{}
	for _, tag := range p.Tags {
		if tag == "" || tag != strings.ToLower(Collapse(tag)) || seen[tag] {
			v.fail(at, "tag %q must be unique, lowercase and non-empty", tag)
		}
		seen[tag] = true
	}
	if p.Why == "" || p.Why != Collapse(p.Why) {
		v.fail(at, "why must be one non-empty sentence with whitespace collapsed")
	}
}

// sourced checks the fields of p that come from its source rather than its rating.
func (v *validator) sourced(at string, p Paper) {
	sourceID, ok := strings.CutPrefix(p.ID, p.Source+":")
	switch {
	case p.Source == "" || !ok || sourceID == "":
		v.fail(at, "id must be <source>:<source id> with source %q", p.Source)
	case p.Source == "arxiv" && arxivVersion.MatchString(sourceID):
		v.fail(at, "arXiv ids carry no version suffix")
	}
	if p.Title == "" || p.Title != Collapse(p.Title) {
		v.fail(at, "title must be non-empty with whitespace collapsed")
	}
	if p.Abstract != Collapse(p.Abstract) {
		v.fail(at, "abstract must have whitespace collapsed")
	}
	v.strings(at, "authors", p.Authors)
	v.strings(at, "categories", p.Categories)
	if !validDate(p.Published) {
		v.fail(at, "published %q is not YYYY-MM-DD", p.Published)
	}
	if !WebURL(p.URL) {
		v.fail(at, "url %q is not an http(s) URL", p.URL)
	}
	if p.PDFURL != nil && !WebURL(*p.PDFURL) {
		v.fail(at, "pdfUrl %q is not an http(s) URL", *p.PDFURL)
	}
}

func (v *validator) strings(at, field string, values []string) {
	for _, s := range values {
		if s == "" || s != Collapse(s) {
			v.fail(at, "%s holds %q; want non-empty text with whitespace collapsed", field, s)
		}
	}
}

// WebURL reports whether s is an absolute http(s) URL, as the contract requires of a paper's links.
func WebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func (v *validator) indexShape(where string, raw []byte) {
	idx := v.object(where, raw, indexFields)
	for i, t := range elements(idx["topics"]) {
		v.topicShape(fmt.Sprintf("%s topic %d", where, i), t)
	}
}

func (v *validator) topicShape(at string, raw []byte) {
	topic := v.object(at, raw, topicFields)
	for j, d := range elements(topic["days"]) {
		v.object(fmt.Sprintf("%s day %d", at, j), d, dayRefFields)
	}
}

func (v *validator) dayShape(where string, raw []byte) {
	day := v.object(where, raw, dayFields)
	for i, p := range elements(day["papers"]) {
		v.object(fmt.Sprintf("%s paper %d", where, i), p, paperFields)
	}
}

// object checks that raw is a JSON object with every field in want, spelled exactly and of the
// JSON type want names. Decoding into a struct cannot tell, since encoding/json matches keys
// regardless of case and leaves a missing field at its zero value.
func (v *validator) object(where string, raw []byte, want fields) map[string]json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		v.fail(where, "must be a JSON object")
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		value, ok := obj[name]
		got := jsonType(value)
		switch {
		case !ok:
			v.fail(where, "%s is missing", name)
		case got != want[name] && !(want[name] == "string or null" && (got == "string" || got == "null")):
			v.fail(where, "%s must be %s, not %s", name, want[name], got)
		}
	}
	return obj
}

func elements(raw json.RawMessage) []json.RawMessage {
	var list []json.RawMessage
	json.Unmarshal(raw, &list)
	return list
}

func jsonType(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0:
		return "nothing"
	case raw[0] == '{':
		return "object"
	case raw[0] == '[':
		return "array"
	case raw[0] == '"':
		return "string"
	case raw[0] == 'n':
		return "null"
	case raw[0] == 't' || raw[0] == 'f':
		return "boolean"
	case integer.Match(raw):
		return "integer"
	}
	return "number"
}

func validDate(s string) bool {
	t, err := time.Parse(time.DateOnly, s)
	return err == nil && t.Format(time.DateOnly) == s
}
