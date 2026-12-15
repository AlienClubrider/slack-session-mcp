package creds

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"

	"github.com/go-sqlite/sqlite3"
)

// readSQLiteTable reads the named columns of every row in a table. The file
// and its -wal file are read into memory (browsers keep both open), the WAL's
// committed pages are applied, and the copy is parsed there. fallback gives
// the column positions to use if the CREATE TABLE text can't be parsed.
func readSQLiteTable(path, table string, cols []string, fallback []int) (rows [][]any, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if wal, werr := os.ReadFile(path + "-wal"); werr == nil {
		data = applyWAL(data, wal)
	}
	defer func() {
		// The parser is small and old; a schema it doesn't expect must not
		// crash the server.
		if r := recover(); r != nil {
			rows, err = nil, fmt.Errorf("could not parse %s: %v", path, r)
		}
	}()
	db, err := sqlite3.OpenFrom(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	idx := fallback
	for _, t := range db.Tables() {
		if t.Name() != table {
			continue
		}
		if found := columnIndexes(t.Columns(), cols); found != nil {
			idx = found
		}
	}
	err = db.VisitTableRecords(table, func(_ *int64, rec sqlite3.Record) error {
		row := make([]any, len(idx))
		for i, j := range idx {
			if j < len(rec.Values) {
				row[i] = rec.Values[j]
			}
		}
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func columnIndexes(have []sqlite3.Column, want []string) []int {
	out := make([]int, len(want))
	for i, w := range want {
		out[i] = -1
		for j := range have {
			if have[j].Name() == w {
				out[i] = j
				break // later matches come from constraint clauses
			}
		}
		if out[i] < 0 {
			return nil
		}
	}
	return out
}

// applyWAL copies committed frames from a SQLite write-ahead log onto the
// database image. Frames from an older WAL generation (different salts) and
// frames after the last commit are ignored.
func applyWAL(db, wal []byte) []byte {
	const walHeader, frameHeader = 32, 24
	if len(wal) < walHeader || len(db) < 100 {
		return db
	}
	magic := binary.BigEndian.Uint32(wal[0:4])
	if magic != 0x377f0682 && magic != 0x377f0683 {
		return db
	}
	pageSize := int(binary.BigEndian.Uint32(wal[8:12]))
	if pageSize < 512 || pageSize > 65536 {
		return db
	}
	salt1, salt2 := wal[16:20], wal[20:24]

	out := append([]byte(nil), db...)
	pending := map[uint32][]byte{}
	var committedSize uint32
	for off := walHeader; off+frameHeader+pageSize <= len(wal); off += frameHeader + pageSize {
		h := wal[off : off+frameHeader]
		if !bytes.Equal(h[8:12], salt1) || !bytes.Equal(h[12:16], salt2) {
			break
		}
		pg := binary.BigEndian.Uint32(h[0:4])
		pending[pg] = wal[off+frameHeader : off+frameHeader+pageSize]
		if commit := binary.BigEndian.Uint32(h[4:8]); commit != 0 {
			need := int(commit) * pageSize
			if len(out) < need {
				out = append(out, make([]byte, need-len(out))...)
			}
			for p, page := range pending {
				start := int(p-1) * pageSize
				if start+pageSize <= len(out) {
					copy(out[start:], page)
				}
			}
			out = out[:need]
			pending = map[uint32][]byte{}
			committedSize = commit
		}
	}
	if committedSize != 0 {
		binary.BigEndian.PutUint32(out[28:32], committedSize)
	}
	return out
}
