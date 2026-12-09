package reconcile

import (
	"context"
	"testing"

	"github.com/rancher/release-automation/internal/cascade"
	"github.com/rancher/release-automation/internal/config"
	"github.com/rancher/release-automation/internal/tracker"
)

func pendingTestReconciler(t *testing.T) (*Reconciler, *fakeBumper) {
	t.Helper()
	cfg := &config.Config{Repos: map[string]config.Repo{
		"rancher": {
			Kind: config.KindLeaf, Repo: "x/rancher",
			Deps: []config.Dep{{Name: "webhook", Strategy: config.StrategyWaitWebhook}},
		},
		"webhook": {Kind: config.KindPaired, Repo: "x/webhook"},
	}}
	gh := newFakeGH(map[string]*fakeRepoState{})
	b := newFakeBumper(gh)
	r := newWithDeps("test", cfg, Settings{AutomationRepo: "owner/auto", Tokens: map[string]string{"owner/auto": "x"}}, gh, b)
	return r, b
}

// TestOpenCascadeStageBumps_PendingIsNotAnError covers the wait strategies: a
// strategy that isn't ready yet must not fail the reconcile run, must leave
// the bump untouched (no PR, no state), and must be retried on the next run.
func TestOpenCascadeStageBumps_PendingIsNotAnError(t *testing.T) {
	r, b := pendingTestReconciler(t)
	op := &cascade.Op{
		LeafRepo:   "rancher",
		LeafBranch: "main",
		Stages: []cascade.Stage{{
			Layer: 1,
			Bumps: []cascade.Bump{{
				Repo: "rancher", Branch: "main",
				Deps: []cascade.DepBump{{Dep: "webhook", Module: "github.com/rancher/webhook", Version: "v0.12.2-rc.1", Strategy: config.StrategyWaitWebhook}},
			}},
		}},
	}

	b.scriptPending("x/rancher", "main")
	mutated, err := r.openCascadeStageBumps(context.Background(), op, 0, 42, "https://example/42")
	if err != nil {
		t.Fatalf("pending bump must not be an error, got %v", err)
	}
	if mutated {
		t.Errorf("pending bump must not mutate the cascade")
	}
	if bp := op.Stages[0].Bumps[0]; bp.PR != 0 || bp.State != "" {
		t.Errorf("pending bump changed: PR=%d State=%q", bp.PR, bp.State)
	}
	if allBumpsMerged(op.Stages[0]) || cascadeComplete(*op) {
		t.Errorf("a pending bump must not complete the stage or the cascade")
	}

	// Next run, the strategy is ready and opens the PR: it was retried.
	b.clearScript("x/rancher", "main")
	mutated, err = r.openCascadeStageBumps(context.Background(), op, 0, 42, "https://example/42")
	if err != nil || !mutated {
		t.Fatalf("retry: mutated=%v err=%v, want a PR opened", mutated, err)
	}
	if bp := op.Stages[0].Bumps[0]; bp.PR == 0 || bp.State != "open" {
		t.Errorf("retry did not open the PR: PR=%d State=%q", bp.PR, bp.State)
	}
	if len(b.calls) != 2 {
		t.Errorf("Open calls = %d, want 2 (one pending, one retry)", len(b.calls))
	}
}

// TestBumpTarget_PendingIsNotAnError is the same for the tag-emitted/cron
// bump-op path.
func TestBumpTarget_PendingIsNotAnError(t *testing.T) {
	r, b := pendingTestReconciler(t)
	target := &tracker.Target{Repo: "rancher", Branch: "main"}

	b.scriptPending("x/rancher", "main")
	mutated, err := r.bumpTarget(context.Background(), "webhook", "v0.12.2-rc.1", "main", "github.com/rancher/webhook", "https://example/1", target)
	if err != nil {
		t.Fatalf("pending bump must not be an error, got %v", err)
	}
	if mutated || target.PR != 0 || target.State != "" {
		t.Errorf("pending bump changed the target: mutated=%v PR=%d State=%q", mutated, target.PR, target.State)
	}
}

// TestCascadeBump_WaitsAfterMerge covers a strategy that bumps first and waits
// last (wait-bump-remotedialer-proxy): once its PR merges the bump is "waiting",
// not "merged", the stage doesn't complete, the strategy is re-run on each
// reconcile, and the bump only becomes merged when the strategy is satisfied.
func TestCascadeBump_WaitsAfterMerge(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{Repos: map[string]config.Repo{
		"rancher": {
			Kind: config.KindLeaf, Repo: "x/rancher",
			Deps: []config.Dep{{Name: "remotedialer-proxy", Strategy: config.StrategyWaitBumpRemotedialerProxy}},
		},
		"remotedialer-proxy": {Kind: config.KindPaired, Repo: "x/remotedialer-proxy"},
	}}
	gh := newFakeGH(map[string]*fakeRepoState{})
	b := newFakeBumper(gh)
	r := newWithDeps("test", cfg, Settings{AutomationRepo: "owner/auto", Tokens: map[string]string{"owner/auto": "x"}}, gh, b)

	op := &cascade.Op{
		LeafRepo:   "rancher",
		LeafBranch: "main",
		Stages: []cascade.Stage{{
			Layer: 1,
			Bumps: []cascade.Bump{{
				Repo: "rancher", Branch: "main",
				Deps: []cascade.DepBump{{Dep: "remotedialer-proxy", Module: "github.com/rancher/remotedialer-proxy", Version: "v0.10.0-rc.6", Strategy: config.StrategyWaitBumpRemotedialerProxy}},
			}},
		}},
	}
	bp := &op.Stages[0].Bumps[0]

	// 1. The go.mod PR opens right away, without waiting for anything.
	if mutated, err := r.openCascadeStageBumps(ctx, op, 0, 42, "u"); err != nil || !mutated {
		t.Fatalf("open: mutated=%v err=%v, want the PR opened immediately", mutated, err)
	}
	if bp.PR == 0 || bp.State != "open" {
		t.Fatalf("after open: PR=%d State=%q", bp.PR, bp.State)
	}

	// 2. The PR merges: the bump waits instead of completing.
	mergeFakePR(t, gh, bp.PR)
	if _, err := r.pollCascadeBumps(ctx, op); err != nil {
		t.Fatalf("pollCascadeBumps: %v", err)
	}
	if bp.State != cascade.BumpStateWaiting {
		t.Fatalf("after merge: State=%q, want %q", bp.State, cascade.BumpStateWaiting)
	}
	if allBumpsMerged(op.Stages[0]) || cascadeComplete(*op) {
		t.Errorf("a waiting bump must not complete the stage or the cascade")
	}

	// 3. Not satisfied yet: re-run, no error, still waiting, no new PR.
	b.scriptPending("x/rancher", "main")
	callsBefore := len(b.calls)
	for i := 0; i < 2; i++ {
		if _, err := r.pollCascadeBumps(ctx, op); err != nil {
			t.Fatalf("pollCascadeBumps: %v", err)
		}
		if mutated, err := r.openCascadeStageBumps(ctx, op, 0, 42, "u"); err != nil || mutated {
			t.Fatalf("waiting re-run: mutated=%v err=%v, want neither", mutated, err)
		}
		if bp.State != cascade.BumpStateWaiting {
			t.Fatalf("State=%q, want to keep waiting", bp.State)
		}
	}
	if got := len(b.calls) - callsBefore; got != 2 {
		t.Errorf("strategy re-ran %d times, want 2 (once per reconcile)", got)
	}

	// 4. Satisfied: the re-run is a no-op, so the bump is done.
	b.scriptNoOp("x/rancher", "main")
	if mutated, err := r.openCascadeStageBumps(ctx, op, 0, 42, "u"); err != nil || !mutated {
		t.Fatalf("satisfied: mutated=%v err=%v", mutated, err)
	}
	if bp.State != "merged" || !cascadeComplete(*op) {
		t.Errorf("after satisfied: State=%q complete=%v, want merged and complete", bp.State, cascadeComplete(*op))
	}
}

// TestCascadeBump_NoWaitMergesImmediately guards the other strategies: a merged
// PR with an ordinary strategy is merged straight away and never re-run.
func TestCascadeBump_NoWaitMergesImmediately(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{Repos: map[string]config.Repo{
		"rancher": {Kind: config.KindLeaf, Repo: "x/rancher"},
		"steve":   {Kind: config.KindPaired, Repo: "x/steve"},
	}}
	gh := newFakeGH(map[string]*fakeRepoState{})
	b := newFakeBumper(gh)
	r := newWithDeps("test", cfg, Settings{AutomationRepo: "owner/auto", Tokens: map[string]string{"owner/auto": "x"}}, gh, b)
	op := &cascade.Op{
		LeafRepo: "rancher", LeafBranch: "main",
		Stages: []cascade.Stage{{Layer: 1, Bumps: []cascade.Bump{{
			Repo: "rancher", Branch: "main",
			Deps: []cascade.DepBump{{Dep: "steve", Module: "github.com/rancher/steve", Version: "v0.9.0", Strategy: config.StrategyGoGet}},
		}}}},
	}
	bp := &op.Stages[0].Bumps[0]
	if _, err := r.openCascadeStageBumps(ctx, op, 0, 42, "u"); err != nil {
		t.Fatal(err)
	}
	mergeFakePR(t, gh, bp.PR)
	if _, err := r.pollCascadeBumps(ctx, op); err != nil {
		t.Fatal(err)
	}
	if bp.State != "merged" {
		t.Fatalf("State=%q, want merged", bp.State)
	}
	calls := len(b.calls)
	if _, err := r.openCascadeStageBumps(ctx, op, 0, 42, "u"); err != nil {
		t.Fatal(err)
	}
	if len(b.calls) != calls {
		t.Errorf("a merged ordinary bump was re-run")
	}
}

// mergeFakePR marks a registered fake PR as merged.
func mergeFakePR(t *testing.T, gh *fakeGH, number int) {
	t.Helper()
	gh.mu.Lock()
	defer gh.mu.Unlock()
	for _, p := range gh.prs {
		if p.Number == number {
			p.State, p.Merged = "closed", true
			return
		}
	}
	t.Fatalf("PR #%d not registered in the fake", number)
}
