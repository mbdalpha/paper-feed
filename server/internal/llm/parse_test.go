package llm

import (
	"reflect"
	"slices"
	"testing"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
)

const clean = `{"papers": [
    {"id": 1, "importance": 8, "tags": ["speculative decoding", "kv cache"], "why": "Faster decoding."},
    {"id": 2, "importance": 3, "tags": ["jailbreak"], "why": "A new attack."}
]}`

func TestReadsRatingsKeyedByLabel(t *testing.T) {
	got := parseRatings(clean, 2, "")

	want := map[int]catalog.Rating{
		1: {Importance: 8, Tags: []string{"speculative decoding", "kv cache"}, Why: "Faster decoding."},
		2: {Importance: 3, Tags: []string{"jailbreak"}, Why: "A new attack."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestToleratesProseAndCodeFencesAroundTheJSON(t *testing.T) {
	content := "Here are the ratings you asked for:\n```json\n" + clean + "\n```\nLet me know if you need more."

	if got := parseRatings(content, 2, ""); len(got) != 2 {
		t.Errorf("got %v", got)
	}
}

func TestAcceptsABareArrayAndTrailingCommas(t *testing.T) {
	content := `[{"id": 2, "importance": 5, "tags": ["dpo",], "why": "x"},]`

	if got := parseRatings(content, 2, ""); got[2].Importance != 5 || len(got) != 1 {
		t.Errorf("got %v", got)
	}
}

func TestKeepsTheCompleteEntriesOfACutOffReply(t *testing.T) {
	content := `{"papers": [{"id": 1, "importance": 8, "tags": ["moe"], "why": "ok"}, {"id": 2, "importance": 4, "ta`

	if got := parseRatings(content, 2, ""); len(got) != 1 || got[1].Importance != 8 {
		t.Errorf("got %v", got)
	}
}

func TestNormalizesLabelsNumbersAndTags(t *testing.T) {
	content := `[
        {"id": "[1]", "importance": "14", "tags": ["KV_Cache", "kv-cache", " Reward  Hacking ", "a", "b", "c", "d", "e", "f", "g"], "why": "  Two\n lines. "},
        {"id": "2", "importance": 0.4, "tags": "RLHF, Scaling Laws", "why": "w"},
        {"id": 7, "importance": 7, "tags": ["x"], "why": "out of the batch"},
        {"id": "arxiv:2611.00001", "importance": 7, "tags": ["x"], "why": "not a label"}
    ]`

	got := parseRatings(content, 2, "")

	want := map[int]catalog.Rating{
		1: {Importance: 10, Tags: []string{"kv cache", "reward hacking", "a", "b", "c", "d", "e", "f"}, Why: "Two lines."},
		2: {Importance: 1, Tags: []string{"rlhf", "scaling laws"}, Why: "w"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestReadsOnlyWholeNumberLabelsEvenWhenOtherDigitsFallInTheBatch(t *testing.T) {
	content := `[
        {"id": -1, "importance": 9, "tags": ["a"], "why": "negative"},
        {"id": 1.5, "importance": 9, "tags": ["a"], "why": "fraction"},
        {"id": "2.5", "importance": 9, "tags": ["a"], "why": "fraction as text"},
        {"id": 2e0, "importance": 9, "tags": ["a"], "why": "exponent"},
        {"id": "paper 1", "importance": 9, "tags": ["a"], "why": "prose"},
        {"id": "[2", "importance": 9, "tags": ["a"], "why": "unbalanced"},
        {"id": "[3]", "importance": 4, "tags": ["b"], "why": "bracketed"}
    ]`

	got := parseRatings(content, 3, "")

	if want := (map[int]catalog.Rating{3: {Importance: 4, Tags: []string{"b"}, Why: "bracketed"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want only paper 3", got)
	}
}

func TestDropsALabelThatIsRatedTwice(t *testing.T) {
	content := `{"papers": [
        {"id": 1, "importance": 9, "tags": ["a"], "why": "first"},
        {"id": 2, "importance": 5, "tags": ["b"], "why": "only"},
        {"id": "1", "importance": 2, "tags": ["c"], "why": "second"}
    ]}`

	if got := parseRatings(content, 2, ""); len(got) != 1 || got[2].Why != "only" {
		t.Errorf("got %+v, want only paper 2", got)
	}
}

func TestDropsEntriesWhoseImportanceIsNotAFiniteNumberAndKeepsTheRestOfTheBatch(t *testing.T) {
	content := `{"papers": [
        {"id": 1, "importance": "NaN", "tags": ["moe"], "why": "a"},
        {"id": 2, "importance": "Infinity", "tags": ["rlhf"], "why": "b"},
        {"id": 3, "importance": 7, "tags": ["dpo"], "why": "c"}
    ]}`

	if got := parseRatings(content, 3, ""); len(got) != 1 || got[3].Importance != 7 {
		t.Errorf("got %v, want only paper 3", got)
	}
}

func TestDropsEntriesTheContractCannotHoldAndReturnsNothingForProse(t *testing.T) {
	for _, content := range []string{
		`{"papers": [{"id": 1, "tags": ["a"], "why": "no importance"}]}`,
		`{"papers": [{"id": 1, "importance": 5, "tags": [], "why": "no tags"}]}`,
		`{"papers": [{"id": 1, "importance": 5, "tags": ["a"], "why": " "}]}`,
		"Sorry, I can't help with that.",
	} {
		if got := parseRatings(content, 1, ""); len(got) != 0 {
			t.Errorf("ParseRatings(%q) = %v, want nothing", content, got)
		}
	}
}

func TestReadsTheScreeningPicksInOrder(t *testing.T) {
	cases := map[string][]int{
		`{"ids": []}`:                           nil,
		"[]":                                    nil,
		`{"ids": [3, 1, 3, 9]}`:                 {3, 1},
		"Sure!\n```json\n[\"2\", \"[1]\"]\n```": {2, 1},
		`{"ids": [2, 3, 1`:                      {2, 3},
		`{"most_relevant": [{"id": 1}]}`:        {1},
		`{"ids": [-1, 1.5, "2.5", "#3", 2]}`:    {2},
		`{"ids": [-1, 1.5, 3, 2`:                {3},
		`{"rejected": [1, 2], "ids": [3, 2`:     {3},
		`[2, 3, 1`:                              {2, 3},
		`Picks: ["2", "1", "3`:                  {2, 1},
		`{"ids": [1, 2,`:                        {1, 2},
		`{"debug": {"ids": [1]}, "ids": [3, 2`:  {3},
		`{"ids": [1, 2x, 3, 2`:                  {1},
		`{"ids": [], "note": "cut`:              nil,
	}
	for content, want := range cases {
		if got, ok := ParseSelection(content, 3); !ok || !slices.Equal(got, want) {
			t.Errorf("ParseSelection(%q) = %v, %v, want %v", content, got, ok, want)
		}
	}
}

func TestAScreeningReplyWithoutAListIsNoSelection(t *testing.T) {
	for _, content := range []string{
		"None of these fit.",
		`{"ids": [`,
		`{"ids": [3`,
		`{"ids": ["paper three", "the second"]}`,
		`{"answer": "3 and 1"}`,
		`{"ids": null}`,
		`{"ids": null, "rejected": [1, 2]}`,
		`{"ids": "1, 2", "maybe": [3]}`,
		`{"rejected": [1, 2, 3`,
		`{"note": "[checking]", "debug": {"ids": [2, 3`,
		`{"ids": null, "debug": {"ids": [2, 3`,
		`{"ids": [2x, 3, 1`,
	} {
		if got, ok := ParseSelection(content, 3); ok {
			t.Errorf("ParseSelection(%q) = %v, ok; want not ok", content, got)
		}
	}
}
