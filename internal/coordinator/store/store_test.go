package store

import (
	"errors"
	"strings"
	"testing"
)

func TestStore_PutGetDeleteAndReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(BucketLearner, "linucb"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing key: err = %v", err)
	}
	if err := s.Put(BucketLearner, "linucb", []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(dir) // a restarted coordinator
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get(BucketLearner, "linucb")
	if err != nil || string(got) != `{"v":1}` {
		t.Fatalf("after reopen: %q, %v", got, err)
	}
	if err := s.Delete(BucketLearner, "linucb"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(BucketLearner, "linucb"); !errors.Is(err, ErrNotFound) {
		t.Fatal("deleted key still present")
	}
}

func TestStore_SecondCoordinatorFailsFast(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "in use by another coordinator") {
		t.Fatalf("second open: err = %v", err)
	}
}

func TestStore_ApplyForEachClear(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Apply(BucketTasks, map[string][]byte{"a": []byte("1"), "b": []byte("2"), "c": []byte("3")}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(BucketTasks, map[string][]byte{"c": []byte("33")}, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	if err := s.ForEach(BucketTasks, func(k, v []byte) error { got[string(k)] = string(v); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["b"] != "2" || got["c"] != "33" {
		t.Fatalf("after apply: %v", got)
	}
	if n, _ := s.Count(BucketTasks); n != 2 {
		t.Fatalf("count = %d", n)
	}
	if err := s.ClearBucket(BucketTasks); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Count(BucketTasks); n != 0 {
		t.Fatalf("count after clear = %d", n)
	}
	if err := s.Put(BucketTasks, "d", []byte("4")); err != nil {
		t.Fatal("bucket unusable after clear:", err)
	}
}
