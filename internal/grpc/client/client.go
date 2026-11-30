package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/observability/tracing"
	hgtls "github.com/h3nr1-d14z/hybridgrid/internal/security/tls"
)

const (
	defaultTimeout    = 30 * time.Second
	defaultChunkSize  = 64 * 1024 // 64KB chunks for streaming
	defaultMaxMsgSize = 512 * 1024 * 1024
)

// Config holds the gRPC client configuration.
type Config struct {
	Address       string
	AuthToken     string
	Timeout       time.Duration
	Insecure      bool
	EnableTracing bool
	TLS           hgtls.Config
	// DisableDirect sends compile sources through the coordinator
	// (proxied mode) instead of straight to the scheduled worker.
	DisableDirect bool
}

// Client wraps the BuildService gRPC client.
type Client struct {
	config   Config
	conn     *grpc.ClientConn
	client   pb.BuildServiceClient
	dialOpts []grpc.DialOption
	direct   directState
}

// New creates a new gRPC client connected to the specified address.
func New(cfg Config) (*Client, error) {
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultTimeout
	}

	opts := []grpc.DialOption{}
	opts = append(opts, grpc.WithDefaultCallOptions(
		grpc.MaxCallRecvMsgSize(defaultMaxMsgSize),
		grpc.MaxCallSendMsgSize(defaultMaxMsgSize),
	))

	// Configure transport credentials: TLS takes priority over Insecure
	if cfg.TLS.Enabled {
		creds, err := hgtls.ClientCredentials(cfg.TLS)
		if err != nil {
			return nil, fmt.Errorf("failed to load TLS credentials: %w", err)
		}
		if creds != nil {
			opts = append(opts, grpc.WithTransportCredentials(creds))
		}
	} else if cfg.Insecure {
		opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}

	// Add tracing interceptors if enabled
	if cfg.EnableTracing {
		opts = append(opts, tracing.DialOptions()...)
	}

	conn, err := grpc.NewClient(cfg.Address, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to connect: %w", err)
	}

	return &Client{
		config:   cfg,
		conn:     conn,
		client:   pb.NewBuildServiceClient(conn),
		dialOpts: opts,
	}, nil
}

// Close closes the gRPC connection.
func (c *Client) Close() error {
	c.direct.closeWorkers()
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// Handshake registers a worker with the coordinator using a full request.
func (c *Client) Handshake(ctx context.Context, req *pb.HandshakeRequest) (*pb.HandshakeResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()

	// Use configured auth token if not provided in request
	if req.AuthToken == "" {
		req.AuthToken = c.config.AuthToken
	}

	return c.client.Handshake(ctx, req)
}

// Heartbeat tells the coordinator that workerID is alive.
func (c *Client) Heartbeat(ctx context.Context, workerID string) (*pb.HeartbeatResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()
	return c.client.Heartbeat(ctx, &pb.HeartbeatRequest{WorkerId: workerID, AuthToken: c.config.AuthToken})
}

// HandshakeWithCaps is a convenience method for simple handshakes.
func (c *Client) HandshakeWithCaps(ctx context.Context, caps *pb.WorkerCapabilities) (*pb.HandshakeResponse, error) {
	return c.Handshake(ctx, &pb.HandshakeRequest{
		Capabilities: caps,
		AuthToken:    c.config.AuthToken,
	})
}

// Build sends a build request to the coordinator.
func (c *Client) Build(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()

	return c.client.Build(ctx, req)
}

// StreamBuild sends a streaming build request for large projects.
func (c *Client) StreamBuild(ctx context.Context, metadata *pb.BuildMetadata, source io.Reader) (*pb.BuildResponse, error) {
	stream, err := c.client.StreamBuild(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to open stream: %w", err)
	}

	// Send metadata first
	if err := stream.Send(&pb.BuildChunk{
		Payload: &pb.BuildChunk_Metadata{Metadata: metadata},
	}); err != nil {
		return nil, fmt.Errorf("failed to send metadata: %w", err)
	}

	// Stream source data in chunks
	buf := make([]byte, defaultChunkSize)
	for {
		n, err := source.Read(buf)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read source: %w", err)
		}

		if err := stream.Send(&pb.BuildChunk{
			Payload: &pb.BuildChunk_SourceChunk{SourceChunk: buf[:n]},
		}); err != nil {
			return nil, fmt.Errorf("failed to send chunk: %w", err)
		}
	}

	// Close and receive response
	return stream.CloseAndRecv()
}

// Compile sends a legacy C/C++ compilation request.
//
// By default the source goes straight to the worker the coordinator
// schedules (CompileDirect); against a coordinator without that RPC, or
// with Config.DisableDirect, it goes through the coordinator.
func (c *Client) Compile(ctx context.Context, req *pb.CompileRequest) (*pb.CompileResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()

	if !c.config.DisableDirect && !c.direct.unsupported.Load() {
		resp, err := c.compileDirect(ctx, req)
		if status.Code(err) != codes.Unimplemented {
			return resp, err
		}
		c.direct.unsupported.Store(true)
	}
	return c.client.Compile(ctx, req)
}

// HealthCheck checks the health of the coordinator.
func (c *Client) HealthCheck(ctx context.Context) (*pb.HealthResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()

	return c.client.HealthCheck(ctx, &pb.HealthRequest{})
}

// GetWorkerStatus retrieves the status of all workers.
func (c *Client) GetWorkerStatus(ctx context.Context) (*pb.WorkerStatusResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()

	return c.client.GetWorkerStatus(ctx, &pb.WorkerStatusRequest{})
}

// GetWorkersForBuild retrieves workers capable of handling a specific build.
func (c *Client) GetWorkersForBuild(ctx context.Context, buildType pb.BuildType, platform pb.TargetPlatform) (*pb.WorkersForBuildResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()

	return c.client.GetWorkersForBuild(ctx, &pb.WorkersForBuildRequest{
		BuildType:      buildType,
		TargetPlatform: platform,
	})
}

// maxCacheHitEntriesPerReport is how many per-hit entries one report carries;
// it matches the coordinator's per-report bound, so nothing is dropped.
const maxCacheHitEntriesPerReport = 512

// ReportCacheHits reports client-side cache hits to the coordinator: one
// entry per hit (task id, source name, command, time saved), grouped under
// buildID so the coordinator can record each as a from_cache task. Hits is
// set to the entry count, so a coordinator that predates the entries
// (and ignores them) still counts them. Batches larger than the
// coordinator's per-report bound are split across several RPCs.
//
// It is best effort with a short timeout per RPC; callers should ignore the
// error so a failed report never fails a build.
func (c *Client) ReportCacheHits(ctx context.Context, buildID string, entries []*pb.CacheHitEntry) error {
	for len(entries) > 0 {
		n := len(entries)
		if n > maxCacheHitEntriesPerReport {
			n = maxCacheHitEntriesPerReport
		}
		// Stop at the first failure: do not stack 500ms timeouts when the
		// coordinator is away.
		if err := c.reportCacheHitChunk(ctx, buildID, entries[:n]); err != nil {
			return err
		}
		entries = entries[n:]
	}
	return nil
}

func (c *Client) reportCacheHitChunk(ctx context.Context, buildID string, entries []*pb.CacheHitEntry) error {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond) // Quick timeout - best effort
	defer cancel()

	_, err := c.client.ReportCacheHit(ctx, &pb.ReportCacheHitRequest{
		Hits:    int32(len(entries)),
		BuildId: buildID,
		Entries: entries,
	})
	return err
}

// uploadChunkSize keeps each message well under gRPC's 4 MiB default.
const uploadChunkSize = 256 << 10

// UploadArtifact streams r to the coordinator as buildID/name. It uses
// ctx as-is (no per-request timeout): a large binary on a slow link can
// legitimately take longer than a compile.
func (c *Client) UploadArtifact(ctx context.Context, buildID, name string, size int64, r io.Reader) (*pb.UploadArtifactResponse, error) {
	stream, err := c.client.UploadArtifact(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to open upload stream: %w", err)
	}
	buf := make([]byte, uploadChunkSize)
	first := true
	for {
		n, readErr := r.Read(buf)
		if n > 0 || first {
			chunk := &pb.ArtifactChunk{Data: append([]byte(nil), buf[:n]...)}
			if first {
				chunk.BuildId, chunk.Name, chunk.SizeBytes, chunk.AuthToken = buildID, name, size, c.config.AuthToken
				first = false
			}
			if err := stream.Send(chunk); err != nil {
				// The server's reason (e.g. size limit) arrives on CloseAndRecv.
				if _, recvErr := stream.CloseAndRecv(); recvErr != nil {
					return nil, recvErr
				}
				return nil, fmt.Errorf("failed to send artifact chunk: %w", err)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("failed to read artifact: %w", readErr)
		}
	}
	return stream.CloseAndRecv()
}

// ReportUsage sends one live CPU/memory reading of this worker machine.
func (c *Client) ReportUsage(ctx context.Context, req *pb.WorkerUsageReport) (*pb.ReportUsageResponse, error) {
	return c.client.ReportUsage(ctx, req)
}
