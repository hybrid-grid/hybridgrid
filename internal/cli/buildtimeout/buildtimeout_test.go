package buildtimeout

import (
	"testing"
	"time"
)

func TestResolve(t *testing.T) {
	const def = 20 * time.Minute
	tests := []struct {
		name    string
		flag    time.Duration
		flagSet bool
		env     string
		want    time.Duration
		wantErr bool
	}{
		{name: "default", want: def},
		{name: "env", env: "45m", want: 45 * time.Minute},
		{name: "env with spaces", env: " 1h ", want: time.Hour},
		{name: "flag wins over env", flag: 10 * time.Minute, flagSet: true, env: "45m", want: 10 * time.Minute},
		{name: "flag zero", flag: 0, flagSet: true, wantErr: true},
		{name: "flag negative", flag: -time.Minute, flagSet: true, wantErr: true},
		{name: "env invalid", env: "soon", wantErr: true},
		{name: "env zero", env: "0s", wantErr: true},
		{name: "unset flag value ignored", flag: 5 * time.Minute, want: def},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(Env, tt.env)
			got, err := Resolve(tt.flag, tt.flagSet, def)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Resolve() = %v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Resolve() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestWaitOutlastsCoordinator checks the client waits longer than the
// coordinator allows a direct build (2*timeout + 30 s grace), so the
// coordinator's answer arrives first.
func TestWaitOutlastsCoordinator(t *testing.T) {
	const coordinatorGrace = 30 * time.Second
	for _, build := range []time.Duration{time.Minute, 20 * time.Minute, 30 * time.Minute, 2 * time.Hour} {
		if got, coord := Wait(build), 2*build+coordinatorGrace; got <= coord {
			t.Errorf("Wait(%v) = %v, want more than the coordinator's %v", build, got, coord)
		}
	}
}
