//go:build !windows

package build

import (
	"testing"

	"github.com/h3nr1-d14z/hybridgrid/internal/cli/fallback"
)

func TestAcquireHedgeSlot(t *testing.T) {
	dir := t.TempDir()
	release1, ok := acquireHedgeSlot(dir, 2)
	if !ok {
		t.Fatal("first slot not granted")
	}
	release2, ok := acquireHedgeSlot(dir, 2)
	if !ok {
		t.Fatal("second slot not granted")
	}
	if _, ok := acquireHedgeSlot(dir, 2); ok {
		t.Fatal("a third hedge got a slot out of two")
	}
	release1()
	release3, ok := acquireHedgeSlot(dir, 2)
	if !ok {
		t.Fatal("a released slot was not granted again")
	}
	release2()
	release3()
}

func TestLocalHedge_OnlyWhenLocalCompileIsPossible(t *testing.T) {
	enabled := fallback.New(fallback.Config{Enabled: true})
	disabled := fallback.New(fallback.Config{Enabled: false})
	tests := []struct {
		name string
		s    *Service
		req  *Request
		want bool
	}{
		{name: "local fallback available", s: &Service{hedgeDir: t.TempDir(), fallback: enabled}, req: &Request{}, want: true},
		{name: "local fallback disabled", s: &Service{hedgeDir: t.TempDir(), fallback: disabled}, req: &Request{}},
		{name: "cross-arch compile", s: &Service{hedgeDir: t.TempDir(), fallback: enabled}, req: &Request{RawCrossArch: true}},
		{name: "no hedge dir", s: &Service{fallback: enabled}, req: &Request{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.s.localHedge(tt.req, []byte("int x;")) != nil; got != tt.want {
				t.Errorf("localHedge != nil is %v, want %v", got, tt.want)
			}
		})
	}
}
