package unity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/buildtimeout"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/taskid"
	"github.com/h3nr1-d14z/hybridgrid/internal/projectsync"
)

// BuildClient runs project builds (internal/grpc/client.Client).
type BuildClient interface {
	BuildProject(ctx context.Context, req *pb.BuildRequest, proj *projectsync.Project) (*projectsync.Result, error)
	Close() error
}

type ClientFactory func(address string, timeout time.Duration) (BuildClient, error)

type Dependencies struct {
	CoordinatorAddr func() string
	NewClient       ClientFactory
	RequestTimeout  time.Duration
	BuildTimeout    time.Duration
}

func NewCommand(deps Dependencies) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "unity",
		Short: "Build Unity projects with Hybrid-Grid",
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	buildCmd := &cobra.Command{
		Use:   "build <platform>",
		Short: "Build Unity player artifacts",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projectPath, _ := cmd.Flags().GetString("project")
			buildMethod, _ := cmd.Flags().GetString("build-method")
			unityVersion, _ := cmd.Flags().GetString("unity-version")
			scriptingBackend, _ := cmd.Flags().GetString("scripting-backend")

			projectPath = strings.TrimSpace(projectPath)
			if projectPath == "" {
				return fmt.Errorf("project required")
			}

			buildMethod = strings.TrimSpace(buildMethod)
			if buildMethod == "" {
				return fmt.Errorf("build-method required")
			}

			info, err := os.Stat(projectPath)
			if err != nil {
				return fmt.Errorf("project not found: %w", err)
			}
			if !info.IsDir() {
				return fmt.Errorf("project must be a directory")
			}

			platform, err := parseTargetPlatform(args[0])
			if err != nil {
				return err
			}

			backend, err := normalizeScriptingBackend(scriptingBackend)
			if err != nil {
				return err
			}

			distributed, _ := cmd.Flags().GetBool("distributed-il2cpp")
			if distributed {
				if platform != pb.TargetPlatform_PLATFORM_LINUX || backend == "mono" {
					return fmt.Errorf("--distributed-il2cpp requires a Linux IL2CPP build")
				}
				backend = "il2cpp"
			}

			timeout, _ := cmd.Flags().GetDuration(buildtimeout.FlagName)
			deps, err := withBuildTimeout(deps, timeout, cmd.Flags().Changed(buildtimeout.FlagName))
			if err != nil {
				return err
			}

			outputDir, _ := cmd.Flags().GetString("output")
			req, proj, err := buildRequest(projectPath, platform, strings.TrimSpace(unityVersion), buildMethod, backend, deps.BuildTimeout, outputDir)
			if err != nil {
				return err
			}

			req.GetUnityConfig().DistributedIl2Cpp = distributed
			res, err := runBuild(cmd.Context(), deps, req, proj)
			if err != nil {
				return err
			}
			defer res.Remove()

			if err := printBuildResult(cmd, res.Response); err != nil {
				return err
			}
			return saveOutputs(cmd, outputDir, res)
		},
	}

	buildCmd.Flags().Bool("distributed-il2cpp", false, "Distribute generated C++ compilation for Linux x86_64 IL2CPP builds (experimental)")
	buildCmd.Flags().String("project", "", "path to Unity project")
	buildCmd.Flags().String("build-method", "", "Unity build method (for example: BuildScript.Build)")
	buildCmd.Flags().String("unity-version", "", "Unity editor version")
	buildCmd.Flags().String("scripting-backend", "", "scripting backend (mono, il2cpp)")
	buildCmd.Flags().StringP("output", "o", "", "write the built player files into this directory")
	buildCmd.Flags().Duration(buildtimeout.FlagName, deps.BuildTimeout, "how long the build may run on a worker (env "+buildtimeout.Env+")")

	_ = buildCmd.MarkFlagRequired("project")
	_ = buildCmd.MarkFlagRequired("build-method")

	cmd.AddCommand(buildCmd)
	return cmd
}

func parseTargetPlatform(value string) (pb.TargetPlatform, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "android":
		return pb.TargetPlatform_PLATFORM_ANDROID, nil
	case "ios":
		return pb.TargetPlatform_PLATFORM_IOS, nil
	case "windows":
		return pb.TargetPlatform_PLATFORM_WINDOWS, nil
	case "linux":
		return pb.TargetPlatform_PLATFORM_LINUX, nil
	case "macos":
		return pb.TargetPlatform_PLATFORM_MACOS, nil
	case "webgl":
		return pb.TargetPlatform_PLATFORM_WEBGL, nil
	default:
		return pb.TargetPlatform_PLATFORM_UNSPECIFIED, fmt.Errorf("invalid platform %q (supported: android, ios, windows, linux, macos, webgl)", value)
	}
}

func normalizeScriptingBackend(value string) (string, error) {
	backend := strings.TrimSpace(value)
	if backend == "" {
		return "", nil
	}

	backend = strings.ToLower(backend)
	switch backend {
	case "mono", "il2cpp":
		return backend, nil
	default:
		return "", fmt.Errorf("invalid scripting-backend %q (supported: mono, il2cpp)", value)
	}
}

// buildRequest describes the build and lists the project's files, leaving
// out the output directory and the local compile cache when they lie
// inside the project.
func buildRequest(projectPath string, platform pb.TargetPlatform, unityVersion, buildMethod, scriptingBackend string, buildTimeout time.Duration, outputDir string) (*pb.BuildRequest, *projectsync.Project, error) {
	proj, err := projectsync.FromDir(projectPath, projectsync.Excluding(shouldExclude, projectPath, outputDir, os.Getenv("HG_CACHE_DIR")))
	if err != nil {
		return nil, nil, err
	}

	req := &pb.BuildRequest{
		TaskId:         taskid.NewTaskID(),
		BuildId:        taskid.BuildSessionID(),
		BuildType:      pb.BuildType_BUILD_TYPE_UNITY,
		TargetPlatform: platform,
		Config: &pb.BuildRequest_UnityConfig{
			UnityConfig: &pb.UnityConfig{
				UnityVersion:     unityVersion,
				BuildMethod:      buildMethod,
				ScriptingBackend: scriptingBackend,
				ExtraArgs:        map[string]string{},
			},
		},
	}

	if buildTimeout > 0 {
		req.TimeoutSeconds = int32(buildTimeout.Seconds())
	}

	return req, proj, nil
}

// withBuildTimeout sets the build timeout from the flag or the environment
// and makes the client wait long enough for a build that uses all of it.
func withBuildTimeout(deps Dependencies, flag time.Duration, flagSet bool) (Dependencies, error) {
	build, err := buildtimeout.Resolve(flag, flagSet, deps.BuildTimeout)
	if err != nil {
		return deps, err
	}
	deps.BuildTimeout = build
	deps.RequestTimeout = buildtimeout.Wait(build)
	return deps, nil
}

func runBuild(ctx context.Context, deps Dependencies, req *pb.BuildRequest, proj *projectsync.Project) (*projectsync.Result, error) {
	if deps.CoordinatorAddr == nil {
		return nil, fmt.Errorf("coordinator resolver not configured")
	}
	if deps.NewClient == nil {
		return nil, fmt.Errorf("client factory not configured")
	}

	addr := strings.TrimSpace(deps.CoordinatorAddr())
	if addr == "" {
		return nil, fmt.Errorf("coordinator unavailable")
	}

	c, err := deps.NewClient(addr, deps.RequestTimeout)
	if err != nil {
		return nil, fmt.Errorf("failed to connect: %w", err)
	}
	defer c.Close()

	if ctx == nil {
		ctx = context.Background()
	}

	res, err := c.BuildProject(ctx, req, proj)
	if err != nil {
		return nil, fmt.Errorf("build failed: %w", err)
	}

	return res, nil
}

func printBuildResult(cmd *cobra.Command, resp *pb.BuildResponse) error {
	if resp == nil {
		return fmt.Errorf("empty build response")
	}

	if resp.Status != pb.TaskStatus_STATUS_COMPLETED {
		message := fmt.Sprintf("build failed with status %s", resp.Status.String())
		if resp.ExitCode != 0 {
			message = fmt.Sprintf("%s (exit %d)", message, resp.ExitCode)
		}
		if strings.TrimSpace(resp.Stderr) != "" {
			message = fmt.Sprintf("%s: %s", message, strings.TrimSpace(resp.Stderr))
		}
		return errors.New(message)
	}

	if resp.FromCache {
		cmd.Println("Build completed (cache hit)")
	} else {
		cmd.Println("Build completed")
	}

	for _, artifact := range resp.ArtifactList {
		cmd.Printf("%s (%d bytes)\n", artifact.Path, artifact.SizeBytes)
	}

	return nil
}
