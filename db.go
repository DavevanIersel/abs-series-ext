package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// DB is the single source of truth for what the extension knows about a series.
// SQLite in WAL mode, one writer at a time; readers use the same pool.
type DB struct {
	sql     *sql.DB
	writeMu sync.Mutex
	path    string
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS series (
  id          TEXT PRIMARY KEY,
  library_id  TEXT NOT NULL DEFAULT '',
  name        TEXT NOT NULL DEFAULT '',
  author      TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL DEFAULT '',
  fetched_at  INTEGER NOT NULL DEFAULT 0,
  checked_at  INTEGER NOT NULL DEFAULT 0,
  last_error  TEXT NOT NULL DEFAULT '',
  payload     TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS volumes (
  series_id     TEXT NOT NULL,
  asin          TEXT NOT NULL,
  seq           REAL NOT NULL DEFAULT 0,
  seq_label     TEXT NOT NULL DEFAULT '',
  title         TEXT NOT NULL DEFAULT '',
  kind          TEXT NOT NULL DEFAULT '',
  release_date  TEXT NOT NULL DEFAULT '',
  runtime_min   INTEGER NOT NULL DEFAULT 0,
  narrators     TEXT NOT NULL DEFAULT '',
  image_url     TEXT NOT NULL DEFAULT '',
  first_seen    INTEGER NOT NULL DEFAULT 0,
  last_seen     INTEGER NOT NULL DEFAULT 0,
  notified_at   INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (series_id, asin)
);

CREATE INDEX IF NOT EXISTS idx_series_checked ON series (checked_at);
CREATE INDEX IF NOT EXISTS idx_volumes_series ON volumes (series_id);
CREATE INDEX IF NOT EXISTS idx_volumes_seen ON volumes (first_seen);

CREATE TABLE IF NOT EXISTS notifications (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  series_id   TEXT NOT NULL,
  asin        TEXT NOT NULL,
  kind        TEXT NOT NULL,
  series_name TEXT NOT NULL DEFAULT '',
  title       TEXT NOT NULL DEFAULT '',
  seq_label   TEXT NOT NULL DEFAULT '',
  release_date TEXT NOT NULL DEFAULT '',
  detail      TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL DEFAULT 0,
  sent_at     INTEGER NOT NULL DEFAULT 0,
  error       TEXT NOT NULL DEFAULT '',
  UNIQUE (asin, kind)
);

CREATE INDEX IF NOT EXISTS idx_notifications_sent ON notifications (sent_at);
`

// OpenDB opens (and migrates) the SQLite database in the data directory.
func OpenDB(dataDir string) (*DB, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "absx.db")
	// WAL would be faster, but its shared-memory file does not work reliably on
	// bind mounts (Docker Desktop/virtiofs, some NAS mounts), which silently loses
	// writes. This database is tiny, so use the plain rollback journal instead.
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)"

	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(4)
	conn.SetMaxIdleConns(2)
	if err := conn.Ping(); err != nil {
		return nil, err
	}
	d := &DB{sql: conn, path: path}
	if _, err := conn.Exec(schemaSQL); err != nil {
		return nil, err
	}
	// Columns added after the first release; SQLite has no "ADD COLUMN IF NOT EXISTS".
	for _, stmt := range []string{
		`ALTER TABLE series ADD COLUMN invested INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE series ADD COLUMN max_progress REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE notifications ADD COLUMN detail TEXT NOT NULL DEFAULT ''`,
	} {
		_, _ = conn.Exec(stmt)
	}
	return d, nil
}

func (d *DB) Close() error { return d.sql.Close() }

// ---------- payloads ----------

// PutPayload stores a series result and refreshes its volume rows. Volume rows
// keep their first_seen so a later notification run can tell what is new.
func (d *DB) PutPayload(p *Payload) error {
	if p == nil || p.SeriesID == "" {
		return errors.New("empty payload")
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}

	d.writeMu.Lock()
	defer d.writeMu.Unlock()

	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := nowUnix()
	if p.FetchedAt == 0 {
		p.FetchedAt = now
	}
	status := p.Status
	if status == "" {
		status = "ok"
	}

	if _, err := tx.Exec(`
		INSERT INTO series (id, library_id, name, author, status, fetched_at, checked_at, last_error, payload)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			library_id = excluded.library_id,
			name       = excluded.name,
			author     = excluded.author,
			status     = excluded.status,
			fetched_at = excluded.fetched_at,
			checked_at = excluded.checked_at,
			last_error = excluded.last_error,
			payload    = excluded.payload`,
		p.SeriesID, p.LibraryID, p.SeriesName, p.Author, status, p.FetchedAt, now, "", string(body)); err != nil {
		return err
	}

	type vol struct {
		asin, seqLabel, title, kind, release, narrators, imageURL string
		seq                                                       float64
		runtime                                                   int
	}
	var vols []vol
	add := func(list []Book, kind string) {
		for _, b := range list {
			seq, _ := sequenceFloat(b.Sequence)
			vols = append(vols, vol{
				asin: b.ASIN, seqLabel: b.Sequence, title: b.Title, kind: kind,
				release: b.ReleaseDate, runtime: b.RuntimeMin,
				narrators: strings.Join(b.Narrators, ", "), imageURL: b.ImageURL, seq: seq,
			})
		}
	}
	add(p.Missing, "missing")
	add(p.Upcoming, "upcoming")

	for _, v := range vols {
		if v.asin == "" {
			continue
		}
		if _, err := tx.Exec(`
			INSERT INTO volumes (series_id, asin, seq, seq_label, title, kind, release_date,
			                     runtime_min, narrators, image_url, first_seen, last_seen)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(series_id, asin) DO UPDATE SET
				seq          = excluded.seq,
				seq_label    = excluded.seq_label,
				title        = excluded.title,
				kind         = excluded.kind,
				release_date = excluded.release_date,
				runtime_min  = excluded.runtime_min,
				narrators    = excluded.narrators,
				image_url    = excluded.image_url,
				last_seen    = excluded.last_seen`,
			p.SeriesID, v.asin, v.seq, v.seqLabel, v.title, v.kind, v.release,
			v.runtime, v.narrators, v.imageURL, now, now); err != nil {
			return err
		}
	}

	// Volumes that vanished from Audible (or became owned) go away.
	if _, err := tx.Exec(`DELETE FROM volumes WHERE series_id = ? AND last_seen < ?`, p.SeriesID, now); err != nil {
		return err
	}

	return tx.Commit()
}

// GetPayload returns the stored series result, or nil when unknown.
func (d *DB) GetPayload(seriesID string) (*Payload, error) {
	var body string
	err := d.sql.QueryRow(`SELECT payload FROM series WHERE id = ?`, seriesID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if body == "" {
		return nil, nil
	}
	var p Payload
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// MarkSeriesError records a failed refresh without dropping what we already know.
func (d *DB) MarkSeriesError(seriesID, msg string) {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	_, _ = d.sql.Exec(`UPDATE series SET checked_at = ?, last_error = ? WHERE id = ?`, nowUnix(), msg, seriesID)
}

// SeriesDue lists series that have not been checked within ttl, oldest first.
func (d *DB) SeriesDue(ttl int64, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 50
	}
	cutoff := nowUnix() - ttl
	rows, err := d.sql.Query(`SELECT id FROM series WHERE checked_at < ? ORDER BY checked_at ASC LIMIT ?`, cutoff, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// KnownSeries reports every series id we have stored (used to detect new ones).
func (d *DB) KnownSeries() ([]string, error) {
	rows, err := d.sql.Query(`SELECT id FROM series`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SeriesRow is the compact series view the MCP tools work from.
type SeriesRow struct {
	ID        string
	LibraryID string
	Name      string
	Author    string
	Status    string
	FetchedAt int64
	CheckedAt int64
	Invested  bool
	Progress  float64
}

// SeriesRows returns every series ordered by name.
func (d *DB) SeriesRows() ([]SeriesRow, error) {
	rows, err := d.sql.Query(`SELECT id, library_id, name, author, status, fetched_at, checked_at, invested, max_progress FROM series ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeriesRow
	for rows.Next() {
		var r SeriesRow
		var invested int
		if err := rows.Scan(&r.ID, &r.LibraryID, &r.Name, &r.Author, &r.Status, &r.FetchedAt, &r.CheckedAt, &invested, &r.Progress); err != nil {
			continue
		}
		r.Invested = invested != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// AllPayloads returns every stored series result (with its owned/missing/upcoming lists).
func (d *DB) AllPayloads() ([]*Payload, error) {
	rows, err := d.sql.Query(`SELECT payload FROM series WHERE payload <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Payload
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			continue
		}
		var p Payload
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			continue
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}

// Stats returns row counts for the health endpoint.
func (d *DB) Stats() (series, volumes int) {
	_ = d.sql.QueryRow(`SELECT COUNT(*) FROM series`).Scan(&series)
	_ = d.sql.QueryRow(`SELECT COUNT(*) FROM volumes`).Scan(&volumes)
	return series, volumes
}

// EnsureSeries inserts an empty row so the worker knows the series exists.
func (d *DB) EnsureSeries(id, libraryID, name string) error {
	if id == "" {
		return errors.New("empty series id")
	}
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	_, err := d.sql.Exec(`
		INSERT INTO series (id, library_id, name, status, fetched_at, checked_at)
		VALUES (?, ?, ?, 'pending', 0, 0)
		ON CONFLICT(id) DO NOTHING`, id, libraryID, name)
	return err
}

// ImageURL looks a cover URL up in the volume table.
func (d *DB) ImageURL(asin string) (string, bool) {
	if asin == "" {
		return "", false
	}
	var u string
	err := d.sql.QueryRow(`SELECT image_url FROM volumes WHERE asin = ? AND image_url <> '' LIMIT 1`, asin).Scan(&u)
	if err != nil || u == "" {
		return "", false
	}
	return u, true
}

// ImportJSONDir imports the pre-SQLite cache (series/<id>.json) once, so an
// upgrade keeps working without a cold start.
func (d *DB) ImportJSONDir(seriesDir string) int {
	files, _ := filepath.Glob(filepath.Join(seriesDir, "*.json"))
	n := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var p Payload
		if json.Unmarshal(data, &p) != nil || p.SeriesID == "" || p.Version != cacheVersion {
			continue
		}
		if err := d.PutPayload(&p); err != nil {
			continue
		}
		n++
	}
	return n
}

// TouchSeries records a successful check even when nothing changed.
func (d *DB) TouchSeries(seriesID string) {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	_, _ = d.sql.Exec(`UPDATE series SET checked_at = ? WHERE id = ?`, nowUnix(), seriesID)
}

// HadCheck reports whether this series has been checked before, i.e. whether the
// volume rows we have are a real baseline rather than a first scan.
func (d *DB) HadCheck(seriesID string) bool {
	var checked int64
	_ = d.sql.QueryRow(`SELECT checked_at FROM series WHERE id = ?`, seriesID).Scan(&checked)
	return checked > 0
}

// SetInvestment records how far the watched user is into this series.
func (d *DB) SetInvestment(seriesID string, invested bool, progress float64) {
	flag := 0
	if invested {
		flag = 1
	}
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	_, _ = d.sql.Exec(`UPDATE series SET invested = ?, max_progress = ? WHERE id = ?`, flag, progress, seriesID)
}

// IsInvested reports whether the watched user started a book in this series.
func (d *DB) IsInvested(seriesID string) bool {
	var n int
	_ = d.sql.QueryRow(`SELECT invested FROM series WHERE id = ?`, seriesID).Scan(&n)
	return n == 1
}

// volumeState is the slice of a volume row the notification diff needs.
type volumeState struct {
	Kind        string
	ReleaseDate string
	Title       string
	SeqLabel    string
}

// VolumeStates returns the volumes stored for a series (before a refresh).
func (d *DB) VolumeStates(seriesID string) map[string]volumeState {
	out := map[string]volumeState{}
	rows, err := d.sql.Query(`SELECT asin, kind, release_date, title, seq_label FROM volumes WHERE series_id = ?`, seriesID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var asin string
		var v volumeState
		if err := rows.Scan(&asin, &v.Kind, &v.ReleaseDate, &v.Title, &v.SeqLabel); err != nil {
			continue
		}
		out[asin] = v
	}
	return out
}

// EnqueueNotification records one pending notification; duplicates are ignored.
// detail carries kind-specific extras (e.g. the previous release date of a move).
func (d *DB) EnqueueNotification(seriesID, asin, kind, seriesName, title, seqLabel, releaseDate, detail string) bool {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	res, err := d.sql.Exec(`
		INSERT INTO notifications (series_id, asin, kind, series_name, title, seq_label, release_date, detail, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(asin, kind) DO NOTHING`,
		seriesID, asin, kind, seriesName, title, seqLabel, releaseDate, detail, nowUnix())
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// Notification is one queued push.
type Notification struct {
	ID          int64
	SeriesID    string
	ASIN        string
	Kind        string
	SeriesName  string
	Title       string
	SeqLabel    string
	ReleaseDate string
	Detail      string
	SentAt      int64
	// Joined from volumes / series for message composition.
	LibraryID  string
	ImageURL   string
	RuntimeMin int
	Narrators  string
}

// RecentNotifications returns the latest delivered notifications, newest first.
func (d *DB) RecentNotifications(limit int) []Notification {
	if limit <= 0 {
		limit = 20
	}
	rows, err := d.sql.Query(`
		SELECT series_name, title, kind, seq_label, release_date, detail, sent_at
		FROM notifications WHERE sent_at > 0 ORDER BY sent_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.SeriesName, &n.Title, &n.Kind, &n.SeqLabel, &n.ReleaseDate, &n.Detail, &n.SentAt); err != nil {
			continue
		}
		out = append(out, n)
	}
	return out
}

// PendingNotifications returns unsent notifications, oldest first, with the
// cover/runtime and library id needed to compose the message.
func (d *DB) PendingNotifications(limit int) []Notification {
	rows, err := d.sql.Query(`
		SELECT n.id, n.series_id, n.asin, n.kind, n.series_name, n.title, n.seq_label,
		       n.release_date, n.detail,
		       COALESCE(s.library_id, ''), COALESCE(v.image_url, ''),
		       COALESCE(v.runtime_min, 0), COALESCE(v.narrators, '')
		FROM notifications n
		  LEFT JOIN series s ON s.id = n.series_id
		  LEFT JOIN volumes v ON v.series_id = n.series_id AND v.asin = n.asin
		WHERE n.sent_at = 0 ORDER BY n.id ASC LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.SeriesID, &n.ASIN, &n.Kind, &n.SeriesName, &n.Title,
			&n.SeqLabel, &n.ReleaseDate, &n.Detail, &n.LibraryID, &n.ImageURL,
			&n.RuntimeMin, &n.Narrators); err != nil {
			continue
		}
		out = append(out, n)
	}
	return out
}

// MarkNotificationSent removes a queued notification once delivered.
func (d *DB) MarkNotificationSent(id int64, errMsg string) {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	_, _ = d.sql.Exec(`UPDATE notifications SET sent_at = ?, error = ? WHERE id = ?`, nowUnix(), errMsg, id)
}

// NotificationsSentSince counts deliveries after a timestamp (daily cap).
func (d *DB) NotificationsSentSince(ts int64) int {
	var n int
	_ = d.sql.QueryRow(`SELECT COUNT(*) FROM notifications WHERE sent_at >= ? AND error = ''`, ts).Scan(&n)
	return n
}
