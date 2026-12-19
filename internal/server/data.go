package server

import (
	"cmp"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ellyZz/suluctl/internal/verify"
)

type data struct {
	db    *sql.DB
	files string // directory for uploaded attachment files
}

func now() string { return time.Now().Format(timeLayout) }

func fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	writeJSON(w, status, obj{"status": status, "error": http.StatusText(status), "message": message, "path": r.URL.Path})
}

// serverError hides the cause from the response: SQL text does not belong in a browser.
func serverError(w http.ResponseWriter, r *http.Request, err error) {
	fmt.Fprintf(logOutput, "%s %s: %v\n", r.Method, r.URL.Path, err)
	fail(w, r, http.StatusInternalServerError, "internal error")
}

func nullable[T any](v sql.Null[T]) any {
	if !v.Valid {
		return nil
	}
	return v.V
}

// --- projects ---

func (d data) projectJSON(id int64, name, key string, description sql.Null[string], created, updated string) obj {
	return obj{"id": id, "name": name, "key": key, "description": nullable(description),
		"workspaceId": workspaceID, "workspaceName": "Local", "workspaceSlug": "local",
		"createdById": 1, "createdByUsername": "local", "createdAt": created, "updatedAt": updated,
		"isPublic": false, "links": []any{}, "testCaseOrgMode": "FOLDER", "ingestCaseCreationMode": "AUTO_CREATE",
		"autoCloseFinishedAfterHours": nil, "stuckInProgressTimeoutHours": nil,
		"defaultMemberRoleId": nil, "defaultMemberRoleName": nil,
		// Permissions drive which buttons the interface shows. The Local edition
		// changes nothing through the interface yet — data arrives from the
		// repository — so it grants none, and no dead button is offered.
		"currentUserCanEdit": false, "currentUserIsAdmin": false, "currentUserPermissions": []string{}}
}

func (d data) listProjects(w http.ResponseWriter, r *http.Request) {
	rows, err := d.db.Query(`SELECT id, name, key, description, created_at, updated_at FROM projects ORDER BY id`)
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	out := []obj{}
	for rows.Next() {
		var id int64
		var name, key, created, updated string
		var description sql.Null[string]
		if err := rows.Scan(&id, &name, &key, &description, &created, &updated); err != nil {
			serverError(w, r, err)
			return
		}
		out = append(out, d.projectJSON(id, name, key, description, created, updated))
	}
	writeJSON(w, http.StatusOK, out)
}

func (d data) createProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string  `json:"name"`
		Key         string  `json:"key"`
		Description *string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, r, http.StatusBadRequest, "malformed JSON")
		return
	}
	req.Name, req.Key = strings.TrimSpace(req.Name), strings.ToUpper(strings.TrimSpace(req.Key))
	var problems []obj
	if req.Name == "" {
		problems = append(problems, obj{"field": "name", "message": "Project name is required"})
	}
	if req.Key == "" {
		problems = append(problems, obj{"field": "key", "message": "Project key is required"})
	}
	if problems != nil {
		writeJSON(w, http.StatusBadRequest, obj{"status": 400, "error": "Validation Failed", "errors": problems, "path": r.URL.Path})
		return
	}
	var description sql.Null[string]
	if req.Description != nil {
		description = sql.Null[string]{V: *req.Description, Valid: true}
	}
	ts := now()
	res, err := d.db.Exec(`INSERT INTO projects (name, key, description, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		req.Name, req.Key, description, ts, ts)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			fail(w, r, http.StatusConflict, fmt.Sprintf("A project with key %q already exists", req.Key))
			return
		}
		serverError(w, r, err)
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, http.StatusCreated, d.projectJSON(id, req.Name, req.Key, description, ts, ts))
}

func (d data) cardStats(w http.ResponseWriter, r *http.Request) {
	rows, err := d.db.Query(`SELECT p.id,
		(SELECT COUNT(*) FROM test_cases c WHERE c.project_id = p.id),
		(SELECT COUNT(*) FROM launches l WHERE l.project_id = p.id)
		FROM projects p ORDER BY p.id`)
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	out := []obj{}
	for rows.Next() {
		var id, cases, launches int64
		if err := rows.Scan(&id, &cases, &launches); err != nil {
			serverError(w, r, err)
			return
		}
		percent := 0
		if cases > 0 {
			percent = 100 // every case here was created from an automated result
		}
		out = append(out, obj{"projectId": id, "automatedTestCases": cases, "manualTestCases": 0,
			"automatedPercent": percent, "launchCount": launches})
	}
	writeJSON(w, http.StatusOK, out)
}

// --- import ---

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// createLaunch opens an import session. A known clientUuid returns the launch
// it already names, so a retried request does not create a second one.
func (d data) createLaunch(projectID int64, uuid, name, environment string) (id int64, outUUID string, reused bool, err error) {
	if uuid != "" {
		var owner int64
		switch err := d.db.QueryRow(`SELECT id, project_id FROM launches WHERE uuid = ?`, uuid).Scan(&id, &owner); {
		case err == nil && owner == projectID:
			return id, uuid, true, nil
		case err == nil:
			return 0, "", false, errOtherProject
		case !errors.Is(err, sql.ErrNoRows):
			return 0, "", false, err
		}
	} else {
		uuid = newUUID()
	}
	ts := now()
	if strings.TrimSpace(name) == "" {
		name = "Imported run @ " + ts
	}
	var env sql.Null[string]
	if environment != "" {
		env = sql.Null[string]{V: environment, Valid: true}
	}
	res, err := d.db.Exec(`INSERT INTO launches (project_id, number, uuid, name, environment, started_at)
		SELECT ?, COALESCE(MAX(number), 0) + 1, ?, ?, ?, ? FROM launches WHERE project_id = ?`,
		projectID, uuid, name, env, ts, projectID)
	if err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY") {
			return 0, "", false, sql.ErrNoRows
		}
		return 0, "", false, err
	}
	id, _ = res.LastInsertId()
	return id, uuid, false, nil
}

var errOtherProject = errors.New("launch belongs to another project")

// storeFile parses one uploaded file and records what it holds: test results
// with their steps, fixtures from a container, or an attachment's bytes. A test
// with no case yet gets one; a later attempt of the same test in this launch
// replaces the earlier one together with its steps.
func (d data) storeFile(launchID int64, fileName string, content []byte) (obj, error) {
	kind, tests := verify.ParseFile(fileName, content)
	status := "PARSED"
	switch kind {
	case "":
		kind, status = "UNKNOWN", "IGNORED"
	case "ALLURE_ATTACHMENT":
		if err := d.saveAttachmentFile(launchID, fileName, content); err != nil {
			return nil, err
		}
	}
	tx, err := d.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var projectID int64
	if err := tx.QueryRow(`SELECT project_id FROM launches WHERE id = ?`, launchID).Scan(&projectID); err != nil {
		return nil, err
	}
	ts := now()
	if kind == "ALLURE_CONTAINER" {
		if c, ok := verify.ParseContainer(content); ok {
			if err := storeContainer(tx, launchID, c, ts); err != nil {
				return nil, err
			}
		}
	}
	for _, t := range tests {
		if err := storeTest(tx, launchID, projectID, t, ts); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO import_files (launch_id, file_name, kind, status) VALUES (?, ?, ?, ?)`, launchID, fileName, kind, status); err != nil {
		return nil, err
	}
	return obj{"fileName": fileName, "kind": kind, "status": status, "error": nil}, tx.Commit()
}

func msOrNull(ms int64) any {
	if ms <= 0 {
		return nil
	}
	return ms
}

func storeTest(tx *sql.Tx, launchID, projectID int64, t verify.Test, ts string) error {
	if _, err := tx.Exec(`INSERT INTO test_cases (project_id, number, test_id, name, created_at)
		SELECT ?, COALESCE(MAX(number), 0) + 1, ?, ?, ? FROM test_cases WHERE project_id = ?
		ON CONFLICT (project_id, test_id) DO NOTHING`, projectID, t.ID, t.Short, ts, projectID); err != nil {
		return err
	}
	var caseID int64
	if err := tx.QueryRow(`SELECT id FROM test_cases WHERE project_id = ? AND test_id = ?`, projectID, t.ID).Scan(&caseID); err != nil {
		return err
	}
	var id, earlier int64
	switch err := tx.QueryRow(`SELECT id, stop_ms FROM test_results WHERE launch_id = ? AND history_id = ?`, launchID, t.HistoryID).Scan(&id, &earlier); {
	case err == nil:
		if t.Stop < earlier {
			return nil // an older attempt arriving late
		}
		if _, err := tx.Exec(`UPDATE test_results SET test_case_id = ?, name = ?, uuid = ?, status = ?, duration_ms = ?,
			start_ms = ?, stop_ms = ?, error_message = NULLIF(?, ''), stack_trace = NULLIF(?, '') WHERE id = ?`,
			caseID, t.Short, t.UUID, strings.ToUpper(t.Status), t.DurationMs, msOrNull(t.Start), t.Stop, t.Message, t.Trace, id); err != nil {
			return err
		}
		// The earlier attempt's steps and attachments go with it.
		if _, err := tx.Exec(`DELETE FROM test_results WHERE root_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM attachments WHERE item_id = ?`, id); err != nil {
			return err
		}
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.Exec(`INSERT INTO test_results (launch_id, test_case_id, name, uuid, history_id, status, duration_ms, start_ms, stop_ms, error_message, stack_trace, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?)`,
			launchID, caseID, t.Short, t.UUID, t.HistoryID, strings.ToUpper(t.Status), t.DurationMs, msOrNull(t.Start), t.Stop, t.Message, t.Trace, ts)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
	default:
		return err
	}
	if err := storeAttachments(tx, launchID, id, t.Attachments, ts); err != nil {
		return err
	}
	return storeSteps(tx, launchID, id, id, t.Steps, ts)
}

// storeSteps writes steps under parent; root is the test or fixture they all belong to.
func storeSteps(tx *sql.Tx, launchID, root, parent int64, steps []verify.Step, ts string) error {
	for _, s := range steps {
		id, err := insertItem(tx, launchID, "STEP", parent, root, "", s, ts)
		if err != nil {
			return err
		}
		if err := storeAttachments(tx, launchID, id, s.Attachments, ts); err != nil {
			return err
		}
		if err := storeSteps(tx, launchID, root, id, s.Steps, ts); err != nil {
			return err
		}
	}
	return nil
}

func insertItem(tx *sql.Tx, launchID int64, itemType string, parent, root int64, uuid string, s verify.Step, ts string) (int64, error) {
	var duration any
	if s.Start > 0 && s.Stop >= s.Start {
		duration = s.Stop - s.Start
	}
	res, err := tx.Exec(`INSERT INTO test_results (launch_id, item_type, parent_id, root_id, name, uuid, status, duration_ms, start_ms, stop_ms, error_message, stack_trace, created_at)
		VALUES (?, ?, NULLIF(?, 0), NULLIF(?, 0), ?, NULLIF(?, ''), ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?)`,
		launchID, itemType, parent, root, cmp.Or(s.Name, strings.ToLower(itemType)), uuid, strings.ToUpper(s.Status), duration,
		msOrNull(s.Start), max(s.Stop, 0), s.Message, s.Trace, ts)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func storeAttachments(tx *sql.Tx, launchID, item int64, atts []verify.Attachment, ts string) error {
	for _, a := range atts {
		if a.Source == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO attachments (launch_id, item_id, name, source, file_type, is_log, created_at)
			VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?)`,
			launchID, item, a.Name, filepath.Base(a.Source), a.Type, isLogAttachment(a.Type, a.Name), ts); err != nil {
			return err
		}
	}
	return nil
}

// storeContainer records the fixtures that ran around a group of tests. A
// container uploaded again replaces its earlier fixtures.
func storeContainer(tx *sql.Tx, launchID int64, c verify.Container, ts string) error {
	if c.UUID != "" {
		if _, err := tx.Exec(`DELETE FROM test_results WHERE launch_id = ? AND item_type IN ('BEFORE_CLASS', 'AFTER_CLASS') AND uuid = ?`, launchID, c.UUID); err != nil {
			return err
		}
	}
	for _, group := range []struct {
		itemType string
		fixtures []verify.Step
	}{{"BEFORE_CLASS", c.Befores}, {"AFTER_CLASS", c.Afters}} {
		for _, f := range group.fixtures {
			id, err := insertItem(tx, launchID, group.itemType, 0, 0, c.UUID, f, ts)
			if err != nil {
				return err
			}
			if err := storeAttachments(tx, launchID, id, f.Attachments, ts); err != nil {
				return err
			}
			if err := storeSteps(tx, launchID, id, id, f.Steps, ts); err != nil {
				return err
			}
			for _, child := range c.Children {
				if _, err := tx.Exec(`INSERT INTO fixture_children (fixture_id, child_uuid) VALUES (?, ?)`, id, child); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (d data) storeUploads(r *http.Request, launchID int64) ([]obj, error) {
	results := []obj{}
	for _, header := range r.MultipartForm.File["files"] {
		f, err := header.Open()
		if err != nil {
			return nil, err
		}
		content, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		res, err := d.storeFile(launchID, header.Filename, content)
		if err != nil {
			return nil, err
		}
		results = append(results, res)
	}
	return results, nil
}

func (d data) finish(launchID int64) error {
	_, err := d.db.Exec(`UPDATE launches SET ended_at = ? WHERE id = ? AND ended_at IS NULL`, now(), launchID)
	return err
}

func (d data) launchByUUID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	var id int64
	err := d.db.QueryRow(`SELECT id FROM launches WHERE uuid = ?`, r.PathValue("uuid")).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, r, http.StatusNotFound, "Launch not found")
		return 0, false
	}
	if err != nil {
		serverError(w, r, err)
		return 0, false
	}
	return id, true
}

const maxUpload = 256 << 20

func (d data) importCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProjectID   int64  `json:"projectId"`
		ClientUUID  string `json:"clientUuid"`
		Name        string `json:"name"`
		Environment string `json:"environment"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, r, http.StatusBadRequest, "malformed JSON")
		return
	}
	id, uuid, reused, err := d.createLaunch(req.ProjectID, req.ClientUUID, req.Name, req.Environment)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, r, http.StatusNotFound, "Project not found")
	case errors.Is(err, errOtherProject):
		fail(w, r, http.StatusForbidden, err.Error())
	case err != nil:
		serverError(w, r, err)
	case reused:
		writeJSON(w, http.StatusOK, obj{"launchUuid": uuid, "launchId": id})
	default:
		writeJSON(w, http.StatusCreated, obj{"launchUuid": uuid, "launchId": id})
	}
}

func (d data) importFiles(w http.ResponseWriter, r *http.Request) {
	id, ok := d.launchByUUID(w, r)
	if !ok {
		return
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		fail(w, r, http.StatusBadRequest, "expected multipart form data with a files part")
		return
	}
	results, err := d.storeUploads(r, id)
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, obj{"files": results})
}

func (d data) importLedger(w http.ResponseWriter, r *http.Request) {
	id, ok := d.launchByUUID(w, r)
	if !ok {
		return
	}
	rows, err := d.db.Query(`SELECT file_name, kind, status FROM import_files WHERE launch_id = ? ORDER BY rowid`, id)
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	out := []obj{}
	for rows.Next() {
		var name, kind, status string
		if err := rows.Scan(&name, &kind, &status); err != nil {
			serverError(w, r, err)
			return
		}
		out = append(out, obj{"fileName": name, "kind": kind, "status": status, "error": nil})
	}
	writeJSON(w, http.StatusOK, out) // a bare list, unlike the upload response
}

func (d data) importFinish(w http.ResponseWriter, r *http.Request) {
	id, ok := d.launchByUUID(w, r)
	if !ok {
		return
	}
	if err := d.finish(id); err != nil {
		serverError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// importRun is the one-request form the web interface's Import dialog uses.
func (d data) importRun(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		fail(w, r, http.StatusBadRequest, "expected multipart form data")
		return
	}
	projectID, _ := strconv.ParseInt(r.FormValue("projectId"), 10, 64)
	id, uuid, _, err := d.createLaunch(projectID, "", r.FormValue("name"), r.FormValue("environment"))
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, r, http.StatusNotFound, "Project not found")
		return
	}
	if err == nil {
		var results []obj
		if results, err = d.storeUploads(r, id); err == nil {
			if err = d.finish(id); err == nil {
				writeJSON(w, http.StatusOK, obj{"launchUuid": uuid, "launchId": id, "files": results})
				return
			}
		}
	}
	serverError(w, r, err)
}

// --- launches ---

const launchSelect = `SELECT l.id, l.number, l.project_id, p.name, l.uuid, l.name, l.environment, l.started_at, l.ended_at,
	COUNT(r.id),
	COALESCE(SUM(r.status = 'PASSED'), 0), COALESCE(SUM(r.status = 'FAILED'), 0), COALESCE(SUM(r.status = 'BROKEN'), 0),
	COALESCE(SUM(r.status = 'SKIPPED'), 0), COALESCE(SUM(r.status = 'UNKNOWN'), 0)
	FROM launches l JOIN projects p ON p.id = l.project_id
	LEFT JOIN test_results r ON r.launch_id = l.id AND r.item_type = 'TEST' `

type scanner interface{ Scan(...any) error }

// scanLaunch reads one launchSelect row. inList mirrors the real server: the
// list carries a defect count, a single launch does not.
func scanLaunch(row scanner, inList bool) (obj, error) {
	var id, number, projectID, total, passed, failed, broken, skipped, unknown int64
	var project, uuid, name, started string
	var environment, ended sql.Null[string]
	if err := row.Scan(&id, &number, &projectID, &project, &uuid, &name, &environment, &started, &ended,
		&total, &passed, &failed, &broken, &skipped, &unknown); err != nil {
		return nil, err
	}
	state, outcome := "IN_PROGRESS", any(nil)
	if ended.Valid {
		state, outcome = "FINISHED", "PASSED"
		if failed+broken > 0 {
			outcome = "FAILED"
		}
	}
	var defects any
	if inList {
		defects = 0
	}
	return obj{"id": id, "number": number, "projectId": projectID, "projectName": project, "clientUuid": uuid, "name": name,
		"environment": nullable(environment), "executionState": state, "outcome": outcome,
		"startTime": started, "endTime": nullable(ended), "createdAt": started, "updatedAt": cmpOr(ended, started),
		"totalTests": total, "passedTests": passed, "failedTests": failed, "brokenTests": broken,
		"skippedTests": skipped, "unknownTests": unknown, "defectCount": defects,
		"closed": false, "closedAt": nil, "closedBy": nil, "deleted": false, "description": nil,
		"assignees": []any{}, "tags": []any{}, "freeFormLinks": []any{}, "envVars": obj{},
		"buildNumber": nil, "ciBuildUrl": nil, "ciIntegrationType": nil, "createdBy": nil, "executor": nil,
		"jobId": nil, "jobName": nil, "launchType": nil, "testPlanId": nil, "testPlanName": nil,
		"testCaseOrgMode": "FOLDER"}, nil
}

func cmpOr(v sql.Null[string], fallback string) string {
	if v.Valid {
		return v.V
	}
	return fallback
}

// listLaunches answers in the paging envelope the interface expects, newest first.
func (d data) listLaunches(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))
	if size <= 0 || size > 500 {
		size = 20
	}
	page = max(page, 0)
	var total int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM launches WHERE project_id = ?`, pathID(r)).Scan(&total); err != nil {
		serverError(w, r, err)
		return
	}
	rows, err := d.db.Query(launchSelect+`WHERE l.project_id = ? GROUP BY l.id ORDER BY l.id DESC LIMIT ? OFFSET ?`, pathID(r), size, page*size)
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	content := []obj{}
	for rows.Next() {
		l, err := scanLaunch(rows, true)
		if err != nil {
			serverError(w, r, err)
			return
		}
		content = append(content, l)
	}
	pages := int(math.Ceil(float64(total) / float64(size)))
	sorted := obj{"empty": false, "sorted": true, "unsorted": false}
	writeJSON(w, http.StatusOK, obj{"content": content, "totalElements": total, "totalPages": pages,
		"number": page, "size": size, "numberOfElements": len(content), "empty": len(content) == 0,
		"first": page == 0, "last": page >= pages-1, "sort": sorted,
		"pageable": obj{"pageNumber": page, "pageSize": size, "offset": page * size, "paged": true, "unpaged": false, "sort": sorted}})
}

func (d data) getLaunch(w http.ResponseWriter, r *http.Request) {
	l, err := scanLaunch(d.db.QueryRow(launchSelect+`WHERE l.id = ? GROUP BY l.id`, pathID(r)), false)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, r, http.StatusNotFound, "Launch not found")
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

type result struct {
	id, launchID, caseID, number int64
	key, testID, name, status    string
	duration                     sql.Null[int64]
}

// launchResults lists the launch's tests, without their steps and fixtures.
func (d data) launchResults(launchID int64) ([]result, error) {
	rows, err := d.db.Query(`SELECT r.id, r.launch_id, c.id, c.number, p.key, c.test_id, COALESCE(r.name, c.name), r.status, r.duration_ms
		FROM test_results r JOIN test_cases c ON c.id = r.test_case_id JOIN projects p ON p.id = c.project_id
		WHERE r.launch_id = ? AND r.item_type = 'TEST' ORDER BY r.id`, launchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []result
	for rows.Next() {
		var x result
		if err := rows.Scan(&x.id, &x.launchID, &x.caseID, &x.number, &x.key, &x.testID, &x.name, &x.status, &x.duration); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// launchTree is flat: the Local edition has no folders yet.
func (d data) launchTree(w http.ResponseWriter, r *http.Request) {
	results, err := d.launchResults(pathID(r))
	if err != nil {
		serverError(w, r, err)
		return
	}
	nodes := []obj{}
	for _, x := range results {
		nodes = append(nodes, obj{"testResultId": x.id, "testCaseId": x.caseID, "testId": x.testID, "testName": x.name,
			"displayId": fmt.Sprintf("%s-%d", x.key, x.number), "status": x.status, "automationStatus": "AUTOMATED",
			"durationMs": nullable(x.duration), "flaky": false, "retryCount": 0, "startTime": nil,
			"assigneeUserId": nil, "assigneeUsername": nil})
	}
	writeJSON(w, http.StatusOK, obj{"totalResults": len(nodes), "truncated": false,
		"root": obj{"fieldId": nil, "folderId": nil, "value": nil, "count": len(nodes), "children": []any{}, "testResults": nodes}})
}

// resultHistory lists the same test's results in other launches, newest first.
func (d data) resultHistory(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := d.db.Query(`SELECT r.id, l.id, l.number, l.name, r.status, r.duration_ms
		FROM test_results r JOIN launches l ON l.id = r.launch_id
		WHERE r.item_type = 'TEST' AND r.test_case_id = (SELECT test_case_id FROM test_results WHERE id = ?) AND r.id <> ?
		ORDER BY r.id DESC LIMIT ?`, pathID(r), pathID(r), limit)
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	out := []obj{}
	for rows.Next() {
		var id, launchID, number int64
		var name, status string
		var duration sql.Null[int64]
		if err := rows.Scan(&id, &launchID, &number, &name, &status, &duration); err != nil {
			serverError(w, r, err)
			return
		}
		out = append(out, obj{"testResultId": id, "launchId": launchID, "launchNumber": number, "launchName": name,
			"status": status, "durationMs": nullable(duration), "flaky": false, "startTime": nil, "endTime": nil})
	}
	writeJSON(w, http.StatusOK, out)
}

// --- test cases ---

const caseSelect = `SELECT c.id, c.project_id, c.number, p.key, c.test_id, c.name, c.created_at
	FROM test_cases c JOIN projects p ON p.id = c.project_id `

func scanCase(row scanner) (obj, error) {
	var id, projectID, number int64
	var key, testID, name, created string
	if err := row.Scan(&id, &projectID, &number, &key, &testID, &name, &created); err != nil {
		return nil, err
	}
	return obj{"id": id, "projectId": projectID, "displayId": fmt.Sprintf("%s-%d", key, number), "testId": testID, "name": name,
		"automationStatus": "AUTOMATED", "scenarioSource": "AUTOMATION", "status": "ACTIVE",
		"createdAt": created, "updatedAt": created, "createdById": nil, "createdByUsername": nil,
		"description": nil, "comments": nil, "precondition": nil, "expectedResult": nil, "steps": nil,
		"parameters": nil, "priority": nil, "tags": []any{},
		"preconditionAttachments": []any{}, "expectedResultAttachments": []any{}}, nil
}

func (d data) projectCases(r *http.Request) ([]obj, error) {
	var req struct {
		ProjectID int64 `json:"projectId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, errBadRequest
	}
	rows, err := d.db.Query(caseSelect+`WHERE c.project_id = ? ORDER BY c.number`, req.ProjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []obj{}
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

var errBadRequest = errors.New("malformed JSON")

// shortcut: search ignores filters and returns every case of the project;
// upgrade when the Local edition gets enough cases for filtering to matter.
func (d data) searchCases(w http.ResponseWriter, r *http.Request) {
	cases, err := d.projectCases(r)
	if errors.Is(err, errBadRequest) {
		fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, obj{"items": cases, "truncated": false})
}

func (d data) folderTree(w http.ResponseWriter, r *http.Request) {
	cases, err := d.projectCases(r)
	if errors.Is(err, errBadRequest) {
		fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, obj{"fieldId": nil, "folderId": nil, "value": nil, "count": len(cases), "children": []any{}, "testCases": cases})
}

func (d data) getCase(w http.ResponseWriter, r *http.Request) {
	c, err := scanCase(d.db.QueryRow(caseSelect+`WHERE c.id = ?`, pathID(r)))
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, r, http.StatusNotFound, "Test case not found")
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// --- dashboards ---

// shortcut: the period filter is ignored and deltas are zero — every figure
// covers the project's whole history; upgrade when projects live long enough
// for "last 30 days" to differ from "ever".
func (d data) analytics(w http.ResponseWriter, r *http.Request) {
	var cases int64
	dist := obj{"passed": 0, "failed": 0, "broken": 0, "skipped": 0, "unknown": 0}
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM test_cases WHERE project_id = ?`, pathID(r)).Scan(&cases); err != nil {
		serverError(w, r, err)
		return
	}
	rows, err := d.db.Query(`SELECT r.status, COUNT(*) FROM test_results r JOIN launches l ON l.id = r.launch_id
		WHERE l.project_id = ? AND r.item_type = 'TEST' GROUP BY r.status`, pathID(r))
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int64
		if err := rows.Scan(&status, &n); err != nil {
			serverError(w, r, err)
			return
		}
		dist[strings.ToLower(status)] = n
	}
	trend, err := d.db.Query(`SELECT l.id, l.name, l.ended_at, COUNT(r.id), COALESCE(SUM(r.status = 'PASSED'), 0)
		FROM launches l LEFT JOIN test_results r ON r.launch_id = l.id AND r.item_type = 'TEST'
		WHERE l.project_id = ? AND l.ended_at IS NOT NULL GROUP BY l.id ORDER BY l.id`, pathID(r))
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer trend.Close()
	points := []obj{}
	for trend.Next() {
		var id, total, passed int64
		var name, ended string
		if err := trend.Scan(&id, &name, &ended, &total, &passed); err != nil {
			serverError(w, r, err)
			return
		}
		points = append(points, obj{"launchId": id, "launchName": name, "finishedAt": ended, "totalResults": total,
			"passRatePercent": percent(passed, total, 10)})
	}
	writeJSON(w, http.StatusOK, obj{"automationBreakdown": obj{"automated": cases, "manual": 0},
		"statusDistribution": dist, "passRateTrend": points})
}

// percent rounds to 1/scale: scale 10 gives one decimal, scale 1 a whole number.
func percent(part, total int64, scale float64) float64 {
	if total == 0 {
		return 0
	}
	return math.Round(float64(part)/float64(total)*100*scale) / scale
}

func (d data) kpi(w http.ResponseWriter, r *http.Request) {
	var cases, total, passed int64
	err := d.db.QueryRow(`SELECT (SELECT COUNT(*) FROM test_cases WHERE project_id = ?1),
		COUNT(r.id), COALESCE(SUM(r.status = 'PASSED'), 0)
		FROM launches l JOIN test_results r ON r.launch_id = l.id AND r.item_type = 'TEST' WHERE l.project_id = ?1`, pathID(r)).Scan(&cases, &total, &passed)
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, obj{"testCases": cases, "testCasesDelta": 0, "automated": cases, "automatedDelta": 0,
		"members": 1, "membersDelta": 0, "passRate": percent(passed, total, 1), "passRateDelta": 0.0})
}

func (d data) failingTests(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 5
	}
	rows, err := d.db.Query(`SELECT c.id, c.name, p.key, c.number, SUM(r.status IN ('FAILED', 'BROKEN')), COUNT(*)
		FROM test_results r JOIN test_cases c ON c.id = r.test_case_id JOIN projects p ON p.id = c.project_id
		WHERE c.project_id = ? GROUP BY c.id HAVING SUM(r.status IN ('FAILED', 'BROKEN')) > 0
		ORDER BY 5 DESC, c.id LIMIT ?`, pathID(r), limit)
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	out := []obj{}
	for rows.Next() {
		var id, number, failed, total int64
		var name, key string
		if err := rows.Scan(&id, &name, &key, &number, &failed, &total); err != nil {
			serverError(w, r, err)
			return
		}
		out = append(out, obj{"testCaseId": id, "name": name, "displayId": fmt.Sprintf("%s-%d", key, number),
			"failedRuns": failed, "totalRuns": total})
	}
	writeJSON(w, http.StatusOK, out)
}
