package catalog_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
)

// examples is the contract's example catalog, which both server and client test against.
var examples = os.DirFS("../../../docs/examples")

func TestTheContractExamplesAreValid(t *testing.T) {
	if err := catalog.Validate(examples); err != nil {
		t.Fatal(err)
	}
}

// conformance is the contract's shared corpus: one v1 catalog per case, and cases.json saying
// whether the server's validator accepts or rejects each one, and for a rejection the error that
// names the rule it breaks. The client's tests read it too.
const conformance = "../../../docs/examples/conformance"

func TestTheValidatorJudgesEveryConformanceCaseAsTheCorpusSays(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(conformance, "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string]struct {
		Server string `json:"server"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("cases.json lists no cases")
	}
	entries, err := os.ReadDir(conformance)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if names := slices.Sorted(maps.Keys(cases)); !slices.Equal(dirs, names) {
		t.Fatalf("case directories %v, cases.json %v; want one entry per directory", dirs, names)
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := catalog.Validate(os.DirFS(filepath.Join(conformance, name)))
			switch c.Server {
			case "accept":
				if err != nil {
					t.Errorf("Validate = %v, want the catalog accepted", err)
				}
			case "reject":
				// A rejection for another reason, such as a missing fixture, does not show the rule holds.
				if c.Error == "" {
					t.Fatal("a rejected case needs the error that names its rule")
				}
				if err == nil || !strings.Contains(err.Error(), c.Error) {
					t.Errorf("Validate = %v, want it rejected with %q", err, c.Error)
				}
			default:
				t.Errorf("server expectation %q is neither accept nor reject", c.Server)
			}
		})
	}
}

func TestCleanMendsWhatItCanAndRejectsAPaperWithoutAWebURL(t *testing.T) {
	ftp := "ftp://example.org/x.pdf"
	c := catalog.Candidate{
		ID: "arxiv:2611.00001", Source: "arxiv", Title: " A\ttitle ", Authors: []string{" Ada  Lovelace ", " "},
		Published: "2026-11-27", URL: "https://arxiv.org/abs/2611.00001", PDFURL: &ftp,
	}
	got, err := c.Clean()
	if err != nil || got.Title != "A title" || len(got.Authors) != 1 || got.Authors[0] != "Ada Lovelace" || got.PDFURL != nil {
		t.Errorf("Clean = %+v, %v; want the title and authors collapsed and the FTP link gone", got, err)
	}

	c.URL = "arxiv.org/abs/2611.00001"
	if _, err := c.Clean(); err == nil {
		t.Error("Clean kept a paper whose url is not an http(s) URL")
	}
}
