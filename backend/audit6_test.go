package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Other writers (audit entries, download counts, tokens) must never make a repository deletion fail: a transaction
// that began by reading could not become a writer once somebody else had committed ("database is locked (517)").
func TestDropRepoWhileOthersWrite(t *testing.T) {
	e := newEnv(t)
	const repos = 60
	for i := range repos {
		name := fmt.Sprintf("r%d", i)
		mkRepo(e, name, "raw", "hosted", nil)
		for f := range 3 {
			e.put(name, fmt.Sprintf("f%d.txt", f), "x")
		}
	}
	stop, idle := make(chan struct{}), make(chan struct{}, 4)
	for range cap(idle) {
		go func() {
			defer func() { idle <- struct{}{} }()
			for {
				select {
				case <-stop:
					return
				default:
					e.a.db.Exec(`INSERT INTO settings(key, value) VALUES('noise', '1') ON CONFLICT(key) DO UPDATE SET value=value+1`)
				}
			}
		}()
	}
	for i := range repos {
		name := fmt.Sprintf("r%d", i)
		r, err := e.a.getRepo(name)
		if err != nil {
			t.Fatal(err)
		}
		if list, err := e.a.deleteSome(1, "repo=?", name); err != nil || len(list) != 1 {
			t.Errorf("%s: deleting one file: %v", name, err)
		}
		done, err := e.a.startDrop(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-done
	}
	close(stop)
	for range cap(idle) {
		<-idle
	}
	var left int
	if err := e.a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM assets) + (SELECT COUNT(*) FROM repositories WHERE name LIKE 'r_' OR name LIKE 'r__')`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows left after the deletions (%v)", left, err)
	}
}

// A failing batch is tried again instead of leaving the repository half deleted until the next start.
func TestDropRepoRetries(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "tmp", "raw", "hosted", nil)
	e.put("tmp", "a.txt", "x")
	if _, err := e.a.db.Exec(`CREATE TRIGGER broken BEFORE DELETE ON assets BEGIN SELECT RAISE(ABORT, 'not now'); END`); err != nil {
		t.Fatal(err)
	}
	r, _ := e.a.getRepo("tmp")
	done, err := e.a.startDrop(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // the first attempt has failed by now
	if _, err := e.a.db.Exec(`DROP TRIGGER broken`); err != nil {
		t.Fatal(err)
	}
	<-done
	if n := strings.Count(fmt.Sprint(e.a.queryAssets("WHERE repo='tmp'")), "a.txt"); n != 0 {
		t.Errorf("the file is still there")
	}
}
