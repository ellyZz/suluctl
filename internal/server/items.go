package server

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// msTime renders a report's millisecond timestamp the way the real server
// renders a LocalDateTime: wall-clock time in the server's zone, no offset.
func msTime(ms sql.Null[int64]) any {
	if !ms.Valid || ms.V <= 0 {
		return nil
	}
	return time.UnixMilli(ms.V).Format("2006-01-02T15:04:05.999")
}

const itemSelect = `SELECT r.id, r.launch_id, r.item_type, r.parent_id, r.test_case_id, c.test_id, COALESCE(r.name, c.name, ''),
	r.status, r.duration_ms, r.start_ms, r.stop_ms, r.error_message, r.stack_trace, r.created_at, r.uuid, l.uuid
	FROM test_results r JOIN launches l ON l.id = r.launch_id LEFT JOIN test_cases c ON c.id = r.test_case_id `

// scanItem reads one itemSelect row: a test, a step or a fixture, in the one
// shape the interface builds its result tree from.
func scanItem(row scanner) (obj, error) {
	var id, launchID int64
	var itemType, name, status, created, launchUUID string
	var parent, caseID, duration, start, stop sql.Null[int64]
	var testID, message, trace, uuid sql.Null[string]
	if err := row.Scan(&id, &launchID, &itemType, &parent, &caseID, &testID, &name, &status, &duration, &start, &stop,
		&message, &trace, &created, &uuid, &launchUUID); err != nil {
		return nil, err
	}
	isTest := itemType == "TEST"
	var automation, clientUUID any
	if isTest {
		automation = "AUTOMATED"
		if uuid.Valid && uuid.V != "" {
			clientUUID = launchUUID + ":" + uuid.V
		}
	}
	return obj{"id": id, "launchId": launchID, "itemType": itemType, "parentItemId": nullable(parent),
		"testCaseId": nullable(caseID), "testCaseAutomationStatus": automation, "testCaseVersionId": nil, "testCaseVersionNumber": nil,
		"testId": nullable(testID), "testName": name, "status": status, "durationMs": nullable(duration),
		"startTime": msTime(start), "endTime": msTime(stop),
		"errorMessage": nullable(message), "stackTrace": nullable(trace), "flaky": false, "hasStats": isTest,
		"createdAt": created, "updatedAt": created, "clientUuid": clientUUID,
		"assigneeUserId": nil, "assigneeUsername": nil, "parameters": nil, "retryCount": nil, "tags": nil}, nil
}

func (d data) items(w http.ResponseWriter, r *http.Request, where string, args ...any) {
	rows, err := d.db.Query(itemSelect+where, args...)
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	out := []obj{}
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			serverError(w, r, err)
			return
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, out)
}

// launchItems lists every item of the launch — tests, their steps, fixtures —
// in the order they started, items with no start time last.
func (d data) launchItems(w http.ResponseWriter, r *http.Request) {
	d.items(w, r, `WHERE r.launch_id = ? ORDER BY r.start_ms IS NULL, r.start_ms, r.id`, pathID(r))
}

// resultFixtures lists the fixtures of the containers this test belongs to.
func (d data) resultFixtures(w http.ResponseWriter, r *http.Request) {
	d.items(w, r, `WHERE r.id IN (SELECT fixture_id FROM fixture_children
		WHERE child_uuid = (SELECT uuid FROM test_results WHERE id = ?))
		AND r.launch_id = (SELECT launch_id FROM test_results WHERE id = ?)
		ORDER BY r.start_ms IS NULL, r.start_ms, r.id`, pathID(r), pathID(r))
}

// --- attachment files ---

func (d data) attachmentPath(launchID int64, source string) string {
	return filepath.Join(d.files, strconv.FormatInt(launchID, 10), filepath.Base(source))
}

func (d data) saveAttachmentFile(launchID int64, fileName string, content []byte) error {
	path := d.attachmentPath(launchID, fileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, content, 0o600)
}

var logName = regexp.MustCompile(`(?i)^(log|logs|stdout|stderr)(\.(txt|log))?$`)

// isLogAttachment is the real server's routing rule: a text/plain attachment
// with a log-shaped name is shown as the test's log lines, not as a file.
func isLogAttachment(fileType, name string) bool {
	return strings.EqualFold(strings.TrimSpace(fileType), "text/plain") && logName.MatchString(strings.TrimSpace(name))
}

// An optional timestamp (ISO date-time or wall time), an optional level, the message.
var logLine = regexp.MustCompile(`(?i)^\s*(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d{1,3})?|\d{2}:\d{2}:\d{2}(?:\.\d{1,3})?)?\s*(?:\[(TRACE|DEBUG|INFO|WARN|ERROR)\]|(TRACE|DEBUG|INFO|WARN|ERROR)\b)?\s*(.*)$`)

type logEntry struct {
	at             time.Time
	level, message string
}

// parseLog splits a log attachment into lines. A line with no time of its own
// takes the previous line's; a wall-clock time takes the date of start.
func parseLog(text string, start time.Time) []logEntry {
	var out []logEntry
	prev := start
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		entry := logEntry{at: prev, level: "INFO", message: strings.TrimSpace(line)}
		if m := logLine.FindStringSubmatch(line); m != nil {
			if lvl := m[2] + m[3]; lvl != "" {
				entry.level = strings.ToUpper(lvl)
			}
			if msg := strings.TrimSpace(m[4]); msg != "" {
				entry.message = msg
			}
			if ts := m[1]; len(ts) > 10 && (ts[10] == 'T' || ts[10] == ' ') { // a full date-time, not "12:49:13.745"
				if at, err := time.ParseInLocation("2006-01-02T15:04:05", strings.Replace(ts, " ", "T", 1), start.Location()); err == nil {
					entry.at = at
				}
			} else if ts != "" {
				if at, err := time.Parse("15:04:05", ts); err == nil {
					y, mo, day := start.Date()
					entry.at = time.Date(y, mo, day, at.Hour(), at.Minute(), at.Second(), at.Nanosecond(), start.Location())
				}
			}
		}
		prev = entry.at
		out = append(out, entry)
	}
	return out
}

// resultLogs renders the item's log attachments as log lines.
func (d data) resultLogs(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 5000 {
		limit = 5000
	}
	rows, err := d.db.Query(`SELECT a.source, a.created_at, a.launch_id, i.start_ms FROM attachments a
		JOIN test_results i ON i.id = a.item_id WHERE a.item_id = ? AND a.is_log = 1 ORDER BY a.id`, pathID(r))
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	out := []obj{}
	for rows.Next() {
		var source, created string
		var launchID int64
		var startMs sql.Null[int64]
		if err := rows.Scan(&source, &created, &launchID, &startMs); err != nil {
			serverError(w, r, err)
			return
		}
		content, err := os.ReadFile(d.attachmentPath(launchID, source))
		if err != nil {
			continue // the file was never uploaded
		}
		start := time.Now()
		if startMs.Valid && startMs.V > 0 {
			start = time.UnixMilli(startMs.V)
		}
		for _, e := range parseLog(string(content), start) {
			if len(out) == limit {
				break
			}
			out = append(out, obj{"id": len(out) + 1, "launchId": launchID, "testResultId": pathID(r),
				"timestamp": e.at.Format("2006-01-02T15:04:05.999"), "level": e.level, "message": e.message,
				"source": "allure-log-attachment", "createdAt": created})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func contentClass(fileType sql.Null[string]) string {
	t := strings.ToLower(strings.TrimSpace(fileType.V))
	switch {
	case strings.HasPrefix(t, "image/"):
		return "SCREENSHOT"
	case strings.HasPrefix(t, "video/"):
		return "VIDEO"
	case strings.HasPrefix(t, "text/"):
		return "LOG"
	}
	return "OTHER"
}

// listAttachments lists file attachments of the item itself, or with subtree
// also those of every step under it. A reference whose file never arrived is left out.
func (d data) listAttachments(subtree bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		where := `a.item_id = ?1`
		if subtree {
			where = `(a.item_id = ?1 OR a.item_id IN (SELECT id FROM test_results WHERE root_id = ?1))`
		}
		rows, err := d.db.Query(`SELECT a.id, a.item_id, a.launch_id, a.source, a.file_type, a.created_at
			FROM attachments a WHERE a.is_log = 0 AND `+where+` ORDER BY a.id`, pathID(r))
		if err != nil {
			serverError(w, r, err)
			return
		}
		defer rows.Close()
		out := []obj{}
		for rows.Next() {
			var id, item, launchID int64
			var source, created string
			var fileType sql.Null[string]
			if err := rows.Scan(&id, &item, &launchID, &source, &fileType, &created); err != nil {
				serverError(w, r, err)
				return
			}
			info, err := os.Stat(d.attachmentPath(launchID, source))
			if err != nil {
				continue
			}
			row := obj{"id": id, "fileName": source, "fileType": nullable(fileType), "fileSize": info.Size(),
				"contentType": contentClass(fileType), "createdAt": created}
			if subtree {
				row["testResultId"] = item
			}
			out = append(out, row)
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// Types a browser may be told about. Anything else is sent as a download of
// unknown type: an uploaded "text/html" must never render in this origin.
var servedTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/bmp": true, "image/avif": true,
	"image/svg+xml": true, "video/mp4": true, "video/webm": true, "video/ogg": true, "application/pdf": true, "text/plain": true,
}

func servedType(stored string) (contentType string, inline bool) {
	base, _, _ := strings.Cut(stored, ";")
	base = strings.ToLower(strings.TrimSpace(base))
	if !servedTypes[base] {
		return "application/octet-stream", false
	}
	// SVG keeps its type for <img>, but is never opened as a document.
	inline = base != "image/svg+xml" && (strings.HasPrefix(base, "image/") || strings.HasPrefix(base, "video/"))
	return base, inline
}

var unsafeFileName = regexp.MustCompile(`["\r\n]`)

// serveAttachment sends the file of an attachment that hangs on exactly the item named in the URL.
func (d data) serveAttachment(w http.ResponseWriter, r *http.Request) {
	var launchID int64
	var source string
	var fileType sql.Null[string]
	err := d.db.QueryRow(`SELECT launch_id, source, file_type FROM attachments WHERE id = ? AND item_id = ? AND is_log = 0`,
		r.PathValue("aid"), pathID(r)).Scan(&launchID, &source, &fileType)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, r, http.StatusNotFound, "Attachment not found")
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	f, err := os.Open(d.attachmentPath(launchID, source))
	if err != nil {
		fail(w, r, http.StatusNotFound, "Attachment not found")
		return
	}
	defer f.Close()
	contentType, inline := servedType(fileType.V)
	disposition := "attachment"
	if inline {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", disposition+`; filename="`+unsafeFileName.ReplaceAllString(source, "_")+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", time.Time{}, f) // handles Range, for <video>
}

// accessTokens lets <img> and <video>, which cannot send the credential, read
// one attachment for a few minutes.
type accessTokens struct {
	mu     sync.Mutex
	tokens map[string]accessGrant
}

type accessGrant struct {
	attachment string
	expires    time.Time
}

const accessTokenTTL = 5 * time.Minute

func (a *accessTokens) mint(attachment string) string {
	raw := make([]byte, 24)
	rand.Read(raw)
	token := hex.EncodeToString(raw)
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, g := range a.tokens { // forget what has expired
		if time.Now().After(g.expires) {
			delete(a.tokens, k)
		}
	}
	a.tokens[token] = accessGrant{attachment, time.Now().Add(accessTokenTTL)}
	return token
}

func (a *accessTokens) valid(token, attachment string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	g, ok := a.tokens[token]
	return ok && g.attachment == attachment && time.Now().Before(g.expires)
}
