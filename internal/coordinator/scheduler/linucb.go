package scheduler

import (
	"math"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"gonum.org/v1/gonum/mat"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/metrics"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
)

// DiscountMode chooses whether old evidence ages with dispatch decisions
// or only when that worker receives another outcome.
type DiscountMode string

const (
	DiscountModeGlobal DiscountMode = "global"
	DiscountModeArm    DiscountMode = "arm"
)

// LinUCBScheduler implements the disjoint linear contextual bandit
// algorithm of Li, Chu, Langford & Schapire (2010), "A Contextual-Bandit
// Approach to Personalized News Article Recommendation," WWW '10
// (DOI: 10.1145/1772690.1772758, arXiv:1003.0146 v2).
//
// Algorithm 1 (verbatim from §3.1) maintains for each arm a:
//
//	A_a ∈ ℝ^{d×d}, initialized to I_d                        (line 5)
//	b_a ∈ ℝ^d,    initialized to 0                          (line 6)
//	θ̂_a = A_a^{-1} b_a                                     (line 8, ridge LS)
//	p_{t,a} = θ̂_a^T x + α √(x^T A_a^{-1} x)                (line 9, UCB score)
//
// Selection: a_t = argmax p_{t,a}.
// Update on observed reward r:
//
//	A_{a_t} ← A_{a_t} + x x^T                                (line 12, rank-1)
//	b_{a_t} ← b_{a_t} + r x                                  (line 13)
//
// We maintain A_a^{-1} incrementally with the Sherman–Morrison formula
// (Sherman & Morrison 1950; Golub & Van Loan, Matrix Computations 4th
// ed., §2.1.4) so each update costs O(d²):
//
//	A_new^{-1} = A_old^{-1} - (A_old^{-1} x x^T A_old^{-1})
//	             ───────────────────────────────────────────
//	                       1 + x^T A_old^{-1} x
//
// The exploration parameter α has the theoretical form
//
//	α = 1 + sqrt(ln(2/δ) / 2)               (Li 2010, Eq. 4)
//
// for confidence 1−δ. The paper notes this is "conservatively large in
// some applications" and that practical tuning is common. We expose α
// as a knob and default to 1.0 (matches the conservative δ → 0 limit's
// rough magnitude). The thesis must report the value chosen and label
// it as empirically tuned.
//
// Regret guarantees from Chu, Li, Reyzin & Schapire (2011), "Contextual
// Bandits with Linear Payoff Functions," AISTATS, are stated for
// SupLinUCB (a variant that decouples confidence updates across
// elimination phases). Plain LinUCB Algorithm 1 is what we implement;
// its tight regret proof remains open. We cite Chu 2011's Theorem 1
// (regret O(√(Td log³(KT log T / δ)))) as the theoretical context but
// not as a direct guarantee for this code.
//
// LinUCB is sensitive to non-linear reward structure and to drift in
// θ_a^*. See docs/thesis/theory-notes.md §3.4 and §5 for caveats.
type LinUCBScheduler struct {
	registry       registry.Registry
	circuitChecker CircuitChecker
	latencyTracker *metrics.LatencyTracker
	alpha          float64
	dim            int
	featureSet     string
	rewardCenter   string
	diagCandidates bool
	rewardOffset   float64
	centerFrozen   bool
	warmOutcomes   []warmOutcome

	// warmStartTasks configures the Hybrid-LinUCB warm-start window:
	// dispatches 1..N are routed by the least-loaded heuristic while
	// the bandit learns passively from their outcomes. Centering buffers
	// those outcomes until N have arrived. 0 = pure LinUCB.
	warmStartTasks int64
	// loadPenalty is λ in the hybrid score p = mean + bonus − λ·loadRatio.
	// It acts as a hand-coded prior on the load feature: the model
	// cannot trust its learned load weight during early training, and
	// delayed rewards would otherwise let the scheduler pile tasks onto
	// one fast worker before any feedback arrives. 0 disables it.
	loadPenalty float64
	discount    float64
	// discountRequested is the gamma that was asked for, kept only so Params can
	// say so even when it is not effective (1, or outside (0,1]).
	discountRequested float64
	discountMode      DiscountMode
	// totalDispatches counts every SelectWithDispatchInfo call,
	// including single-candidate fast-path dispatches — it measures
	// dispatch volume, not learning events. Accessed atomically; never
	// reset.
	totalDispatches int64

	mu   sync.Mutex
	arms map[string]*linUCBArm
	// pendingX caches the feature vector observed at Select time for
	// each in-flight task. RecordOutcome consumes the cached value so
	// the bandit update sees the same x that drove selection — the
	// alternative (rebuilding x from registry state at outcome time)
	// suffers from target leakage because ActiveTasks and RTT have
	// already been mutated by the time the outcome arrives. Keyed by
	// TaskContext.TaskID; entries are deleted on consumption.
	pendingX map[string]*mat.VecDense
	// Global discounting ages feedback from its dispatch decision, even
	// when completion is delayed. Both caches are consumed under s.mu.
	pendingStep map[string]int64
}

// linUCBArm holds the per-worker bandit state. We keep both A and its
// inverse so we can reconstruct from disk in the future and sanity-check
// the Sherman-Morrison update against a fresh inversion in tests.
type linUCBArm struct {
	A        *mat.Dense // d×d
	Ainv     *mat.Dense // d×d cached inverse
	b        *mat.VecDense
	theta    *mat.VecDense // A^{-1} b, recomputed lazily after updates
	dirty    bool          // theta needs recomputing
	count    int64
	lastStep int64
}

type warmOutcome struct {
	workerID string
	x        *mat.VecDense
	step     int64
	hasStep  bool
	reward   float64
}

// LinUCBConfig holds construction parameters.
type LinUCBConfig struct {
	Registry       registry.Registry
	CircuitChecker CircuitChecker
	LatencyTracker *metrics.LatencyTracker
	// Alpha is the UCB exploration coefficient α. Default 1.0. Per
	// Li 2010 Eq. (4) the theoretical form is 1 + sqrt(ln(2/δ)/2);
	// practical tuning typically lies in [0.1, 2.0]. Values ≤ 0
	// disable exploration (pure greedy on θ̂_a^T x).
	Alpha float64
	// WarmStartTasks is the Hybrid-LinUCB warm-start window length.
	// Zero (the default) keeps pure-LinUCB behavior.
	WarmStartTasks int
	// LoadPenalty is the Hybrid-LinUCB λ coefficient. Zero (the
	// default) keeps pure-LinUCB behavior.
	LoadPenalty    float64
	Discount       float64
	DiscountMode   DiscountMode
	FeatureSet     string
	RewardCenter   string
	DiagCandidates bool
}

// ValidFeatureSet reports whether a feature layout is supported.
func ValidFeatureSet(s string) bool { return s == "" || s == "full" || s == "compact" }

// ValidRewardCenter reports whether a reward centering mode is supported.
func ValidRewardCenter(s string) bool { return s == "" || s == "none" || s == "warm" }

// NewLinUCBScheduler constructs the scheduler. The selected feature
// dimension stays fixed across the cluster's lifetime.
//
// Default α is 0.5. The Li 2010 theoretical form (Eq. 4) is
// "conservatively large in some applications" per the paper itself;
// 0.5 is in the practical range Chu et al. 2011 §5 reported, and
// keeps the UCB bonus from dominating the mean estimate during the
// short warm-up our build workloads expose (≤ 900 dispatches per run).
func NewLinUCBScheduler(cfg LinUCBConfig) *LinUCBScheduler {
	alpha := cfg.Alpha
	if alpha == 0 {
		alpha = 0.5
	}
	if alpha < 0 {
		alpha = 0
	}
	lt := cfg.LatencyTracker
	if lt == nil {
		lt = metrics.NewLatencyTracker()
	}
	warmStart := cfg.WarmStartTasks
	if warmStart < 0 {
		warmStart = 0
	}
	loadPenalty := cfg.LoadPenalty
	if loadPenalty < 0 {
		loadPenalty = 0
	}
	discount := cfg.Discount
	if !(discount > 0 && discount < 1) {
		discount = 0
	}
	mode := cfg.DiscountMode
	switch mode {
	case DiscountModeArm, DiscountModeGlobal:
		// Both supported modes retain their requested clock.
	default:
		// Empty and unknown library values use the global clock.
		mode = DiscountModeGlobal
	}
	featureSet := cfg.FeatureSet
	if !ValidFeatureSet(featureSet) || featureSet == "" {
		featureSet = "full"
	}
	dim := featureDim()
	if featureSet == "compact" {
		dim = 4
	}
	rewardCenter := cfg.RewardCenter
	if !ValidRewardCenter(rewardCenter) || rewardCenter == "" ||
		(rewardCenter == "warm" && (warmStart == 0 || (discount != 0 && mode != DiscountModeArm))) {
		rewardCenter = "none"
	}
	return &LinUCBScheduler{
		registry:          cfg.Registry,
		circuitChecker:    cfg.CircuitChecker,
		latencyTracker:    lt,
		alpha:             alpha,
		dim:               dim,
		featureSet:        featureSet,
		rewardCenter:      rewardCenter,
		diagCandidates:    cfg.DiagCandidates,
		warmStartTasks:    int64(warmStart),
		loadPenalty:       loadPenalty,
		discount:          discount,
		discountRequested: cfg.Discount,
		discountMode:      mode,
		arms:              make(map[string]*linUCBArm),
		pendingX:          make(map[string]*mat.VecDense),
		pendingStep:       make(map[string]int64),
	}
}

// Params reports the effective scheduler parameters used for task logs.
func (s *LinUCBScheduler) Params() string {
	params := "alpha=" + strconv.FormatFloat(s.alpha, 'g', -1, 64) +
		" warm_start=" + strconv.FormatInt(s.warmStartTasks, 10) +
		" load_penalty=" + strconv.FormatFloat(s.loadPenalty, 'g', -1, 64)
	// Zero means "not requested" (hybrid-linucb). A requested gamma that is not
	// effective (1, negative, above 1, NaN) is still logged, flagged as off, so
	// the raw log says what the run asked for.
	if s.discountRequested != 0 {
		params += " discount=" + strconv.FormatFloat(s.discountRequested, 'g', -1, 64) +
			" discount_mode=" + string(s.discountMode)
		if s.discount == 0 {
			params += " discount_effective=off"
		}
	}
	if s.featureSet == "compact" {
		params += " features=compact"
	}
	if s.rewardCenter == "warm" {
		params += " reward_center=warm"
	}
	if s.diagCandidates {
		params += " diag_candidates=on"
	}
	return params
}

// Select implements the base Scheduler interface; it delegates to the
// learner path with a zero-valued TaskContext.
func (s *LinUCBScheduler) Select(buildType pb.BuildType, arch pb.Architecture, clientOS string) (*registry.WorkerInfo, error) {
	w, _, err := s.SelectWithDispatchInfo(buildType, arch, clientOS, TaskContext{})
	return w, err
}

// SelectWithDispatchInfo implements LearningScheduler. It computes
// p_{t,a} for every eligible worker and returns argmax along with the
// score (Q value) and an exploration flag. Exploration means the UCB
// winner differs from the penalized-mean winner.
//
// In hybrid mode (warmStartTasks/loadPenalty non-zero) the score is
// p = θ̂ᵀx + α√(xᵀA⁻¹x) − λ·loadRatio, and the first warmStartTasks
// dispatches are delegated to the least-loaded heuristic. Centered mode
// keeps using that heuristic until enough outcomes have completed.
func (s *LinUCBScheduler) SelectWithDispatchInfo(buildType pb.BuildType, arch pb.Architecture, clientOS string, ctx TaskContext) (*registry.WorkerInfo, DispatchInfo, error) {
	candidates, err := s.eligibleWorkers(buildType, arch, clientOS)
	if err != nil {
		return nil, DispatchInfo{}, err
	}
	n := atomic.AddInt64(&s.totalDispatches, 1)
	var offset float64
	var frozen bool
	if s.rewardCenter == "warm" {
		s.mu.Lock()
		offset, frozen = s.rewardOffset, s.centerFrozen
		s.mu.Unlock()
	}
	if len(candidates) == 1 {
		// Fast path: no choice. Skip matrix ops entirely.
		return candidates[0], DispatchInfo{QValueAtDispatch: 0, WasExploration: false, RewardOffset: offset}, nil
	}
	if (s.warmStartTasks > 0 && n <= s.warmStartTasks) || (s.rewardCenter == "warm" && !frozen) {
		return s.selectWarmStart(candidates, arch, ctx, n, offset)
	}

	// Single pass: track argmax over (mean−λ·lr+bonus) for selection and
	// argmax over (mean−λ·lr) alone for the exploration flag. A dispatch
	// counts as exploration when the UCB winner is not the penalized-mean
	// argmax — i.e. the bonus, not the learned+heuristic value, drove the
	// choice.
	var best *registry.WorkerInfo
	var bestX *mat.VecDense
	var bestMeanID string
	bestP := math.Inf(-1)
	bestMean := math.Inf(-1)
	var diagnostics []CandidateDiag
	if s.diagCandidates {
		diagnostics = make([]CandidateDiag, 0, len(candidates))
	}
	for _, w := range candidates {
		x := s.featureVector(w, arch, ctx)
		mean, bonus, xAinvX, count := s.scoreDetailed(w.ID, x)
		penalty := s.loadPenalty * loadRatio(w)
		penalized := mean - penalty
		p := penalized + bonus
		if s.diagCandidates {
			values := make([]float64, s.dim)
			for i := range values {
				values[i] = x.AtVec(i)
			}
			diagnostics = append(diagnostics, CandidateDiag{
				Address: w.Address, Mean: mean, Bonus: bonus, LoadPenalty: penalty,
				P: p, XAinvX: xAinvX, ArmCount: count, X: values,
			})
		}
		if p > bestP {
			bestP = p
			best = w
			bestX = x
		}
		if penalized > bestMean {
			bestMean = penalized
			bestMeanID = w.ID
		}
	}
	wasExploration := bestMeanID != "" && bestMeanID != best.ID

	// Cache the chosen worker's feature vector so RecordOutcome updates
	// the bandit against the same x that drove selection.
	if ctx.TaskID != "" && bestX != nil {
		s.mu.Lock()
		s.pendingX[ctx.TaskID] = bestX
		if s.discount > 0 && s.discountMode != DiscountModeArm {
			s.pendingStep[ctx.TaskID] = n
		}
		s.mu.Unlock()
	}

	q := bestP
	if frozen {
		q += offset
	}
	return best, DispatchInfo{QValueAtDispatch: q, WasExploration: wasExploration,
		Candidates: diagnostics, RewardOffset: offset}, nil
}

// selectWarmStart routes a warm-start dispatch to the least-loaded
// candidate (min ActiveTasks, first-wins tie-break — mirroring
// LeastLoadedScheduler.Select). The chosen feature vector is cached in
// pendingX. Centered mode buffers warm outcomes before replay; default
// mode applies each outcome immediately.
//
// DispatchInfo semantics: QValueAtDispatch reports the learner's hybrid
// score for the delegated choice so offline analysis can watch Q
// converge during the warm-start window; WasExploration is true because
// the pick was not the learner's greedy argmax, which lets analysis
// split the warm-start window without relying on record ordering.
//
// Lock ordering: s.score locks s.mu internally, so it must complete
// before the pendingX store takes s.mu — never call it with the lock
// held.
func (s *LinUCBScheduler) selectWarmStart(candidates []*registry.WorkerInfo, arch pb.Architecture, ctx TaskContext, n int64, offset float64) (*registry.WorkerInfo, DispatchInfo, error) {
	chosen := candidates[0]
	for _, w := range candidates[1:] {
		if w.ActiveTasks < chosen.ActiveTasks {
			chosen = w
		}
	}

	x := s.featureVector(chosen, arch, ctx)
	mean, bonus := s.score(chosen.ID, x)
	q := mean + bonus - s.loadPenalty*loadRatio(chosen)

	if ctx.TaskID != "" {
		s.mu.Lock()
		s.pendingX[ctx.TaskID] = x
		if s.discount > 0 && s.discountMode != DiscountModeArm {
			s.pendingStep[ctx.TaskID] = n
		}
		s.mu.Unlock()
	}

	if offset != 0 {
		q += offset
	}
	return chosen, DispatchInfo{QValueAtDispatch: q, WasExploration: true, RewardOffset: offset}, nil
}

// score returns the mean estimate (θ̂^T x) and the UCB exploration bonus
// (α √(x^T A^{-1} x)) for the given arm and context.
func (s *LinUCBScheduler) score(workerID string, x *mat.VecDense) (mean, bonus float64) {
	mean, bonus, _, _ = s.scoreDetailed(workerID, x)
	return mean, bonus
}

func (s *LinUCBScheduler) scoreDetailed(workerID string, x *mat.VecDense) (mean, bonus, xAinvX float64, count int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	arm := s.armForLocked(workerID)
	if s.discount > 0 && s.discountMode != DiscountModeArm {
		now := atomic.LoadInt64(&s.totalDispatches)
		if now < arm.lastStep {
			now = arm.lastStep
		}
		// A failed catch-up leaves the arm untouched; score its last valid
		// inverse and theta instead of discarding a usable estimate.
		s.catchUpLocked(arm, now)
	}
	if arm.dirty {
		arm.theta = mulMatVec(arm.Ainv, arm.b)
		arm.dirty = false
	}
	mean = mat.Dot(arm.theta, x)
	// The advisor keeps alpha*sqrt(x^T Ainv x) after discounting. This
	// bonus is heuristic: Russac et al. use a second gamma-squared matrix
	// and a time-dependent width, so their regret bound does not apply.
	// x^T A^{-1} x — symmetric quadratic form
	tmp := mulMatVec(arm.Ainv, x)
	q := mat.Dot(x, tmp)
	if q < 0 {
		// numerical: A^{-1} should be PSD, but rounding can produce
		// tiny negatives. Clamp to zero.
		q = 0
	}
	bonus = s.alpha * math.Sqrt(q)
	return mean, bonus, q, arm.count
}

// RecordOutcome implements LearningScheduler. It applies the rank-1
// updates from Algorithm 1 lines 12–13 and refreshes the cached A^{-1}
// via Sherman–Morrison.
//
// We tolerate NaN/Inf rewards by skipping the update — the learner
// must not be poisoned by malformed observations. The feature vector
// used for the update is the one cached at Select time keyed by
// ctx.TaskID; if no cached vector is available (legacy callers, or
// the scheduler restarted between Select and RecordOutcome) we skip
// the update rather than fall back to a stale reconstruction that
// would inject target-leaked features into θ̂.
func (s *LinUCBScheduler) RecordOutcome(workerID string, reward float64, _ bool, ctx TaskContext) {
	if workerID == "" || math.IsNaN(reward) || math.IsInf(reward, 0) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	x, step, hasStep, ok := s.consumePending(ctx.TaskID)
	if !ok {
		// No cached x — either the caller did not set TaskID or the
		// dispatch happened before this scheduler was constructed.
		// Drop the update to avoid biasing θ̂ with a reconstructed,
		// post-completion feature vector.
		return
	}
	if s.rewardCenter == "warm" && !s.centerFrozen {
		s.warmOutcomes = append(s.warmOutcomes, warmOutcome{
			workerID: workerID, x: x, step: step, hasStep: hasStep, reward: reward,
		})
		if int64(len(s.warmOutcomes)) < s.warmStartTasks {
			// Without W recorded outcomes the scheduler remains in phase 1.
			return
		}
		var total float64
		for _, outcome := range s.warmOutcomes {
			total += outcome.reward
		}
		s.rewardOffset = total / float64(len(s.warmOutcomes))
		s.centerFrozen = true
		for _, outcome := range s.warmOutcomes {
			s.applyOutcomeLocked(outcome.workerID, outcome.x, outcome.step,
				outcome.hasStep, outcome.reward-s.rewardOffset)
		}
		s.warmOutcomes = nil
		return
	}
	if s.rewardCenter == "warm" {
		reward -= s.rewardOffset
	}
	s.applyOutcomeLocked(workerID, x, step, hasStep, reward)
}

// applyOutcomeLocked is the common update path for live and replayed outcomes.
// The caller holds s.mu; reward is already on the model's target scale.
func (s *LinUCBScheduler) applyOutcomeLocked(workerID string, x *mat.VecDense, step int64, hasStep bool, reward float64) {
	var ok bool
	if s.discount > 0 {
		arm, exists := s.arms[workerID]
		if !exists {
			// Keep a first observation local until its candidate passes
			// validation; failed updates must not create an empty arm.
			A := mat.NewDense(s.dim, s.dim, nil)
			Ainv := mat.NewDense(s.dim, s.dim, nil)
			for i := 0; i < s.dim; i++ {
				A.Set(i, i, 1)
				Ainv.Set(i, i, 1)
			}
			arm = &linUCBArm{A: A, Ainv: Ainv, b: mat.NewVecDense(s.dim, nil), theta: mat.NewVecDense(s.dim, nil)}
			if s.discountMode != DiscountModeArm {
				arm.lastStep = atomic.LoadInt64(&s.totalDispatches)
			}
		}
		var A, Ainv *mat.Dense
		var b *mat.VecDense
		if s.discountMode == DiscountModeArm {
			// This recurrence discounts only the arm's own observations:
			// A_n = I + sum gamma^(n-i) x_i x_i^T, and similarly for b.
			A, b = discountDecay(arm.A, arm.b, s.discount, 1)
			A, b, Ainv, ok = discountUpdate(A, b, x, reward, 1)
		} else {
			// I is the fixed point of the decision-clock recurrence, so k
			// missed decisions collapse to I + gamma^k(A-I). A late reward
			// carries its dispatch-time weight into the same clock state.
			now := atomic.LoadInt64(&s.totalDispatches)
			if now < arm.lastStep {
				now = arm.lastStep
			}
			A, b = discountDecay(arm.A, arm.b, s.discount, now-arm.lastStep)
			if now > arm.lastStep {
				if _, valid := discountInverse(A, b); !valid {
					return
				}
			}
			if !hasStep {
				step = now
			}
			lag := now - step
			if lag < 0 {
				lag = 0
			}
			A, b, Ainv, ok = discountUpdate(A, b, x, reward, math.Pow(s.discount, float64(lag)))
			if ok {
				arm.lastStep = now
			}
		}
		if ok {
			// Every arm state change is committed together under s.mu.
			arm.A, arm.b, arm.Ainv = A, b, Ainv
			arm.count++
			arm.dirty = true
			if !exists {
				s.arms[workerID] = arm
			}
		}
		return
	}
	arm := s.armForLocked(workerID)

	// b ← b + r x  (Algorithm 1 line 13)
	for i := 0; i < s.dim; i++ {
		arm.b.SetVec(i, arm.b.AtVec(i)+reward*x.AtVec(i))
	}

	// Sherman–Morrison incremental update for A^{-1}:
	// let u = A^{-1} x, denom = 1 + x^T u
	// A_new^{-1} = A^{-1} - (u u^T) / denom
	u := mulMatVec(arm.Ainv, x)
	denom := 1.0 + mat.Dot(x, u)
	if denom <= 0 {
		// Should never happen if A is PSD and grows by xxᵀ; refuse the
		// update rather than corrupting state.
		return
	}
	// outer = u u^T / denom
	outer := mat.NewDense(s.dim, s.dim, nil)
	for i := 0; i < s.dim; i++ {
		ui := u.AtVec(i)
		for j := 0; j < s.dim; j++ {
			outer.Set(i, j, ui*u.AtVec(j)/denom)
		}
	}
	// A^{-1} ← A^{-1} - outer
	arm.Ainv.Sub(arm.Ainv, outer)

	// A ← A + x x^T (kept for diagnostics and persistence)
	for i := 0; i < s.dim; i++ {
		xi := x.AtVec(i)
		for j := 0; j < s.dim; j++ {
			arm.A.Set(i, j, arm.A.At(i, j)+xi*x.AtVec(j))
		}
	}

	arm.count++
	arm.dirty = true
}

// consumePending is called with s.mu held. A known TaskID consumes its
// feature and dispatch step together, including when the update later fails.
func (s *LinUCBScheduler) consumePending(taskID string) (*mat.VecDense, int64, bool, bool) {
	x, ok := s.pendingX[taskID]
	if !ok {
		return nil, 0, false, false
	}
	step, hasStep := s.pendingStep[taskID]
	delete(s.pendingX, taskID)
	delete(s.pendingStep, taskID)
	return x, step, hasStep, true
}

// catchUpLocked ages an arm exactly to now, leaving it intact if the
// candidate loses positive definiteness or contains a non-finite value.
// Arms are read and changed only while s.mu is held.
func (s *LinUCBScheduler) catchUpLocked(arm *linUCBArm, now int64) bool {
	if now <= arm.lastStep {
		return true
	}
	A, b := discountDecay(arm.A, arm.b, s.discount, now-arm.lastStep)
	Ainv, ok := discountInverse(A, b)
	if !ok {
		return false
	}
	arm.A, arm.b, arm.Ainv = A, b, Ainv
	arm.lastStep = now
	arm.dirty = true
	return true
}

// discountDecay is the closed form of k steps of the advisor's ridge
// recurrence; each arm can therefore age lazily without losing decisions.
func discountDecay(A *mat.Dense, b *mat.VecDense, gamma float64, k int64) (*mat.Dense, *mat.VecDense) {
	d, _ := A.Dims()
	g := math.Pow(gamma, float64(k))
	Anew := mat.NewDense(d, d, nil)
	bnew := mat.NewVecDense(d, nil)
	for i := 0; i < d; i++ {
		bnew.SetVec(i, g*b.AtVec(i))
		for j := 0; j < d; j++ {
			identity := 0.0
			if i == j {
				identity = 1
			}
			Anew.Set(i, j, identity+g*(A.At(i, j)-identity))
		}
	}
	return Anew, bnew
}

// discountUpdate builds a candidate before exposing any state. The
// discounted A needs a fresh SPD inverse; Sherman-Morrison cannot account
// for the intervening decay and ridge restoration.
func discountUpdate(A *mat.Dense, b, x *mat.VecDense, reward, weight float64) (Anew *mat.Dense, bnew *mat.VecDense, Ainv *mat.Dense, ok bool) {
	d, cols := A.Dims()
	if d != cols || b.Len() != d || x.Len() != d || !finite(reward) || !finite(weight) {
		return nil, nil, nil, false
	}
	Anew = mat.NewDense(d, d, nil)
	bnew = mat.NewVecDense(d, nil)
	for i := 0; i < d; i++ {
		xi := x.AtVec(i)
		if !finite(xi) {
			return nil, nil, nil, false
		}
		bnew.SetVec(i, b.AtVec(i)+weight*reward*xi)
		for j := 0; j < d; j++ {
			Anew.Set(i, j, A.At(i, j)+weight*xi*x.AtVec(j))
		}
	}
	Ainv, ok = discountInverse(Anew, bnew)
	if !ok {
		return nil, nil, nil, false
	}
	// Keep the diagnostic A exactly symmetric, matching the matrix that
	// Cholesky inverted after rounding the two triangles together.
	for i := 0; i < d; i++ {
		for j := 0; j < i; j++ {
			v := (Anew.At(i, j) + Anew.At(j, i)) / 2
			Anew.Set(i, j, v)
			Anew.Set(j, i, v)
		}
	}
	return Anew, bnew, Ainv, true
}

func discountInverse(A *mat.Dense, b *mat.VecDense) (*mat.Dense, bool) {
	d, cols := A.Dims()
	if d != cols || b.Len() != d {
		return nil, false
	}
	sym := mat.NewSymDense(d, nil)
	for i := 0; i < d; i++ {
		if !finite(b.AtVec(i)) {
			return nil, false
		}
		for j := 0; j <= i; j++ {
			a, other := A.At(i, j), A.At(j, i)
			if !finite(a) || !finite(other) {
				return nil, false
			}
			v := (a + other) / 2
			if !finite(v) {
				return nil, false
			}
			sym.SetSym(i, j, v)
		}
	}
	var chol mat.Cholesky
	if !chol.Factorize(sym) {
		return nil, false
	}
	inv := mat.NewSymDense(d, nil)
	if err := chol.InverseTo(inv); err != nil {
		return nil, false
	}
	out := mat.DenseCopyOf(inv)
	for i := 0; i < d; i++ {
		for j := 0; j < d; j++ {
			if !finite(out.At(i, j)) {
				return nil, false
			}
		}
	}
	return out, true
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// armForLocked returns (creating if needed) the bandit state for a
// worker. Caller must hold s.mu.
func (s *LinUCBScheduler) armForLocked(workerID string) *linUCBArm {
	if a, ok := s.arms[workerID]; ok {
		return a
	}
	d := s.dim
	A := mat.NewDense(d, d, nil)
	Ainv := mat.NewDense(d, d, nil)
	for i := 0; i < d; i++ {
		A.Set(i, i, 1)    // A_a = I_d (Li 2010 Algorithm 1 line 5)
		Ainv.Set(i, i, 1) // I^{-1} = I
	}
	arm := &linUCBArm{
		A:     A,
		Ainv:  Ainv,
		b:     mat.NewVecDense(d, nil),
		theta: mat.NewVecDense(d, nil),
		dirty: false,
	}
	if s.discount > 0 && s.discountMode != DiscountModeArm {
		arm.lastStep = atomic.LoadInt64(&s.totalDispatches)
	}
	s.arms[workerID] = arm
	return arm
}

// eligibleWorkers applies the same admission rules as P2C and ε-greedy.
func (s *LinUCBScheduler) eligibleWorkers(buildType pb.BuildType, arch pb.Architecture, clientOS string) ([]*registry.WorkerInfo, error) {
	workers := s.registry.ListByCapability(buildType, arch)
	if len(workers) == 0 {
		if s.registry.Count() == 0 {
			return nil, ErrNoWorkers
		}
		return nil, ErrNoMatchingWorkers
	}
	if clientOS != "" {
		workers = filterByOS(workers, clientOS)
		if len(workers) == 0 {
			return nil, ErrNoMatchingWorkers
		}
	}
	candidates := make([]*registry.WorkerInfo, 0, len(workers))
	for _, w := range workers {
		if w.State == registry.WorkerStateUnhealthy {
			continue
		}
		if s.circuitChecker != nil && s.circuitChecker.IsOpen(w.ID) {
			continue
		}
		maxParallel := w.MaxParallel
		if maxParallel <= 0 {
			maxParallel = 4
		}
		if w.ActiveTasks >= maxParallel {
			continue
		}
		candidates = append(candidates, w)
	}
	if len(candidates) == 0 {
		for _, w := range workers {
			if w.State == registry.WorkerStateUnhealthy {
				continue
			}
			maxParallel := w.MaxParallel
			if maxParallel <= 0 {
				maxParallel = 4
			}
			if w.ActiveTasks < maxParallel {
				candidates = append(candidates, w)
			}
		}
	}
	if len(candidates) == 0 {
		return nil, ErrNoMatchingWorkers
	}
	return candidates, nil
}

// featureDim is the fixed feature-vector dimension. Increasing this
// requires a one-time rebuild of all arm states.
//
// Layout (12 dims) — derived from the paper-skeleton.md §3.3 design but
// pruned per code-review finding CRITICAL-2: build-type one-hot dims
// were always set to (1, 0, 0) under the current Compile() path,
// making them perfectly collinear with the bias. Removing them keeps
// the design space identifiable and frees Sherman-Morrison from a
// degenerate rank-2 subspace during warm-up. Build-type can be added
// back when Flutter/Unity reach the learning path.
//
// Dims 9-11 extend the design per the Hybrid-LinUCB proposal
// (docs/thesis/hybrid_linucb_proposal.md §3): task-language and raw
// task weight give the model a handle on the "goods" being compiled,
// and worker success rate exposes reliability the hardware dims miss.
//
//	[0]   bias                                                      = 1.0
//	[1]   log(1 + source_size_bytes) / log(1 + 4 MiB)               (≈ [0, 1])
//	[2]   target_arch == X86_64
//	[3]   target_arch == ARM64
//	[4]   log(1 + cpu_millis) / log(1 + 16000)                      (≈ [0, 1])
//	[5]   log(1 + mem_bytes) / log(1 + 64 * 2^30)                   (≈ [0, 1])
//	[6]   worker.native_arch == target_arch                         (1.0 / 0.0)
//	[7]   worker.active_tasks / max_parallel
//	[8]   log(1 + worker_rtt_ms) / log(1 + 200)                     (capped at 1.0)
//	[9]   task language is C++                                      (1.0 / 0.0)
//	[10]  log(1 + raw_source_size_bytes) / log(1 + 1 MiB)           (≈ [0, 1])
//	[11]  worker success rate, Laplace-smoothed (s+1)/(s+f+2)
func featureDim() int { return 12 }

// featureRevision changes whenever the meaning of a feature changes
// without its dimension changing, so a learner state from before is not
// loaded into the new layout. Revision 2: feature [8] carries the probed
// round-trip time; before, no latency was ever recorded and it was the
// constant 1.0 for every worker.
const featureRevision = 2

// rttFeature maps a worker's round-trip time to feature [8].
func rttFeature(rttMs float64) float64 {
	if rttMs < 0 {
		rttMs = 0
	}
	v := math.Log1p(rttMs) / rttNormDenom
	if v > 1.0 {
		v = 1.0
	}
	return v
}

// sizeNormDenom is log1p of a "typical big translation unit" — a 4 MiB
// preprocessed source. Using this denominator keeps the size feature
// in roughly [0, 1] for the workloads we observe (M1 P99 ≈ 2.3 MiB),
// avoiding the prior /16 divisor that compressed all real values into
// [0.6, 0.8] and made the feature near-constant for the benchmark
// (code-review finding MED-4).
var sizeNormDenom = math.Log1p(4 * 1024 * 1024)

// rawSizeNormDenom normalizes raw (unpreprocessed) source size. Raw
// sources lack expanded headers so they run 10-100x smaller than
// preprocessed TUs; a 1 MiB denominator covers the raw-file range of
// the observed workloads and keeps the feature spread across (0, 1]
// instead of clustering near zero under the 4 MiB preprocessed
// denominator.
var rawSizeNormDenom = math.Log1p(1024 * 1024)

// rttNormDenom normalizes the worker's network round-trip time (feature
// [8]) on a log scale up to 200 ms. A wired LAN answers in 0.2-2 ms, Wi-Fi
// in 2-30 ms, a VPN or remote site in 30-200 ms. Linearly over 100 ms (the
// old scaling) every LAN worker maps to about 0.01 and the feature is
// near-constant; on a log scale 0.5, 5 and 50 ms map to roughly 0.08,
// 0.34 and 0.74, so the bandit can tell the classes apart.
var rttNormDenom = math.Log1p(200)

// cpuMillisNormDenom is log1p of 16000 milli-cores (16 full cores),
// chosen as a "large build worker" reference ceiling — the same 16-core
// ceiling the prior linear cpu_cores/16 normalization used. Log-scaling
// (rather than dividing by this ceiling directly) is what makes the
// feature distinguish sub-1-core cgroup quotas at all: linearly, 0.5 and
// 1.1 cores map to 0.03 and 0.07 of a 16-core scale — a gap of 0.04 that
// a Sherman–Morrison update can barely resolve against float noise. Log
// space compresses the top of the range and expands the bottom, so the
// same two values map to roughly 0.64 and 0.72 — an 8x larger gap. This
// is the same class of fix as sizeNormDenom above (MED-4): a compressed,
// near-constant feature was silently starving the bandit of signal.
var cpuMillisNormDenom = math.Log1p(16000)

// memNormDenom is log1p of 64 GiB, the memory analogue of
// cpuMillisNormDenom above — same log-scaling rationale, same 64 GiB
// reference ceiling the prior linear mem_bytes/(64*2^30) normalization
// used.
var memNormDenom = math.Log1p(64.0 * 1024 * 1024 * 1024)

// effectiveCPUMillis returns the worker's CPU limit in milli-cores,
// preferring the cgroup-detected value (caps.CpuMillis, precise down to
// fractional cores) and falling back to whole-core cpu_cores * 1000 when
// no cgroup limit was detected (bare-metal workers, or platforms without
// cgroups). A worker that reports neither yields 0.
func effectiveCPUMillis(caps *pb.WorkerCapabilities) float64 {
	if caps == nil {
		return 0
	}
	if caps.CpuMillis > 0 {
		return float64(caps.CpuMillis)
	}
	return float64(caps.CpuCores) * 1000
}

// cppExtensions are the file extensions (lowercased) that identify a
// C++ translation unit. ".C" (uppercase) is handled separately since
// by Unix convention it means C++ while ".c" means C.
var cppExtensions = map[string]bool{
	".cpp": true, ".cc": true, ".cxx": true, ".c++": true,
	".hpp": true, ".hh": true,
}

// isCppSource reports whether the task compiles C++ rather than C.
// The file extension decides when recognized; otherwise a "++"
// compiler driver (g++, clang++) decides, matching GCC semantics
// where g++ compiles even .c inputs as C++.
func isCppSource(filename, compiler string) bool {
	ext := path.Ext(filename)
	if ext == ".C" {
		return true
	}
	if cppExtensions[strings.ToLower(ext)] {
		return true
	}
	return strings.Contains(compiler, "++")
}

// loadRatio returns ActiveTasks/MaxParallel clamped to [0, 1], using
// the same MaxParallel<=0 → 4 default as eligibleWorkers. Feature [7]
// and the hybrid load penalty must observe the identical value, so
// both go through this helper.
func loadRatio(w *registry.WorkerInfo) float64 {
	maxP := w.MaxParallel
	if maxP <= 0 {
		maxP = 4
	}
	lr := float64(w.ActiveTasks) / float64(maxP)
	if lr > 1.0 {
		lr = 1.0
	}
	return lr
}

// featureVector builds x_{t,a} for a given (worker, target_arch, ctx).
// All features are normalized roughly to [0, 1] so ‖x‖ stays bounded —
// matching the Chu 2011 convention.
func (s *LinUCBScheduler) featureVector(w *registry.WorkerInfo, targetArch pb.Architecture, ctx TaskContext) *mat.VecDense {
	d := s.dim
	x := mat.NewVecDense(d, nil)
	x.SetVec(0, 1.0) // bias

	logSize := math.Log1p(float64(ctx.SourceSizeBytes)) / sizeNormDenom
	if logSize > 1.0 {
		logSize = 1.0
	}
	x.SetVec(1, logSize)
	if s.featureSet == "compact" {
		x.SetVec(2, loadRatio(w))
		rawSize := math.Log1p(float64(ctx.RawSourceSizeBytes)) / rawSizeNormDenom
		if rawSize > 1.0 {
			rawSize = 1.0
		}
		x.SetVec(3, rawSize)
		return x
	}

	// target arch one-hot (build type omitted — see featureDim doc).
	switch targetArch {
	case pb.Architecture_ARCH_X86_64:
		x.SetVec(2, 1.0)
	case pb.Architecture_ARCH_ARM64:
		x.SetVec(3, 1.0)
	}

	caps := w.Capabilities
	var cpuCores, memBytes float64
	if caps != nil {
		cpuCores = math.Log1p(effectiveCPUMillis(caps)) / cpuMillisNormDenom
		if cpuCores > 1.0 {
			cpuCores = 1.0
		}
		memBytes = math.Log1p(float64(caps.MemoryBytes)) / memNormDenom
		if memBytes > 1.0 {
			memBytes = 1.0
		}
	}
	x.SetVec(4, cpuCores)
	x.SetVec(5, memBytes)

	if caps != nil && caps.NativeArch == targetArch {
		x.SetVec(6, 1.0)
	}

	x.SetVec(7, loadRatio(w))

	x.SetVec(8, rttFeature(s.latencyTracker.Get(w.ID)))

	if isCppSource(ctx.SourceFilename, ctx.Compiler) {
		x.SetVec(9, 1.0)
	}

	rawSize := math.Log1p(float64(ctx.RawSourceSizeBytes)) / rawSizeNormDenom
	if rawSize > 1.0 {
		rawSize = 1.0
	}
	x.SetVec(10, rawSize)

	// Laplace-smoothed success rate (s+1)/(s+f+2). The raw rate with an
	// optimistic prior of 1.0 is exactly 1.0 for every worker on a
	// fully-successful workload — perfectly collinear with the bias dim,
	// the same degeneracy class removed in CRITICAL-2. Smoothing keeps
	// the value experience-dependent (0/0 → 0.5, rising toward the true
	// rate) so the column is never constant.
	total := w.SuccessfulTasks + w.FailedTasks
	x.SetVec(11, float64(w.SuccessfulTasks+1)/float64(total+2))

	return x
}

// mulMatVec returns A · v as a new VecDense.
func mulMatVec(A *mat.Dense, v *mat.VecDense) *mat.VecDense {
	r, _ := A.Dims()
	out := mat.NewVecDense(r, nil)
	out.MulVec(A, v)
	return out
}
