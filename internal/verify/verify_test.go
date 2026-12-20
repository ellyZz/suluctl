package verify

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func write(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseSpecs(t *testing.T) {
	root := t.TempDir()
	write(t, root, "identity/user-auth/spec.md", "# x\n### Requirement: Login\n```\n### Requirement: In a code block\n```\n###  Requirement: not a heading\n### Requirement:  Password reset \n#### Scenario: s\n")
	write(t, root, "tags/spec.md", "### Requirement: Create\n")
	write(t, root, "tags/notes.md", "### Requirement: Ignored file\n")
	// A symlinked spec.md is not a spec: it could point at any file on the machine.
	secret := write(t, t.TempDir(), "id_rsa", "### Requirement: Leaked\n")
	if err := os.MkdirAll(filepath.Join(root, "evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "evil", "spec.md")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	got, err := ParseSpecs(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []Spec{{ID: "identity/user-auth", Requirements: []string{"Login", "Password reset"}}, {ID: "tags", Requirements: []string{"Create"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestParseSpecBodiesAndScenarios(t *testing.T) {
	got := ParseSpec("# tags\n\n## Requirements\n\n### Requirement: Create\nA tag SHALL have a name.\n\n#### Scenario: Valid\n- **WHEN** x\n- **THEN** y\n\n#### Scenario: Duplicate\n- **WHEN** z\n\n### Requirement: Delete\nGone.\n\n## Notes\nnot part of Delete\n")
	want := []SpecRequirement{
		{Name: "Create", Body: "A tag SHALL have a name.", Scenarios: []SpecScenario{{"Valid", "- **WHEN** x\n- **THEN** y"}, {"Duplicate", "- **WHEN** z"}}},
		{Name: "Delete", Body: "Gone."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestScanMarkers(t *testing.T) {
	root := t.TempDir()
	write(t, root, "src/test/java/com/x/AuthTest.java", "// @spec user-auth\n/* @spec user-auth#Password reset */\nclass AuthTest {}\n")
	write(t, root, "tests/test_tags.py", "# @spec tags#Create\n")
	write(t, root, "README.md", "use @spec user-auth in a test\n") // not a source file
	write(t, root, "node_modules/x/a.js", "// @spec user-auth\n")  // skipped dir
	write(t, root, ".hidden/a.py", "# @spec user-auth\n")          // dot dir
	got, err := ScanMarkers(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []Marker{
		{File: "src/test/java/com/x/AuthTest.java", Line: 1, Spec: "user-auth"},
		{File: "src/test/java/com/x/AuthTest.java", Line: 2, Spec: "user-auth", Requirement: "Password reset"},
		{File: "tests/test_tags.py", Line: 1, Spec: "tags", Requirement: "Create"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestParseReports(t *testing.T) {
	root := t.TempDir()
	junit := write(t, root, "TEST-a.xml", `<testsuites><testsuite>
	  <testcase classname="com.x.AuthTest" name="logsIn"/>
	  <testcase classname="com.x.AuthTest" name="rejects"><failure/></testcase>
	  <testcase classname="tests.test_tags" name="test_create" file="tests/test_tags.py"><skipped/></testcase>
	  <testcase classname="com.x.AuthTest" name="boom"><error/></testcase>
	</testsuite></testsuites>`)
	first := write(t, root, "1-result.json", `{"name":"t","fullName":"tests.test_tags#test_create","status":"failed","stop":1,"historyId":"h"}`)
	retry := write(t, root, "2-result.json", `{"name":"t","fullName":"tests.test_tags#test_create","status":"passed","stop":2,"historyId":"h","labels":[{"name":"package","value":"tests.test_tags"}]}`)
	broken := write(t, root, "3-result.json", `{"name":"b","fullName":"tests/auth.spec.ts#b","status":"broken","stop":1,"historyId":"b"}`)
	other := write(t, root, "pom.xml", `<project/>`)
	notes := write(t, root, "notes.txt", "x")

	got, err := ParseReports([]string{junit, first, retry, broken, other, notes})
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, tc := range got {
		statuses[tc.Name] = tc.Status
	}
	want := map[string]string{
		"com.x.AuthTest.logsIn": "passed", "com.x.AuthTest.rejects": "failed", "com.x.AuthTest.boom": "broken",
		"tests.test_tags.test_create": "skipped",
		"tests.test_tags#test_create": "passed", // the retry, not the first attempt
		"tests/auth.spec.ts#b":        "broken",
	}
	if !reflect.DeepEqual(statuses, want) {
		t.Fatalf("got %v", statuses)
	}
}

func TestOverlap(t *testing.T) {
	cases := []struct {
		file, locator string
		want          int
	}{
		{"src/test/java/com/x/AuthTest.java", "com.x.AuthTest", 3},        // JUnit 5
		{"src/test/java/com/x/AuthTest.java", "com.x.AuthTest$Nested", 3}, // nested class
		{"tests/test_auth.py", "tests.test_auth.TestLogin", 2},            // pytest classname
		{"tests/test_auth.py", "tests/test_auth.py", 2},                   // pytest file attribute
		{"e2e/tests/auth.spec.ts", "auth.spec.ts", 2},                     // Playwright JUnit classname
		{"e2e/tests/auth.spec.ts", "tests/auth.spec.ts", 3},               // Playwright allure fullName
		{"Tests/AuthTests.cs", "My.Namespace.AuthTests", 1},               // xUnit: namespace is not a path
		{"src/test/java/com/x/AuthTest.java", "com.x.AuthTestHelper", 0},  // a different class
		{"src/test/java/com/x/AuthTest.java", "", 0},
		{"tests/pet-create.spec.ts", "pet-update.spec.ts:45:1", 0},                 // another spec file: ".spec" alone is not a match
		{"tests/pet-create.spec.ts", "pet-create.spec.ts:28:1", 2},                 // Playwright allure fullName with line:column
		{"tests/pet-create.spec.ts", "my-project.pet-create.spec.ts", 2},           // Playwright allure package label
		{"src/test/java/petstore/PetTests.java", "petstore.PetTests.createPet", 2}, // allure-junit5 fullName ends in the method
	}
	for _, c := range cases {
		if got := overlap(segments(c.file), segments(c.locator), len(segments(filepath.Base(c.file)))); got != c.want {
			t.Errorf("overlap(%q, %q) = %d, want %d", c.file, c.locator, got, c.want)
		}
	}
}

func TestCompute(t *testing.T) {
	specs := []Spec{
		{ID: "user-auth", Requirements: []string{"Login", "Password reset"}},
		{ID: "tags", Requirements: []string{"Create"}},
		{ID: "billing", Requirements: []string{"Invoice"}},
		{ID: "search", Requirements: []string{"Query"}},
	}
	markers := []Marker{
		{File: "src/test/java/com/x/AuthTest.java", Line: 1, Spec: "user-auth"},
		{File: "src/test/java/com/x/ResetTest.java", Line: 1, Spec: "user-auth", Requirement: "password  RESET"}, // case and spacing differ
		{File: "tests/test_tags.py", Line: 1, Spec: "tags"},
		{File: "tests/test_tags.py", Line: 2, Spec: "tags", Requirement: "Create"}, // same file twice: counted once
		{File: "tests/test_search.py", Line: 1, Spec: "search"},                    // only a skipped test
		{File: "tests/test_gone.py", Line: 3, Spec: "user-atuh"},                   // unknown spec
		{File: "tests/test_gone.py", Line: 4, Spec: "tags", Requirement: "Rename"}, // unknown requirement
	}
	tests := []Test{
		{Name: "AuthTest.logsIn", Locators: []string{"", "com.x.AuthTest"}, Status: "passed"},
		{Name: "ResetTest.resets", Locators: []string{"", "com.x.ResetTest"}, Status: "failed"},
		{Name: "test_create", Locators: []string{"tests/test_tags.py", "tests.test_tags"}, Status: "passed"},
		{Name: "test_query", Locators: []string{"tests/test_search.py"}, Status: "skipped"},
		{Name: "unrelated", Locators: []string{"com.x.OtherTest"}, Status: "failed"},
	}
	res := Compute(specs, markers, tests)

	status := map[string]string{}
	for _, s := range res.Specs {
		status[s.ID] = s.Status
		for _, r := range s.Requirements {
			status[s.ID+"#"+r.Name] = r.Status
		}
	}
	want := map[string]string{
		"user-auth": Failing, "user-auth#Login": Unverified, "user-auth#Password reset": Failing,
		"tags": Unverified, "tags#Create": Passing, // test_gone.py names tags and did not run
		"billing": Unverified, "billing#Invoice": Unverified,
		"search": Unverified, "search#Query": Unverified, // a skipped test proves nothing
	}
	if !reflect.DeepEqual(status, want) {
		t.Errorf("statuses: got %v", status)
	}
	if res.SpecCounts != (Counts{Failing: 1, Unverified: 3}) || res.RequirementCount != (Counts{Passing: 1, Failing: 1, Unverified: 3}) {
		t.Errorf("counts: specs %+v requirements %+v", res.SpecCounts, res.RequirementCount)
	}
	for _, s := range res.Specs {
		if s.ID == "tags" && s.Tests != 1 {
			t.Errorf("tags: a file with two markers counted its test %d times", s.Tests)
		}
		if s.ID == "search" && !reflect.DeepEqual(s.SkippedTests, []string{"test_query"}) {
			t.Errorf("search skipped tests: %v", s.SkippedTests)
		}
		if s.ID == "user-auth" && !reflect.DeepEqual(s.FailedTests, []string{"ResetTest.resets"}) {
			t.Errorf("user-auth failed tests: %v", s.FailedTests)
		}
	}
	if len(res.MarkerErrors) != 2 || !strings.Contains(res.MarkerErrors[0], `tests/test_gone.py:3: unknown spec "user-atuh"`) || !strings.Contains(res.MarkerErrors[1], `unknown requirement "Rename"`) {
		t.Errorf("marker errors: %v", res.MarkerErrors)
	}
	if !reflect.DeepEqual(res.UnmatchedFiles, []string{"tests/test_gone.py"}) {
		t.Errorf("unmatched: %v", res.UnmatchedFiles)
	}
	if !res.Failed(false) {
		t.Error("gate should fail")
	}

	clean := Compute(specs[1:2], markers[2:4], tests[2:3])
	if clean.Failed(false) || clean.Failed(true) {
		t.Errorf("all-passing project must pass both gates: %+v", clean)
	}
	partial := Compute(specs[1:3], markers[2:4], tests[2:3])
	if partial.Failed(false) || !partial.Failed(true) {
		t.Error("an unverified spec fails only the strict gate")
	}
}
