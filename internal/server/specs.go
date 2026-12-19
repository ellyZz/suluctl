package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ellyZz/suluctl/internal/verify"
)

func normalizeName(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// syncSpecs mirrors a repository's spec documents into the project, keyed by
// path. When the request carries links (the repository's markers), they
// replace every link of the project: the repository owns them.
func (d data) syncSpecs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Documents []struct {
			Path, Title, Content string
		} `json:"documents"`
		Revision *string `json:"revision"`
		Prune    bool    `json:"prune"`
		Links    *[]struct {
			Path        string   `json:"path"`
			Requirement string   `json:"requirement"`
			TestIDs     []string `json:"testIds"`
		} `json:"links"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, r, http.StatusBadRequest, "malformed JSON")
		return
	}
	if len(req.Documents) == 0 {
		fail(w, r, http.StatusBadRequest, "documents must not be empty")
		return
	}
	projectID := pathID(r)
	tx, err := d.db.Begin()
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM projects WHERE id = ?`, projectID).Scan(&exists); err != nil || exists == 0 {
		fail(w, r, http.StatusNotFound, "Project not found")
		return
	}
	var linksBefore int
	tx.QueryRow(`SELECT COUNT(*) FROM spec_links l JOIN spec_documents s ON s.id = l.document_id WHERE s.project_id = ?`, projectID).Scan(&linksBefore)

	result := obj{"created": 0, "updated": 0, "unchanged": 0, "pruned": 0, "removedLinks": 0}
	ts := now()
	kept := []any{projectID}
	for _, doc := range req.Documents {
		if strings.TrimSpace(doc.Path) == "" {
			fail(w, r, http.StatusBadRequest, "every document needs a path")
			return
		}
		title := doc.Title
		if strings.TrimSpace(title) == "" {
			title = doc.Path
		}
		kept = append(kept, doc.Path)
		var id int64
		var oldTitle, oldContent string
		err := tx.QueryRow(`SELECT id, title, content FROM spec_documents WHERE project_id = ? AND path = ?`, projectID, doc.Path).Scan(&id, &oldTitle, &oldContent)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			res, err := tx.Exec(`INSERT INTO spec_documents (project_id, path, title, content, revision, created_at, updated_at, synced_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, projectID, doc.Path, title, doc.Content, req.Revision, ts, ts, ts)
			if err != nil {
				serverError(w, r, err)
				return
			}
			id, _ = res.LastInsertId()
			result["created"] = result["created"].(int) + 1
		case err != nil:
			serverError(w, r, err)
			return
		case oldTitle == title && oldContent == doc.Content:
			tx.Exec(`UPDATE spec_documents SET revision = ?, synced_at = ? WHERE id = ?`, req.Revision, ts, id)
			result["unchanged"] = result["unchanged"].(int) + 1
			continue
		default:
			if _, err := tx.Exec(`UPDATE spec_documents SET title = ?, content = ?, revision = ?, updated_at = ?, synced_at = ? WHERE id = ?`,
				title, doc.Content, req.Revision, ts, ts, id); err != nil {
				serverError(w, r, err)
				return
			}
			result["updated"] = result["updated"].(int) + 1
		}
		if err := replaceRequirements(tx, id, verify.ParseSpec(doc.Content)); err != nil {
			serverError(w, r, err)
			return
		}
	}
	if req.Prune {
		res, err := tx.Exec(`DELETE FROM spec_documents WHERE project_id = ? AND path NOT IN (`+strings.TrimSuffix(strings.Repeat("?,", len(kept)-1), ",")+`)`, kept...)
		if err != nil {
			serverError(w, r, err)
			return
		}
		n, _ := res.RowsAffected()
		result["pruned"] = int(n)
	}
	// A link to a requirement that no longer exists cannot be shown or counted.
	if _, err := tx.Exec(`DELETE FROM spec_links WHERE requirement <> '' AND NOT EXISTS (
		SELECT 1 FROM spec_requirements q WHERE q.document_id = spec_links.document_id AND lower(q.name) = lower(spec_links.requirement))`); err != nil {
		serverError(w, r, err)
		return
	}

	if req.Links != nil {
		if _, err := tx.Exec(`DELETE FROM spec_links WHERE document_id IN (SELECT id FROM spec_documents WHERE project_id = ?)`, projectID); err != nil {
			serverError(w, r, err)
			return
		}
		for _, l := range *req.Links {
			var docID int64
			if err := tx.QueryRow(`SELECT id FROM spec_documents WHERE project_id = ? AND path = ?`, projectID, l.Path).Scan(&docID); err != nil {
				fail(w, r, http.StatusUnprocessableEntity, fmt.Sprintf("link names an unknown specification %q", l.Path))
				return
			}
			name := ""
			if l.Requirement != "" {
				rows, err := tx.Query(`SELECT name FROM spec_requirements WHERE document_id = ?`, docID)
				if err != nil {
					serverError(w, r, err)
					return
				}
				for rows.Next() {
					var candidate string
					rows.Scan(&candidate)
					if normalizeName(candidate) == normalizeName(l.Requirement) {
						name = candidate
					}
				}
				rows.Close()
				if name == "" {
					fail(w, r, http.StatusUnprocessableEntity, fmt.Sprintf("link names an unknown requirement %q of %q", l.Requirement, l.Path))
					return
				}
			}
			for _, testID := range l.TestIDs {
				if _, err := tx.Exec(`INSERT INTO spec_links (document_id, requirement, test_id) VALUES (?, ?, ?)
					ON CONFLICT DO NOTHING`, docID, name, testID); err != nil {
					serverError(w, r, err)
					return
				}
			}
		}
	}
	var linksAfter int
	tx.QueryRow(`SELECT COUNT(*) FROM spec_links l JOIN spec_documents s ON s.id = l.document_id WHERE s.project_id = ?`, projectID).Scan(&linksAfter)
	if req.Links == nil {
		result["removedLinks"] = linksBefore - linksAfter
	}
	if err := tx.Commit(); err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func replaceRequirements(tx *sql.Tx, docID int64, reqs []verify.SpecRequirement) error {
	if _, err := tx.Exec(`DELETE FROM spec_requirements WHERE document_id = ?`, docID); err != nil {
		return err
	}
	for i, req := range reqs {
		res, err := tx.Exec(`INSERT INTO spec_requirements (document_id, ordinal, name, body) VALUES (?, ?, ?, ?)`, docID, i, req.Name, req.Body)
		if err != nil {
			return err
		}
		reqID, _ := res.LastInsertId()
		for j, sc := range req.Scenarios {
			if _, err := tx.Exec(`INSERT INTO spec_scenarios (requirement_id, ordinal, name, body) VALUES (?, ?, ?, ?)`, reqID, j, sc.Name, sc.Body); err != nil {
				return err
			}
		}
	}
	return nil
}

// evidence is one link resolved to a test: its case (if the test has ever
// been reported) and that case's latest result in a finished launch.
type evidence struct {
	linkID, caseID int64
	requirement    string
	testID         string
	displayID      any
	name           string
	status         string // PASSED..., or "" when never reported
}

// documentEvidence loads every link of the given documents with its test's latest status.
func (d data) documentEvidence(where string, arg any) (map[int64][]evidence, error) {
	rows, err := d.db.Query(`SELECT l.document_id, l.id, l.requirement, l.test_id, c.id, c.number, p.key, c.name,
		(SELECT r.status FROM test_results r JOIN launches la ON la.id = r.launch_id
		 WHERE r.test_case_id = c.id AND la.ended_at IS NOT NULL ORDER BY r.id DESC LIMIT 1)
		FROM spec_links l JOIN spec_documents s ON s.id = l.document_id JOIN projects p ON p.id = s.project_id
		LEFT JOIN test_cases c ON c.project_id = s.project_id AND c.test_id = l.test_id
		WHERE `+where+` ORDER BY l.id`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]evidence{}
	for rows.Next() {
		var docID int64
		var e evidence
		var caseID, number sql.Null[int64]
		var key string
		var name, status sql.Null[string]
		if err := rows.Scan(&docID, &e.linkID, &e.requirement, &e.testID, &caseID, &number, &key, &name, &status); err != nil {
			return nil, err
		}
		e.name = e.testID
		if caseID.Valid {
			e.caseID, e.name, e.displayID = caseID.V, name.V, fmt.Sprintf("%s-%d", key, number.V)
		}
		e.status = status.V
		out[docID] = append(out[docID], e)
	}
	return out, rows.Err()
}

// verification applies the one shared rule (verify.StatusOf) to stored evidence.
func verification(ev []evidence) (status string, tests []verify.Test) {
	for _, e := range ev {
		tests = append(tests, verify.Test{Name: e.name, Status: cmpOrText(strings.ToLower(e.status), "unknown")})
	}
	status, _, _ = verify.StatusOf(tests)
	return status, tests
}

func cmpOrText(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

type requirementRow struct {
	id         int64
	name, body string
	scenarios  []obj
}

func (d data) requirements(docID int64) ([]requirementRow, error) {
	rows, err := d.db.Query(`SELECT q.id, q.name, q.body, s.id, s.name, s.body
		FROM spec_requirements q LEFT JOIN spec_scenarios s ON s.requirement_id = q.id
		WHERE q.document_id = ? ORDER BY q.ordinal, s.ordinal`, docID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []requirementRow
	for rows.Next() {
		var q requirementRow
		var sid sql.Null[int64]
		var sname, sbody sql.Null[string]
		if err := rows.Scan(&q.id, &q.name, &q.body, &sid, &sname, &sbody); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].id != q.id {
			out = append(out, q)
		}
		if sid.Valid {
			// Markers never point at a scenario, so a scenario has no links of its own.
			last := &out[len(out)-1]
			last.scenarios = append(last.scenarios, obj{"id": sid.V, "name": sname.V, "body": sbody.V,
				"coverage": "UNCOVERED", "verification": "UNVERIFIED", "links": []any{}})
		}
	}
	return out, rows.Err()
}

// requirementsJSON renders a document's requirements with the real server's
// coverage rule: a requirement is COVERED only when every scenario has its own
// link; a link to the requirement alone makes it PARTIAL.
func requirementsJSON(reqs []requirementRow, ev []evidence) (list []obj, summary obj) {
	counts := map[string]int{}
	list = []obj{}
	for _, q := range reqs {
		var own []evidence
		for _, e := range ev {
			if e.requirement != "" && normalizeName(e.requirement) == normalizeName(q.name) {
				own = append(own, e)
			}
		}
		coverage := "UNCOVERED"
		if len(own) > 0 {
			coverage = "PARTIAL"
			if len(q.scenarios) == 0 {
				coverage = "COVERED"
			}
		}
		status, _ := verification(own)
		links := []obj{}
		for _, e := range own {
			var latest, caseID any
			if e.status != "" {
				latest = e.status
			}
			if e.caseID != 0 {
				caseID = e.caseID
			}
			links = append(links, obj{"id": e.linkID, "testCaseId": caseID, "testCaseDisplayId": e.displayID,
				"testCaseName": e.name, "latestStatus": latest, "needsReview": false})
		}
		scenarios := q.scenarios
		if scenarios == nil {
			scenarios = []obj{}
		}
		counts[coverage]++
		counts[status]++
		list = append(list, obj{"id": q.id, "name": q.name, "body": q.body, "coverage": coverage,
			"verification": strings.ToUpper(status), "links": links, "scenarios": scenarios})
	}
	return list, obj{"requirements": len(reqs), "covered": counts["COVERED"], "partial": counts["PARTIAL"], "uncovered": counts["UNCOVERED"],
		"passing": counts[verify.Passing], "failing": counts[verify.Failing], "unverified": counts[verify.Unverified], "needsReview": 0}
}

type document struct {
	id, projectID                         int64
	path, title, content                  string
	revision                              sql.Null[string]
	created, updated, synced, projectName string
}

func (d data) documents(where string, arg any) ([]document, error) {
	rows, err := d.db.Query(`SELECT s.id, s.project_id, s.path, s.title, s.content, s.revision, s.created_at, s.updated_at, s.synced_at
		FROM spec_documents s WHERE `+where+` ORDER BY s.path`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []document
	for rows.Next() {
		var x document
		if err := rows.Scan(&x.id, &x.projectID, &x.path, &x.title, &x.content, &x.revision, &x.created, &x.updated, &x.synced); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (d data) listSpecs(w http.ResponseWriter, r *http.Request) {
	docs, err := d.documents(`s.project_id = ?`, pathID(r))
	if err == nil {
		var ev map[int64][]evidence
		if ev, err = d.documentEvidence(`s.project_id = ?`, pathID(r)); err == nil {
			out := []obj{}
			for _, doc := range docs {
				var reqs []requirementRow
				if reqs, err = d.requirements(doc.id); err != nil {
					break
				}
				_, summary := requirementsJSON(reqs, ev[doc.id])
				out = append(out, obj{"id": doc.id, "projectId": doc.projectID, "title": doc.title, "path": doc.path,
					"origin": "SYNCED", "summary": summary, "updatedAt": doc.updated, "lastSyncedAt": doc.synced})
			}
			if err == nil {
				writeJSON(w, http.StatusOK, out)
				return
			}
		}
	}
	serverError(w, r, err)
}

func (d data) getSpec(w http.ResponseWriter, r *http.Request) {
	docs, err := d.documents(`s.id = ?`, pathID(r))
	if err != nil {
		serverError(w, r, err)
		return
	}
	if len(docs) == 0 {
		fail(w, r, http.StatusNotFound, "Specification not found")
		return
	}
	doc := docs[0]
	reqs, err := d.requirements(doc.id)
	if err != nil {
		serverError(w, r, err)
		return
	}
	ev, err := d.documentEvidence(`s.id = ?`, doc.id)
	if err != nil {
		serverError(w, r, err)
		return
	}
	list, summary := requirementsJSON(reqs, ev[doc.id])
	writeJSON(w, http.StatusOK, obj{"id": doc.id, "projectId": doc.projectID, "title": doc.title, "path": doc.path,
		"origin": "SYNCED", "content": doc.content, "sourceRevision": nullable(doc.revision), "removedLinks": nil,
		"createdAt": doc.created, "updatedAt": doc.updated, "lastSyncedAt": doc.synced,
		"summary": summary, "requirements": list})
}

// overview is the project's answer to "does it do what its specs say": the
// same statuses `suluctl verify` computes, from stored evidence, plus the
// health of the latest launch against the one before it.
func (d data) overview(w http.ResponseWriter, r *http.Request) {
	projectID := pathID(r)
	docs, err := d.documents(`s.project_id = ?`, projectID)
	if err != nil {
		serverError(w, r, err)
		return
	}
	ev, err := d.documentEvidence(`s.project_id = ?`, projectID)
	if err != nil {
		serverError(w, r, err)
		return
	}
	specs := []obj{}
	var specCounts, reqCounts verify.Counts
	for _, doc := range docs {
		reqs, err := d.requirements(doc.id)
		if err != nil {
			serverError(w, r, err)
			return
		}
		// Every test linked to the document counts once, whether a marker named
		// the spec, one of its requirements, or both.
		var all []evidence
		seen := map[string]bool{}
		for _, e := range ev[doc.id] {
			if !seen[e.testID] {
				seen[e.testID] = true
				all = append(all, e)
			}
		}
		status, tests := verification(all)
		_, failed, skipped := verify.StatusOf(tests)
		specCounts.Add(status)
		items := []obj{}
		requirementLevel := false
		for _, q := range reqs {
			var own []evidence
			for _, e := range ev[doc.id] {
				if e.requirement != "" && normalizeName(e.requirement) == normalizeName(q.name) {
					own = append(own, e)
				}
			}
			requirementLevel = requirementLevel || len(own) > 0
			qStatus, qTests := verification(own)
			_, qFailed, _ := verify.StatusOf(qTests)
			reqCounts.Add(qStatus)
			items = append(items, obj{"id": q.id, "name": q.name, "status": qStatus, "tests": len(own), "failedTests": orEmpty(qFailed)})
		}
		specs = append(specs, obj{"id": doc.id, "path": doc.path, "title": doc.title, "status": status, "tests": len(tests),
			"failedTests": orEmpty(failed), "skippedTests": orEmpty(skipped), "requirementMarkers": requirementLevel, "requirements": items})
	}

	latest, previous, err := d.lastTwoLaunches(projectID)
	if err != nil {
		serverError(w, r, err)
		return
	}
	changes := obj{"newlyFailing": []obj{}, "fixed": []obj{}}
	if latest != nil && previous != nil {
		rows, err := d.db.Query(`SELECT c.id, c.name, p.key, c.number, a.status, b.status
			FROM test_results a JOIN test_results b ON b.test_case_id = a.test_case_id AND b.launch_id = ?
			JOIN test_cases c ON c.id = a.test_case_id JOIN projects p ON p.id = c.project_id
			WHERE a.launch_id = ? ORDER BY c.number`, previous["id"], latest["id"])
		if err != nil {
			serverError(w, r, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var id, number int64
			var name, key, now, before string
			if err := rows.Scan(&id, &name, &key, &number, &now, &before); err != nil {
				serverError(w, r, err)
				return
			}
			bad := func(s string) bool { return s == "FAILED" || s == "BROKEN" }
			item := obj{"testCaseId": id, "name": name, "displayId": fmt.Sprintf("%s-%d", key, number)}
			switch {
			case bad(now) && before == "PASSED":
				changes["newlyFailing"] = append(changes["newlyFailing"].([]obj), item)
			case now == "PASSED" && bad(before):
				changes["fixed"] = append(changes["fixed"].([]obj), item)
			}
		}
	}
	writeJSON(w, http.StatusOK, obj{"specs": specs, "specCounts": specCounts, "requirementCounts": reqCounts,
		"latestLaunch": launchSummary(latest), "previousLaunch": launchSummary(previous), "changes": changes})
}

// launchSummary keeps the fields the real server's overview carries for a launch.
func launchSummary(l obj) any {
	if l == nil {
		return nil
	}
	out := obj{}
	for _, k := range []string{"id", "number", "name", "totalTests", "passedTests", "failedTests", "brokenTests", "skippedTests", "unknownTests"} {
		out[k] = l[k]
	}
	return out
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// lastTwoLaunches returns the two most recent finished launches, nil where there is none.
func (d data) lastTwoLaunches(projectID int64) (latest, previous obj, err error) {
	rows, err := d.db.Query(launchSelect+`WHERE l.project_id = ? AND l.ended_at IS NOT NULL GROUP BY l.id ORDER BY l.id DESC LIMIT 2`, projectID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var found []obj
	for rows.Next() {
		l, err := scanLaunch(rows, true)
		if err != nil {
			return nil, nil, err
		}
		found = append(found, l)
	}
	if len(found) > 0 {
		latest = found[0]
	}
	if len(found) > 1 {
		previous = found[1]
	}
	return latest, previous, rows.Err()
}
