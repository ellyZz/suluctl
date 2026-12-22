package upload

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ellyZz/suluctl/internal/api"
	"github.com/ellyZz/suluctl/internal/scan"
)

func TestOutcomesTellEqualNamesApart(t *testing.T) {
	batch := []scan.FileState{{Name: "a/shot.png"}, {Name: "b/shot.png"}, {Name: "r-result.json"}}
	var o Outcomes
	again := o.Add(batch, []api.FileResult{
		{FileName: "shot.png", Status: "PENDING_LINK"},
		{FileName: "shot.png", Status: "FAILED", Error: "INTERNAL_ERROR: x"},
		{FileName: "r-result.json", Status: "FAILED", Error: "MALFORMED_JSON: x"},
	})
	if len(again) != 1 || again[0].Name != "b/shot.png" {
		t.Errorf("only the file the server failed to store is worth sending again, got %+v", again)
	}
	o.Add(again, []api.FileResult{{FileName: "shot.png", Status: "PARSED"}})
	want := []api.FileResult{
		{FileName: "a/shot.png", Status: "PENDING_LINK"},
		{FileName: "b/shot.png", Status: "PARSED"},
		{FileName: "r-result.json", Status: "FAILED", Error: "MALFORMED_JSON: x"},
	}
	if got := o.Rows(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

func TestOutcomesOfZipEntries(t *testing.T) {
	zip := []scan.FileState{{Name: "all.zip"}}
	var o Outcomes
	again := o.Add(zip, []api.FileResult{
		{FileName: "1-result.json", Status: "PARSED"},
		{FileName: "2-result.json", Status: "FAILED", Error: "NOT_STORED: x"},
	})
	if len(again) != 1 {
		t.Fatalf("the archive must be sent again, got %+v", again)
	}
	if got := o.Rows(); len(got) != 2 || got[1].FileName != "all.zip!2-result.json" {
		t.Errorf("got %+v", got)
	}
}

func TestOutcomesUnansweredFile(t *testing.T) {
	unreadable := filepath.Join(t.TempDir(), "x-result.json")
	if err := os.WriteFile(unreadable, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var o Outcomes
	o.Add([]scan.FileState{{Name: "gone.json", Path: "/nonexistent/gone.json"}, {Name: "x-result.json", Path: unreadable}}, nil)
	if got := o.Rows(); len(got) != 1 || got[0].FileName != "x-result.json" || got[0].Status != "FAILED" {
		t.Errorf("an existing file without an answer is a failure, a vanished one is not: %+v", got)
	}
}

func TestZipGoesAlone(t *testing.T) {
	b := Batches([]scan.FileState{{Path: "a.xml"}, {Path: "b.ZIP"}, {Path: "c.xml"}})
	if len(b) != 3 {
		t.Errorf("got %v", lens(b))
	}
}

func TestSettleResolvesPendingAttachments(t *testing.T) {
	rows := []api.FileResult{{FileName: "a/1.png", Status: "PENDING_LINK"}, {FileName: "2.png", Status: "PENDING_LINK"}}
	got := Settle(rows, []api.FileResult{{FileName: "1.png", Kind: "ALLURE_ATTACHMENT", Status: "UNLINKED"}})
	if got[0].Status != "UNLINKED" || got[1].Status != "PENDING_LINK" {
		t.Errorf("got %+v", got)
	}
}
