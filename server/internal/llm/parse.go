package llm

import (
	"encoding/json"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
)

const maxTags = 8

var (
	flatObject    = regexp.MustCompile(`\{[^{}]*\}`)
	trailingComma = regexp.MustCompile(`,\s*([}\]])`)
	wholeNumber   = regexp.MustCompile(`^\d+$`)
	// tagSeparators makes "KV-Cache", "kv_cache" and "kv cache" one tag, since clients rank by tags.
	tagSeparators = strings.NewReplacer("-", " ", "_", " ")
)

// parseRatings reads ratings from a reply to RatePrompt for a batch of n papers, keyed by label.
// The reply may wrap its JSON in prose or code fences, or be cut short; complete entries still
// count. An entry without a finite importance, a tag or a why is dropped, and the rest of the
// batch is kept. A label rated twice is dropped both times, since the reply lost track of which
// paper is which. A nil result means a decoded rating exposed the provider key.
func parseRatings(content string, n int, key string) map[int]catalog.Rating {
	var entries []map[string]any
	if v, ok := wholeJSON(content); ok {
		entries = ratingObjects(v)
	}
	if entries == nil {
		for _, m := range flatObject.FindAllString(content, -1) {
			if v, ok := lenient(m); ok {
				if obj, ok := v.(map[string]any); ok {
					entries = append(entries, obj)
				}
			}
		}
	}
	ratings := map[int]catalog.Rating{}
	seen := map[int]int{}
	for _, e := range entries {
		why, _ := e["why"].(string)
		if containsKey(why, key) {
			return nil
		}
		why = catalog.Collapse(why)
		tags, safe := tagList(e["tags"], key)
		if !safe || containsKey(why, key) {
			return nil
		}
		k, ok := label(e["id"], n)
		if !ok {
			continue
		}
		if seen[k]++; seen[k] > 1 {
			continue
		}
		importance, ok := number(e["importance"])
		if !ok {
			importance, ok = number(e["score"])
		}
		if !ok || len(tags) == 0 || why == "" {
			continue
		}
		ratings[k] = catalog.Rating{Importance: int(min(max(math.Round(importance), 1), 10)), Tags: tags, Why: why}
	}
	for k, count := range seen {
		if count > 1 {
			delete(ratings, k)
		}
	}
	return ratings
}

// ParseSelection reads the labels a reply to ScreenPrompt picked, in its order, for n titles. ok
// is false when the reply holds no list, or a list of nothing but non-labels, so a broken reply
// is never taken for a choice of no titles. An "ids" that is not a list, such as null, is no list.
func ParseSelection(content string, n int) (picked []int, ok bool) {
	var list []any
	if v, ok := wholeJSON(content); !ok {
		list = cutOffList(content)
	} else if arr, ok := v.([]any); ok {
		list = arr
	} else if obj, ok := v.(map[string]any); ok {
		list = firstList(obj, "ids")
	}
	for _, item := range list {
		if k, ok := label(item, n); ok && !slices.Contains(picked, k) {
			picked = append(picked, k)
		}
	}
	return picked, list != nil && (len(list) == 0 || len(picked) > 0)
}

// cutOffList reads the items of a list that a reply cut short, such as `{"ids": [2, 3, 1`: a bare
// list, or the list of the top-level object's "ids". The last item may itself be cut short, so it
// counts only when a comma or the closing bracket ends it. It returns nil when the reply holds no
// such list.
func cutOffList(content string) []any {
	start := strings.IndexAny(content, "{[")
	if start < 0 {
		return nil
	}
	src := content[start:]
	d := json.NewDecoder(strings.NewReader(src))
	d.UseNumber()
	if !toList(d) {
		return nil
	}
	list := []any{}
	if rest := strings.TrimLeft(src[d.InputOffset():], " \t\r\n"); strings.HasPrefix(rest, "]") {
		return list
	}
	for {
		var item any
		if d.Decode(&item) != nil {
			break
		}
		// The decoder stops at the end of a value, so "2x" decodes as 2. An item counts only
		// when a comma or the closing bracket follows it.
		rest := strings.TrimLeft(src[d.InputOffset():], " \t\r\n")
		if rest == "" || (rest[0] != ',' && rest[0] != ']') {
			break
		}
		list = append(list, item)
		if rest[0] == ']' {
			return list
		}
	}
	if len(list) > 0 {
		return list
	}
	return nil
}

// toList moves d into a bare list or the top-level object's "ids" list. It reports false when the
// reply ends first, or "ids" is not a list.
func toList(d *json.Decoder) bool {
	t, err := d.Token()
	if err != nil || t == json.Delim('[') {
		return err == nil
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return false
		}
		if key == "ids" {
			t, err := d.Token()
			return err == nil && t == json.Delim('[')
		}
		var skip any
		if d.Decode(&skip) != nil {
			return false
		}
	}
	return false
}

// wholeJSON parses the JSON value in a reply that may wrap it in prose or code fences.
func wholeJSON(content string) (any, bool) {
	start := strings.IndexAny(content, "{[")
	if start < 0 {
		return nil, false
	}
	closer := "}"
	if content[start] == '[' {
		closer = "]"
	}
	end := strings.LastIndex(content, closer)
	if end <= start {
		return nil, false
	}
	return lenient(content[start : end+1])
}

// lenient parses JSON, forgiving trailing commas.
func lenient(text string) (any, bool) {
	if v, ok := decode(text); ok {
		return v, true
	}
	return decode(trailingComma.ReplaceAllString(text, "$1"))
}

func decode(text string) (any, bool) {
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var v any
	return v, d.Decode(&v) == nil
}

func ratingObjects(v any) []map[string]any {
	var list []any
	switch v := v.(type) {
	case []any:
		list = v
	case map[string]any:
		if _, ok := v["importance"]; ok {
			return []map[string]any{v}
		}
		list = firstList(v, "papers")
	}
	var out []map[string]any
	for _, item := range list {
		if obj, ok := item.(map[string]any); ok {
			out = append(out, obj)
		}
	}
	return out
}

// firstList returns obj[key], or the first list among obj's values when obj has no key. It
// returns nil when obj[key] is not a list.
func firstList(obj map[string]any, key string) []any {
	if v, ok := obj[key]; ok {
		list, _ := v.([]any)
		return list
	}
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		if list, ok := obj[k].([]any); ok {
			return list
		}
	}
	return nil
}

// label reads a paper's label, 1 to n, from 3, "3", "[3]" or {"id": 3}. Anything else, such as
// -1, 1.5 or "paper 3", is no label, even when it holds digits in range.
func label(v any, n int) (int, bool) {
	var s string
	switch v := v.(type) {
	case json.Number:
		s = v.String()
	case string:
		s = strings.TrimSpace(v)
		if inner, ok := strings.CutPrefix(s, "["); ok {
			if s, ok = strings.CutSuffix(inner, "]"); !ok {
				return 0, false
			}
		}
	case map[string]any:
		return label(v["id"], n)
	default:
		return 0, false
	}
	if !wholeNumber.MatchString(s) {
		return 0, false
	}
	k, err := strconv.Atoi(s)
	return k, err == nil && k >= 1 && k <= n
}

func number(v any) (float64, bool) {
	var f float64
	var err error
	switch v := v.(type) {
	case json.Number:
		f, err = v.Float64()
	case string:
		f, err = strconv.ParseFloat(strings.TrimSpace(v), 64)
	default:
		return 0, false
	}
	return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

func containsKey(text, key string) bool { return key != "" && strings.Contains(text, key) }

func tagList(v any, key string) ([]string, bool) {
	var raw []string
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				raw = append(raw, s)
			}
		}
	case string:
		if containsKey(v, key) {
			return nil, false
		}
		raw = strings.Split(v, ",")
	}
	var tags []string
	for _, t := range raw {
		if containsKey(t, key) {
			return nil, false
		}
		t = strings.ToLower(catalog.Collapse(tagSeparators.Replace(t)))
		if containsKey(t, key) {
			return nil, false
		}
		if t != "" && !slices.Contains(tags, t) && len(tags) < maxTags {
			tags = append(tags, t)
		}
	}
	return tags, true
}
