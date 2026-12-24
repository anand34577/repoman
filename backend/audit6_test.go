package main

import (
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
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

// Transactions take the write lock when they begin. This is the situation behind the test above without the luck:
// somebody else writes between the first read and the first write of a transaction.
func TestTransactionsWaitTheirTurn(t *testing.T) {
	e := newEnv(t)
	tx, err := e.a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM settings`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	other := make(chan error, 1)
	go func() {
		_, err := e.a.db.Exec(`INSERT INTO settings(key, value) VALUES('other', '1')`)
		other <- err
	}()
	select {
	case err := <-other:
		t.Errorf("another write got in between (%v)", err)
		other <- err
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := tx.Exec(`INSERT INTO settings(key, value) VALUES('mine', '1')`); err != nil {
		t.Errorf("writing after reading: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Error(err)
	}
	if err := <-other; err != nil {
		t.Errorf("the write that waited: %v", err)
	}
}

// logWatch closes seen when a log line contains text, so a test can wait for something to happen instead of guessing how long it takes.
type logWatch struct {
	text string
	seen chan struct{}
	once sync.Once
}

func watchLog(t *testing.T, text string) *logWatch {
	w := &logWatch{text: text, seen: make(chan struct{})}
	old := log.Writer()
	log.SetOutput(w)
	t.Cleanup(func() { log.SetOutput(old) })
	return w
}

func (w *logWatch) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.text) {
		w.once.Do(func() { close(w.seen) })
	}
	return os.Stderr.Write(p)
}

func (e *testEnv) exec(statement string) {
	e.t.Helper()
	if _, err := e.a.db.Exec(statement); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) count(query string) (n int) {
	e.t.Helper()
	if err := e.a.db.QueryRow(query).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// Whichever step fails, the deletion is tried again; until it is done it is not reported as finished and the name is not free.
func TestDropRepoRetries(t *testing.T) {
	for _, table := range []string{"assets", "repositories"} {
		t.Run(table, func(t *testing.T) {
			e := newEnv(t)
			mkRepo(e, "tmp", "raw", "hosted", nil)
			e.put("tmp", "a.txt", "x")
			e.exec(`CREATE TRIGGER broken BEFORE DELETE ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'not now'); END`)
			failed := watchLog(t, "deleting repository tmp: ")
			if b := e.must("not finished yet", 200, "DELETE", "/api/repositories/tmp", nil, adm); !strings.Contains(b, `"deleting":true`) {
				t.Errorf("answer: %s", b)
			}
			select {
			case <-failed.seen:
			case <-time.After(10 * time.Second):
				t.Fatal("the first attempt did not fail")
			}
			e.must("the name is not free yet", 409, "POST", "/api/repositories", strings.NewReader(`{"name":"tmp","format":"raw","type":"hosted"}`), adm)
			e.exec(`DROP TRIGGER broken`)
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, busy := e.a.dropping.Load("tmp"); !busy {
					break
				} else if time.Now().After(deadline) {
					t.Fatal("the deletion was not tried again")
				}
			}
			if n := e.count(`SELECT (SELECT COUNT(*) FROM assets WHERE repo='tmp') + (SELECT COUNT(*) FROM repositories WHERE name='tmp')`); n != 0 {
				t.Errorf("%d rows left", n)
			}
		})
	}
}

// A file that arrives after the last batch must be deleted like the others, not dropped with the repository's row:
// its content would stay on disk.
func TestDropRepoLateUpload(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "tmp", "raw", "hosted", nil)
	x, err := e.a.putAsset("tmp", "late.txt", strings.NewReader("late"), assetMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if gone, err := e.a.dropEmptyRepo("tmp"); gone || err != nil {
		t.Fatalf("dropped a repository that still has a file (%v)", err)
	}
	e.must("delete", 204, "DELETE", "/api/repositories/tmp", nil, adm)
	if _, err := os.Stat(e.a.blobs.path(x.Blob)); !os.IsNotExist(err) {
		t.Errorf("the content is still on disk (%v)", err)
	}
}

// If a group cannot be saved the repository stays: a group that still lists it would let in a later one of the same name.
func TestDropRepoStillInGroup(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "tmp", "raw", "hosted", nil)
	mkRepo(e, "all", "raw", "group", map[string]any{"members": []string{"tmp"}})
	e.exec(`CREATE TRIGGER broken BEFORE UPDATE ON repositories WHEN NEW.name='all' BEGIN SELECT RAISE(ABORT, 'not now'); END`)
	e.must("group not saved", 500, "DELETE", "/api/repositories/tmp", nil, adm)
	e.must("still there", 200, "GET", "/api/repositories/tmp", nil, adm)
	e.exec(`DROP TRIGGER broken`)
	e.must("delete", 204, "DELETE", "/api/repositories/tmp", nil, adm)
	if g, err := e.a.getRepo("all"); err != nil || len(g.Members) != 0 {
		t.Errorf("group after the deletion: %+v (%v)", g, err)
	}
}

// Docker clients used to hear "accepted" or "manifest unknown" when the database refused to delete.
func TestDockerDeleteReportsErrors(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "img", "docker", "hosted", nil)
	sum := strings.Repeat("a", 64)
	for _, p := range []string{"app/manifests/v1", "app/manifests/sha256:" + sum, "app/blobs/sha256:" + sum} {
		if _, err := e.a.putAsset("img", p, strings.NewReader("{}"), assetMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	before := e.count(`SELECT COUNT(*) FROM assets WHERE repo='img'`)
	e.exec(`CREATE TRIGGER broken BEFORE DELETE ON assets BEGIN SELECT RAISE(ABORT, 'not now'); END`)
	e.must("tag", 500, "DELETE", "/v2/img/app/manifests/v1", nil, adm)
	e.must("layer", 500, "DELETE", "/v2/img/app/blobs/sha256:"+sum, nil, adm)
	e.exec(`DROP TRIGGER broken`)
	if n := e.count(`SELECT COUNT(*) FROM assets WHERE repo='img'`); n != before {
		t.Errorf("%d files, want %d", n, before)
	}
	e.must("tag", 202, "DELETE", "/v2/img/app/manifests/v1", nil, adm)
}
