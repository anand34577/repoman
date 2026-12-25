package main

import (
	"database/sql"
	"sync"
)

// DB is the server's database. SQLite has one writer at a time and lets the others poll for their turn, first come
// or not: under load, one of them could wait past the busy timeout and fail with "database is locked". Here
// they queue for a mutex instead, which Go hands to whoever has waited longest. Reads don't wait.
//
// Between Begin and Commit or Rollback, write only through the transaction: DB.Exec would wait for itself.
type DB struct {
	*sql.DB
	write sync.Mutex
}

func (d *DB) Exec(query string, args ...any) (sql.Result, error) {
	d.write.Lock()
	defer d.write.Unlock()
	return d.DB.Exec(query, args...)
}

func (d *DB) Begin() (*Tx, error) {
	d.write.Lock()
	tx, err := d.DB.Begin()
	if err != nil {
		d.write.Unlock()
		return nil, err
	}
	return &Tx{Tx: tx, done: sync.OnceFunc(d.write.Unlock)}, nil
}

// Tx gives up the turn to write when it ends.
type Tx struct {
	*sql.Tx
	done func()
}

func (t *Tx) Commit() error {
	defer t.done()
	return t.Tx.Commit()
}

func (t *Tx) Rollback() error {
	defer t.done()
	return t.Tx.Rollback()
}
