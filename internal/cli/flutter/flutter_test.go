package flutter

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/projectsync"
)

type fakeClient struct {
	lastRequest *pb.BuildRequest
	lastProject *projectsync.Project
}

func (f *fakeClient) Build(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
	f.lastRequest = req
	return &pb.BuildResponse{
		Status: pb.TaskStatus_STATUS_COMPLETED,
	}, nil
}

func (f *fakeClient) BuildProject(ctx context.Context, req *pb.BuildRequest, proj *projectsync.Project) (*projectsync.Result, error) {
	f.lastProject = proj
	return projectsync.BuildViaArchive(ctx, req, proj, f.Build)
}

func (f *fakeClient) Close() error {
	return nil
}

func TestFlutterCLI_RequiresProject(t *testing.T) {
	client := &fakeClient{}
	cmd := NewCommand(Dependencies{
		CoordinatorAddr: func() string { return "coordinator:9000" },
		NewClient: func(address string, timeout time.Duration) (BuildClient, error) {
			return client, nil
		},
		RequestTimeout: time.Second,
	})

	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"build", "apk"})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error for missing project")
	}
	if !strings.Contains(err.Error(), "project") {
		t.Fatalf("expected project error, got %v", err)
	}
}

func TestFlutterCLI_BuildModeFlavor(t *testing.T) {
	client := &fakeClient{}
	cmd := NewCommand(Dependencies{
		CoordinatorAddr: func() string { return "coordinator:9000" },
		NewClient: func(address string, timeout time.Duration) (BuildClient, error) {
			return client, nil
		},
		RequestTimeout: time.Second,
	})

	projectDir := t.TempDir()
	err := os.WriteFile(filepath.Join(projectDir, "pubspec.yaml"), []byte("name: demo\n"), 0644)
	if err != nil {
		t.Fatalf("failed to write test project file: %v", err)
	}

	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{
		"build",
		"appbundle",
		"--project",
		projectDir,
		"--build-mode",
		"profile",
		"--flavor",
		"staging",
	})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if client.lastRequest == nil {
		t.Fatal("expected build request to be sent")
	}

	if client.lastRequest.BuildType != pb.BuildType_BUILD_TYPE_FLUTTER {
		t.Fatalf("unexpected build type: %v", client.lastRequest.BuildType)
	}
	if client.lastRequest.TargetPlatform != pb.TargetPlatform_PLATFORM_ANDROID {
		t.Fatalf("unexpected target platform: %v", client.lastRequest.TargetPlatform)
	}

	flutterConfig := client.lastRequest.GetFlutterConfig()
	if flutterConfig == nil {
		t.Fatal("expected flutter config")
	}
	if flutterConfig.BuildMode != "appbundle-profile" {
		t.Fatalf("unexpected build mode: %s", flutterConfig.BuildMode)
	}
	if flutterConfig.Flavor != "staging" {
		t.Fatalf("unexpected flavor: %s", flutterConfig.Flavor)
	}

	if len(client.lastRequest.SourceArchive) == 0 {
		t.Fatal("expected source archive data")
	}
	if client.lastRequest.SourceHash == "" {
		t.Fatal("expected source hash")
	}
}

func TestFlutterCLI_LeavesOutputDirOutOfTheProject(t *testing.T) {
	client := &fakeClient{}
	projectDir := t.TempDir()
	for name, data := range map[string]string{
		"pubspec.yaml":             "name: demo\n",
		"lib/main.dart":            "void main() {}",
		"dist/apk/app-release.apk": "previous build",
		"build/app/x.apk":          "flutter's own build dir",
	} {
		p := filepath.Join(projectDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := NewCommand(Dependencies{
		CoordinatorAddr: func() string { return "coordinator:9000" },
		NewClient:       func(string, time.Duration) (BuildClient, error) { return client, nil },
		RequestTimeout:  time.Second,
	})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"build", "apk", "--project", projectDir, "-o", filepath.Join(projectDir, "dist", "apk")})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var sent []string
	for _, f := range client.lastProject.Files {
		sent = append(sent, f.Path)
	}
	if strings.Join(sent, ",") != "lib/main.dart,pubspec.yaml" {
		t.Fatalf("sent %v; the output dir and build/ must stay out", sent)
	}
}
