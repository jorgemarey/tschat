package store

import (
	"database/sql"
	"encoding/json"
	"time"

	_ "modernc.org/sqlite"

	"github.com/jorgemarey/tschat/internal/proto"
)

// SQLite is a Store backed by a single SQLite file (pure Go driver, no cgo).
type SQLite struct {
	db *sql.DB
}

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS messages (
	room      TEXT    NOT NULL,
	id        INTEGER NOT NULL,
	from_user TEXT    NOT NULL,
	body      TEXT    NOT NULL,
	ts        INTEGER NOT NULL,
	file      TEXT,              -- JSON proto.FileInfo, NULL without attachment
	PRIMARY KEY (room, id)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS names (
	name TEXT PRIMARY KEY,
	key  TEXT NOT NULL
);
`

// OpenSQLite opens (creating if needed) the SQLite database at path.
func OpenSQLite(path string) (*SQLite, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	// A single connection serializes writers and keeps ID assignment simple.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(sqliteSchema); err != nil {
		db.Close()
		return nil, err
	}
	return &SQLite{db: db}, nil
}

func (s *SQLite) Append(room string, m proto.Message, max int) (proto.Message, []proto.Message, error) {
	if room == "" {
		return m, nil, errEmptyRoom
	}
	var fileJSON sql.NullString
	if m.File != nil {
		b, err := json.Marshal(m.File)
		if err != nil {
			return m, nil, err
		}
		fileJSON = sql.NullString{String: string(b), Valid: true}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return m, nil, err
	}
	defer tx.Rollback()
	var id uint64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id), 0) + 1 FROM messages WHERE room = ?`, room).Scan(&id); err != nil {
		return m, nil, err
	}
	m.ID = id
	m.Room = room
	if _, err := tx.Exec(`INSERT INTO messages (room, id, from_user, body, ts, file) VALUES (?, ?, ?, ?, ?, ?)`,
		room, id, m.From, m.Body, m.TS.UnixNano(), fileJSON); err != nil {
		return m, nil, err
	}
	var pruned []proto.Message
	if max > 0 && id > uint64(max) {
		cutoff := id - uint64(max)
		rows, err := tx.Query(`SELECT id, from_user, body, ts, file FROM messages WHERE room = ? AND id <= ? AND file IS NOT NULL`, room, cutoff)
		if err != nil {
			return m, nil, err
		}
		pruned, err = scanMessages(rows, room)
		if err != nil {
			return m, nil, err
		}
		if _, err := tx.Exec(`DELETE FROM messages WHERE room = ? AND id <= ?`, room, cutoff); err != nil {
			return m, nil, err
		}
	}
	return m, pruned, tx.Commit()
}

func scanMessages(rows *sql.Rows, room string) ([]proto.Message, error) {
	defer rows.Close()
	var out []proto.Message
	for rows.Next() {
		m := proto.Message{Room: room}
		var ts int64
		var file sql.NullString
		if err := rows.Scan(&m.ID, &m.From, &m.Body, &ts, &file); err != nil {
			return nil, err
		}
		m.TS = time.Unix(0, ts).UTC()
		if file.Valid {
			m.File = new(proto.FileInfo)
			if err := json.Unmarshal([]byte(file.String), m.File); err != nil {
				return nil, err
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *SQLite) History(room string, n int) ([]proto.Message, error) {
	if n <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT id, from_user, body, ts, file FROM (
		SELECT id, from_user, body, ts, file FROM messages WHERE room = ? ORDER BY id DESC LIMIT ?
	) ORDER BY id ASC`, room, n)
	if err != nil {
		return nil, err
	}
	return scanMessages(rows, room)
}

func (s *SQLite) ClaimName(name, key string) (string, error) {
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO names (name, key) VALUES (?, ?)`, name, key); err != nil {
		return "", err
	}
	var owner string
	err := s.db.QueryRow(`SELECT key FROM names WHERE name = ?`, name).Scan(&owner)
	return owner, err
}

func (s *SQLite) Close() error { return s.db.Close() }
