// Package lease signs and verifies the coordinator's permission for one
// worker to run one task. In direct mode the client sends the source to the
// worker itself; the lease lets the worker check that the coordinator
// actually scheduled that task there, so a client cannot skip scheduling
// (or a stranger use the worker) by calling it directly.
//
// A lease is "<task>.<worker>.<expiry unix seconds>.<hex HMAC-SHA256>" keyed
// with the cluster's shared auth token. It carries no secret and is only
// valid for the named task, on the named worker, until it expires.
package lease

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrMissing is returned when a lease is required but none was sent.
	ErrMissing = errors.New("lease required")
	// ErrInvalid is returned for a malformed or forged lease.
	ErrInvalid = errors.New("invalid lease")
	// ErrExpired is returned for a lease past its expiry.
	ErrExpired = errors.New("lease expired")
	// ErrMismatch is returned for a valid lease issued for another task or worker.
	ErrMismatch = errors.New("lease issued for another task or worker")
)

// Sign returns a lease for taskID on workerID valid until expires.
func Sign(key []byte, taskID, workerID string, expires time.Time) string {
	payload := strings.Join([]string{enc(taskID), enc(workerID), strconv.FormatInt(expires.Unix(), 10)}, ".")
	return payload + "." + mac(key, payload)
}

// Verify checks that lease was signed with key for taskID on workerID and
// has not expired at now.
func Verify(key []byte, lease, taskID, workerID string, now time.Time) error {
	if lease == "" {
		return ErrMissing
	}
	i := strings.LastIndexByte(lease, '.')
	if i < 0 {
		return ErrInvalid
	}
	payload, sig := lease[:i], lease[i+1:]
	if !hmac.Equal([]byte(sig), []byte(mac(key, payload))) {
		return ErrInvalid
	}
	parts := strings.Split(payload, ".")
	if len(parts) != 3 {
		return ErrInvalid
	}
	task, terr := dec(parts[0])
	worker, werr := dec(parts[1])
	expiry, eerr := strconv.ParseInt(parts[2], 10, 64)
	if terr != nil || werr != nil || eerr != nil {
		return ErrInvalid
	}
	if task != taskID || worker != workerID {
		return fmt.Errorf("%w: lease for task %q on %q", ErrMismatch, task, worker)
	}
	if now.Unix() > expiry {
		return ErrExpired
	}
	return nil
}

func mac(key []byte, payload string) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("hybridgrid-lease-v1\x00"))
	h.Write([]byte(payload))
	return hex.EncodeToString(h.Sum(nil))
}

// IDs may contain dots; encode them so the fields split unambiguously.
func enc(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func dec(s string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return string(b), err
}
