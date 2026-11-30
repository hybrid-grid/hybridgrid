package client

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/projectsync"
)

// archiveOnlyCoordinator predates BuildDirect: it only takes whole archives.
type archiveOnlyCoordinator struct {
	pb.UnimplementedBuildServiceServer
	builds int
}

func (o *archiveOnlyCoordinator) Build(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
	o.builds++
	tr := tar.NewReader(bytes.NewReader(req.GetSourceArchive()))
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		names = append(names, hdr.Name)
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	body := []byte(req.GetSourceHash())
	_ = tw.WriteHeader(&tar.Header{Name: "out.txt", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(body)
	_ = tw.Close()
	return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_COMPLETED, Artifacts: out.Bytes(), Stdout: names[0]}, nil
}

func TestBuildProject_FallsBackToArchivesOnAnOldCoordinator(t *testing.T) {
	t.Setenv("HG_HASH_CACHE_DIR", t.TempDir())
	legacy := &archiveOnlyCoordinator{}
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, legacy)
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()
	conn, err := grpc.NewClient("passthrough://bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := &Client{config: Config{Timeout: 5 * time.Second}, conn: conn, client: pb.NewBuildServiceClient(conn)}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "pubspec.yaml"), []byte("name: x"), 0o644); err != nil {
		t.Fatal(err)
	}
	proj, err := projectsync.FromDir(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		res, err := c.BuildProject(context.Background(), &pb.BuildRequest{TaskId: "t"}, proj)
		if err != nil {
			t.Fatal(err)
		}
		if res.Response.GetStdout() != "pubspec.yaml" || res.OutputsPath == "" {
			t.Fatalf("result %+v", res)
		}
		data, err := os.ReadFile(res.OutputsPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte(proj.Digest())) {
			t.Fatal("outputs not spooled, or the source hash is not the content digest")
		}
		if len(res.Response.GetArtifacts()) != 0 {
			t.Fatal("outputs left in memory as well")
		}
		res.Remove()
		if _, err := os.Stat(res.OutputsPath); !os.IsNotExist(err) {
			t.Fatal("Remove left the outputs file")
		}
	}
	if legacy.builds != 2 || !c.direct.buildUnsupported.Load() {
		t.Fatalf("builds=%d unsupported=%v", legacy.builds, c.direct.buildUnsupported.Load())
	}
}
