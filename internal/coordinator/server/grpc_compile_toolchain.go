package server

import (
	"fmt"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/workerfailure"
	"github.com/h3nr1-d14z/hybridgrid/internal/toolchain"
)

// workerCompilerIdentity returns the identity the worker advertised for the
// compiler command name, and whether it advertised one.
func workerCompilerIdentity(caps *pb.WorkerCapabilities, compilerName string) (toolchain.Identity, bool) {
	if caps == nil || caps.Cpp == nil {
		return toolchain.Identity{}, false
	}
	for _, id := range caps.Cpp.CompilerIdentities {
		if toolchain.NormalizeName(id.GetName()) == compilerName {
			return toolchain.FromProto(id), true
		}
	}
	return toolchain.Identity{}, false
}

// workerToolchainOK decides whether worker w can compile source the client
// preprocessed with its compiler client. It is deliberately permissive about
// anything unknown, so old clients and old workers keep working unchanged:
//
//   - a client that sent no identity is never filtered on (client.Known());
//   - a worker that advertised no identity for this compiler name is allowed;
//   - a worker on a different OS than the client is allowed: it can only have
//     been picked to compile through Docker, where its host compiler is not
//     the one that runs.
//
// reason names the first mismatch when ok is false.
func workerToolchainOK(w *registry.WorkerInfo, clientOS string, client toolchain.Identity, compilerName string) (ok bool, reason string) {
	if !client.Known() || w.Capabilities == nil {
		return true, ""
	}
	if clientOS != "" && w.Capabilities.Os != clientOS {
		return true, ""
	}
	have, advertised := workerCompilerIdentity(w.Capabilities, compilerName)
	if !advertised {
		return true, ""
	}
	return toolchain.Compatible(client, have)
}

// toolchainKeep returns the per-request worker filter for the scheduler view,
// or nil when the request does not constrain the toolchain.
func (st *compileRun) toolchainKeep() func(*registry.WorkerInfo) bool {
	if !st.clientToolchain.Known() {
		return nil
	}
	return func(w *registry.WorkerInfo) bool {
		ok, _ := workerToolchainOK(w, st.clientOSFilter, st.clientToolchain, st.compilerName)
		return ok
	}
}

// toolchainShortfall returns a worker-failure error when this preprocessed
// request has workers that could otherwise take it, but none whose toolchain
// matches the client's. It is what the client sees instead of waiting out the
// dispatch queue for a worker that will never qualify: the error carries the
// worker-failure marker, so the client compiles locally (unless fallback is
// disabled, when it reports the message).
//
// It returns nil whenever some capable healthy worker is compatible — a
// failed selection then means busy workers, not a mismatch — and when no
// capable worker is registered at all, which has its own message.
func (s *Server) toolchainShortfall(st *compileRun) error {
	if !st.preprocessed || !st.clientToolchain.Known() {
		return nil
	}
	var have []string
	for _, w := range s.registry.List() {
		if !w.IsHealthy(s.config.HeartbeatTTL) || !s.workerCapableOfCompile(w, st) {
			continue
		}
		if ok, _ := workerToolchainOK(w, st.clientOSFilter, st.clientToolchain, st.compilerName); ok {
			return nil
		}
		id, _ := workerCompilerIdentity(w.Capabilities, st.compilerName)
		have = append(have, fmt.Sprintf("%s (%s)", id, w.ID))
	}
	if len(have) == 0 {
		return nil
	}
	client := st.clientToolchain
	msg := fmt.Sprintf("no worker has %s %d for %s (client compiler: %s; its headers are baked into the preprocessed source, so only a worker with the same compiler family, target and major version can compile it); workers have: %s",
		client.Family, client.Major(), client.Target, client, strings.Join(have, ", "))
	log.Warn().
		Str("task_id", st.req.TaskId).
		Str("compiler", st.compilerName).
		Str("client_toolchain", client.String()).
		Strs("worker_toolchains", have).
		Msg("No worker matches the client's compiler toolchain")
	return workerfailure.New(msg)
}

// workerCapableOfCompile is the capability/OS predicate the schedulers apply
// to a C/C++ request, without health or capacity.
func (s *Server) workerCapableOfCompile(w *registry.WorkerInfo, st *compileRun) bool {
	if !matchesDispatchCapability(w.Capabilities, pb.BuildType_BUILD_TYPE_CPP, st.req.TargetArch) {
		return false
	}
	return st.clientOSFilter == "" || w.Capabilities.Os == st.clientOSFilter || w.Capabilities.DockerAvailable
}

// warnIfNoCompilerVersions logs, once per registration, a worker that
// advertises GCC/Clang compilers but no versions: an hg-worker that predates
// toolchain matching. It stays eligible for every request.
func warnIfNoCompilerVersions(workerID string, caps *pb.WorkerCapabilities) {
	if caps == nil || caps.Cpp == nil || len(caps.Cpp.CompilerIdentities) > 0 {
		return
	}
	for _, c := range caps.Cpp.Compilers {
		if toolchain.NormalizeName(c) != "cl" {
			log.Warn().
				Str("worker_id", workerID).
				Strs("cpp_compilers", caps.Cpp.Compilers).
				Msg("Worker did not report compiler versions (older hg-worker?); it is treated as toolchain-compatible with every client")
			return
		}
	}
}

// compilerLabels lists a worker's C/C++ compilers for display; GCC and Clang
// entries carry the version the worker reported ("gcc 13.2.0").
func compilerLabels(cpp *pb.CppCapability) []string {
	labels := make([]string, 0, len(cpp.GetCompilers()))
	for _, name := range cpp.GetCompilers() {
		label := name
		for _, id := range cpp.GetCompilerIdentities() {
			if id.GetName() == name && id.GetVersion() != "" {
				label = name + " " + id.GetVersion()
				break
			}
		}
		labels = append(labels, label)
	}
	return labels
}

// toolchainSummaries lists the distinct toolchains a worker reported, e.g.
// "gcc 13.2.0 x86_64-w64-mingw32", in a stable order.
func toolchainSummaries(caps *pb.WorkerCapabilities) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, id := range caps.GetCpp().GetCompilerIdentities() {
		summary := toolchain.FromProto(id)
		summary.Name = ""
		text := summary.String()
		if _, dup := seen[text]; dup {
			continue
		}
		seen[text] = struct{}{}
		out = append(out, text)
	}
	sort.Strings(out)
	return out
}
