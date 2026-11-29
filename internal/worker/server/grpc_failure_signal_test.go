package server

import (
	"context"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// A compiler missing on this worker is an environment failure: it must reach
// the coordinator as a gRPC status (so it can fail over to another worker),
// not as a FAILED response indistinguishable from a compile error.
func TestCompile_MissingCompilerIsFailedPrecondition(t *testing.T) {
	s := New(Config{Port: 0, MaxConcurrent: 4, DefaultTimeout: 5 * time.Second})

	resp, err := s.Compile(context.Background(), &pb.CompileRequest{
		TaskId:             "env-failure",
		PreprocessedSource: []byte("int main() {}"),
		Compiler:           "hg-nonexistent-compiler-xyz",
	})
	if err == nil {
		t.Fatalf("Compile returned a response (%v, %q), want a FailedPrecondition error", resp.GetStatus(), resp.GetStderr())
	}
	if got := status.Code(err); got != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition (err: %v)", got, err)
	}
	if got := s.failedTasks; got != 1 {
		t.Errorf("failedTasks = %d, want 1", got)
	}
}

// A compiler that runs and exits non-zero is a genuine compile failure: it
// stays a FAILED response carrying the exit code, so it is never retried.
func TestCompile_CompilerErrorStaysFailedResponse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX false(1)")
	}
	falsePath, err := exec.LookPath("false")
	if err != nil {
		t.Skip("false(1) not available")
	}
	s := New(Config{Port: 0, MaxConcurrent: 4, DefaultTimeout: 5 * time.Second})

	resp, err := s.Compile(context.Background(), &pb.CompileRequest{
		TaskId:             "compile-error",
		PreprocessedSource: []byte("int main() {"),
		Compiler:           falsePath,
	})
	if err != nil {
		t.Fatalf("Compile returned error %v, want a FAILED response", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_FAILED || resp.ExitCode == 0 {
		t.Fatalf("resp = %v exit %d, want FAILED with the compiler's non-zero exit code", resp.Status, resp.ExitCode)
	}
}
