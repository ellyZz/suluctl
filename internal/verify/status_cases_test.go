package verify

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// The Sulu server runs the same cases, so the two cannot give one requirement different statuses.
func TestSharedStatusCases(t *testing.T) {
	data, err := os.ReadFile("testdata/spec-status-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name   string
			Tests  [][]string
			Status string
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	if len(shared.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var markers []Marker
			var tests []Test
			for i, results := range c.Tests {
				file := fmt.Sprintf("tests/test_%d.py", i)
				markers = append(markers, Marker{File: file, Line: 1, Spec: "s", Requirement: "R"})
				for _, status := range results {
					tests = append(tests, Test{Name: file, Locators: []string{file}, Status: status})
				}
			}
			spec := Compute([]Spec{{ID: "s", Requirements: []string{"R"}}}, markers, tests).Specs[0]
			if got := spec.Requirements[0].Status; got != c.Status {
				t.Errorf("requirement: got %s, want %s", got, c.Status)
			}
			if spec.Status != c.Status {
				t.Errorf("spec: got %s, want %s", spec.Status, c.Status)
			}
		})
	}
}
