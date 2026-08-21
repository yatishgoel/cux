package wrapper

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// resumeCase is one row of testdata/resume-cases.json.
//
// The file is the contract between the two halves of the resume split
// (#62): this package asserts what the policy does with a given seam
// answer, and internal/providers/claude asserts that Claude's grammar
// produces that answer for the same argv. Neither half means anything
// alone — a policy table alone asserts a grammar fact nobody verified,
// and a grammar table alone asserts an answer nobody consumes.
//
// Sharing the argvs through a file rather than duplicating them is what
// keeps that pairing honest: a case added on one side fails on the
// other until it is handled there too.
type resumeCase struct {
	Name string   `json:"name"`
	Argv []string `json:"argv"`
	Seam struct {
		Names  bool   `json:"names"`
		Named  string `json:"named"`
		Usable bool   `json:"usable"`
	} `json:"seam"`
}

func loadResumeCases(t *testing.T) []resumeCase {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		p := filepath.Join(dir, "testdata", "resume-cases.json")
		if b, err := os.ReadFile(p); err == nil {
			var f struct {
				Cases []resumeCase `json:"cases"`
			}
			if err := json.Unmarshal(b, &f); err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			if len(f.Cases) == 0 {
				t.Fatalf("%s: no cases; the pairing would pass vacuously", p)
			}
			return f.Cases
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("could not find testdata/resume-cases.json above the working directory")
	return nil
}
