// S4 probe: pure-Go SQLite (modernc, no cgo) reading the app's existing
// gui_state.sqlite3 read-only, plus a write round-trip on a COPY of it.
package main

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

func main() {
	src := filepath.Join(os.Getenv("LOCALAPPDATA"), "TikTokLiveRecorder", "gui_state.sqlite3")
	if _, err := os.Stat(src); err != nil {
		fmt.Println("SKIP: db not found at", src)
		return
	}
	dsn := "file:" + filepath.ToSlash(src) + "?mode=ro"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		panic(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		panic(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	fmt.Println("tables:", tables)
	for _, t := range tables {
		var c int
		err := db.QueryRow(`SELECT COUNT(*) FROM "` + t + `"`).Scan(&c)
		if err != nil {
			fmt.Printf("  %s: count error %v\n", t, err)
			continue
		}
		fmt.Printf("  %s: %d rows\n", t, c)
	}

	// Write round-trip on a copy only.
	tmp := filepath.Join(os.TempDir(), "s4-copy.sqlite3")
	in, err := os.Open(src)
	if err != nil {
		panic(err)
	}
	out, err := os.Create(tmp)
	if err != nil {
		panic(err)
	}
	_, _ = io.Copy(out, in)
	in.Close()
	out.Close()
	db2, err := sql.Open("sqlite", tmp)
	if err != nil {
		panic(err)
	}
	defer db2.Close()
	if _, err := db2.Exec(`CREATE TABLE IF NOT EXISTS _spike_write(id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		panic(err)
	}
	if _, err := db2.Exec(`INSERT INTO _spike_write(v) VALUES('ok')`); err != nil {
		panic(err)
	}
	var v string
	if err := db2.QueryRow(`SELECT v FROM _spike_write ORDER BY id DESC LIMIT 1`).Scan(&v); err != nil {
		panic(err)
	}
	fmt.Println("write-roundtrip on copy:", v)
	_ = os.Remove(tmp)
	fmt.Println("S4 OK")
}
