// Package buildtimeout resolves how long one project build (Flutter,
// Unity) may run on a worker, and how long the client waits for it.
//
// The two must agree. The coordinator gives a direct project build twice
// the build timeout plus a grace period (the client also uploads the
// project and downloads the outputs in that time), so a client that stops
// waiting sooner cancels a build the worker was still allowed to finish.
package buildtimeout

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Env overrides the default build timeout when --build-timeout is not
// given; hgbuild.yaml's build_timeout sets it.
const Env = "HG_BUILD_TIMEOUT"

// FlagName is the per-command flag that sets the build timeout.
const FlagName = "build-timeout"

// waitMargin is added on top of the coordinator's own allowance (twice the
// build timeout plus a 30 s grace) so the coordinator's answer, not the
// client's deadline, ends a build that runs out of time.
const waitMargin = time.Minute

// Resolve picks the build timeout: the flag when it was set, else Env,
// else def. A value that is not a positive duration is an error.
func Resolve(flag time.Duration, flagSet bool, def time.Duration) (time.Duration, error) {
	if flagSet {
		if flag <= 0 {
			return 0, fmt.Errorf("invalid --%s %v: must be positive", FlagName, flag)
		}
		return flag, nil
	}
	value := strings.TrimSpace(os.Getenv(Env))
	if value == "" {
		return def, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid %s %q: must be a positive duration such as 45m", Env, value)
	}
	return d, nil
}

// Wait is how long the client waits for a build allowed to run for build
// on the worker: upload, build and download, plus a margin.
func Wait(build time.Duration) time.Duration {
	return 2*build + waitMargin
}
