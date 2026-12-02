// Package store is the coordinator's embedded database: one bbolt file
// (coord.db in --data-dir) holding the state a coordinator restart must not
// lose, one bucket per kind of data. Today that is the scheduler's learned
// state; build history, quarantine and circuit state can move here too.
package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

// FileName is the database file inside the data directory.
const FileName = "coord.db"

// Buckets.
const (
	// BucketLearner holds each scheduler's learned state, keyed by
	// scheduler name.
	BucketLearner = "learner"
	// BucketTasks holds the dashboard's task history, one record per
	// task id; BucketTaskMeta its build labels.
	BucketTasks    = "tasks"
	BucketTaskMeta = "task_meta"
	// BucketConsole holds compile output (stdout/stderr) per task id.
	BucketConsole = "console"
	// BucketCounters holds the coordinator's running totals.
	BucketCounters = "counters"
	BucketSettings = "settings"
)

var allBuckets = []string{BucketLearner, BucketTasks, BucketTaskMeta, BucketConsole, BucketCounters, BucketSettings}

// ErrNotFound is returned by Get for a missing key.
var ErrNotFound = errors.New("not found")

// openTimeout bounds waiting for the file lock: a second coordinator
// pointed at the same data dir fails fast instead of hanging.
const openTimeout = 2 * time.Second

// Store is an open coordinator database.
type Store struct {
	db *bolt.DB
}

// Open opens (creating if needed) the database in dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create data dir %s: %w", dir, err)
	}
	path := filepath.Join(dir, FileName)
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: openTimeout})
	if errors.Is(err, bolt.ErrTimeout) {
		return nil, fmt.Errorf("%s is in use by another coordinator (use a different --data-dir)", path)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to open %s: %w", path, err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		for _, b := range allBuckets {
			if _, err := tx.CreateBucketIfNotExists([]byte(b)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to initialize %s: %w", path, err)
	}
	return &Store{db: db}, nil
}

// Path is the database file.
func (s *Store) Path() string { return s.db.Path() }

// Get returns a copy of the value of key in bucket, or ErrNotFound.
func (s *Store) Get(bucket, key string) ([]byte, error) {
	var out []byte
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucket))
		if b == nil {
			return ErrNotFound
		}
		v := b.Get([]byte(key))
		if v == nil {
			return ErrNotFound
		}
		out = append([]byte(nil), v...) // v is only valid inside the transaction
		return nil
	})
	return out, err
}

// Put stores value under key in bucket, durably (bbolt syncs on commit).
func (s *Store) Put(bucket, key string, value []byte) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(bucket))
		if err != nil {
			return err
		}
		return b.Put([]byte(key), value)
	})
}

// Delete removes key from bucket; a missing key is not an error.
func (s *Store) Delete(bucket, key string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if b := tx.Bucket([]byte(bucket)); b != nil {
			return b.Delete([]byte(key))
		}
		return nil
	})
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// ForEach calls fn for every key of bucket, in key order. The slices are
// only valid during the call.
func (s *Store) ForEach(bucket string, fn func(key, value []byte) error) error {
	return s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucket))
		if b == nil {
			return nil
		}
		return b.ForEach(fn)
	})
}

// Apply writes puts and removes deletes in bucket in one transaction (one
// disk sync), for callers that batch many small changes.
func (s *Store) Apply(bucket string, puts map[string][]byte, deletes []string) error {
	if len(puts) == 0 && len(deletes) == 0 {
		return nil
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(bucket))
		if err != nil {
			return err
		}
		for _, k := range deletes {
			if err := b.Delete([]byte(k)); err != nil {
				return err
			}
		}
		for k, v := range puts {
			if err := b.Put([]byte(k), v); err != nil {
				return err
			}
		}
		return nil
	})
}

// ClearBucket removes every key of bucket.
func (s *Store) ClearBucket(bucket string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte(bucket)) != nil {
			if err := tx.DeleteBucket([]byte(bucket)); err != nil {
				return err
			}
		}
		_, err := tx.CreateBucket([]byte(bucket))
		return err
	})
}

// Count returns the number of keys in bucket.
func (s *Store) Count(bucket string) (int, error) {
	n := 0
	err := s.db.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket([]byte(bucket)); b != nil {
			n = b.Stats().KeyN
		}
		return nil
	})
	return n, err
}

// SizeBytes is the size of the database file.
func (s *Store) SizeBytes() int64 {
	var n int64
	_ = s.db.View(func(tx *bolt.Tx) error {
		n = tx.Size()
		return nil
	})
	return n
}
