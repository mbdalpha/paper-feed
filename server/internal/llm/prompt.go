package llm

import (
	"fmt"
	"strings"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
)

// Topic is what a prompt says about the topic being rated.
type Topic struct{ Name, Description string }

const abstractChars = 1500

// RatePrompt asks for a rating of every paper. Papers are labeled [1] to [n], and the reply names
// them by that number, which survives any source's id format.
func RatePrompt(t Topic, papers []catalog.Candidate, knownTags []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You rate new research papers for the readers of one topic on a paper feed.\n\nTopic: %s\n%s\n\nHere are today's candidate papers:\n\n", t.Name, t.Description)
	for i, p := range papers {
		fmt.Fprintf(&b, "[%d] %s\n", i+1, p.Title)
		if len(p.Categories) > 0 {
			fmt.Fprintf(&b, "Categories: %s\n", strings.Join(p.Categories, ", "))
		}
		if upvotes := p.Signals["hfUpvotes"]; upvotes > 0 {
			fmt.Fprintf(&b, "Hugging Face upvotes: %d\n", int(upvotes))
		}
		b.WriteString(truncate(p.Abstract, abstractChars))
		b.WriteString("\n\n")
	}
	b.WriteString("Rate every paper.\n" +
		"- importance is an integer from 1 to 10 for how much the paper matters to readers of this topic: " +
		"10 is a paper everyone in the field should read, 5 is solid work that some readers will want, " +
		"1 is off-topic or negligible. Favor a clear new idea, a surprising result or careful experiments " +
		"over incremental gains. It is the same for every reader.\n" +
		"- tags are 1 to 8 short lowercase tags naming the paper's methods and subjects.\n" +
		"- why is one sentence on what is new and why it matters to this topic.\n")
	if len(knownTags) > 0 {
		fmt.Fprintf(&b, "Reuse these existing tags where they fit: %s.\n", strings.Join(knownTags, ", "))
	}
	b.WriteString(`Reply with only JSON: {"papers": [{"id": 1, "importance": 7, "tags": ["first tag", "second tag"], "why": "One sentence."}]}`)
	return b.String()
}

// ScreenPrompt asks which of titles, labeled [1] to [n], best fit the topic.
func ScreenPrompt(t Topic, titles []string, want int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You choose which new research papers deserve a closer look for the readers of one topic on a paper feed.\n\nTopic: %s\n%s\n\nTitles:\n", t.Name, t.Description)
	for i, title := range titles {
		fmt.Fprintf(&b, "[%d] %s\n", i+1, title)
	}
	fmt.Fprintf(&b, "\nPick up to %d titles that best fit the topic, most relevant first, and leave out titles that do not fit it.\n", want)
	b.WriteString(`Reply with only JSON: {"ids": [3, 1]}`)
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
