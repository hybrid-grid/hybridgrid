package blobcache

import (
	"strings"
	"testing"
)

func TestCache_Clear(t *testing.T) {
	c, err := New(Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"aa", "bb", "cc"} {
		if err := c.Put(k, strings.NewReader("data-"+k)); err != nil {
			t.Fatal(err)
		}
	}
	if st := c.Stats(); st.Entries != 3 || st.TotalBytes == 0 {
		t.Fatalf("before: %+v", st)
	}
	if err := c.Clear(); err != nil {
		t.Fatal(err)
	}
	if st := c.Stats(); st.Entries != 0 || st.TotalBytes != 0 || c.Has("aa") {
		t.Fatalf("after clear: %+v", st)
	}
	if err := c.Put("dd", strings.NewReader("x")); err != nil || !c.Has("dd") {
		t.Fatal("cache unusable after clear")
	}
}
