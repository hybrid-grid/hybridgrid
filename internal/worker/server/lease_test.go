package server

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/lease"
)

func TestCompile_RequireLease(t *testing.T) {
	key := "cluster-secret"
	s := &Server{
		config:       Config{MaxConcurrent: 1, RequireLease: true, LeaseKey: key},
		capabilities: &pb.WorkerCapabilities{WorkerId: "w1"},
	}
	valid := lease.Sign([]byte(key), "t1", "w1", time.Now().Add(time.Minute))
	for name, l := range map[string]string{
		"none":         "",
		"forged":       lease.Sign([]byte("guess"), "t1", "w1", time.Now().Add(time.Minute)),
		"other worker": lease.Sign([]byte(key), "t1", "w2", time.Now().Add(time.Minute)),
		"expired":      lease.Sign([]byte(key), "t1", "w1", time.Now().Add(-time.Minute)),
	} {
		_, err := s.Compile(context.Background(), &pb.CompileRequest{TaskId: "t1", Lease: l})
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s: err = %v, want PermissionDenied", name, err)
		}
	}
	if err := s.checkLease(&pb.CompileRequest{TaskId: "t1", Lease: valid}); err != nil {
		t.Fatalf("valid lease rejected: %v", err)
	}

	s.config.RequireLease = false
	if err := s.checkLease(&pb.CompileRequest{TaskId: "t1"}); err != nil {
		t.Fatalf("lease enforced while not required: %v", err)
	}
}
