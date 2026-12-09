package pr

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/release-automation/internal/config"
	"github.com/rancher/release-automation/internal/scripts"
)

func requireTools(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			t.Skipf("%s not on PATH", n)
		}
	}
}

// TestWaitWebhookScript runs the embedded wait-webhook script: exit 0 only once
// build.yaml's webhookVersion carries the version, exit 75 (ErrNotReady) while
// it doesn't, and any other failure stays an ordinary error. It never edits
// build.yaml.
func TestWaitWebhookScript(t *testing.T) {
	requireTools(t, "yq")
	tests := []struct {
		name      string
		version   string
		build     string // build.yaml content; none written if empty
		wantReady bool
		wantErr   string // substring; "" means no error at all
	}{
		{name: "already landed", version: "v0.12.2-rc.1", build: "webhookVersion: 111.0.2+up0.12.2-rc.1\n", wantReady: true},
		{name: "landed on a different chart major", version: "v0.13.0-rc.11", build: "webhookVersion: 112.0.0+up0.13.0-rc.11\n", wantReady: true},
		{name: "older version still there", version: "v0.12.2-rc.2", build: "webhookVersion: 111.0.2+up0.12.2-rc.1\n"},
		{name: "ga not landed yet", version: "v0.12.2", build: "webhookVersion: 111.0.2+up0.12.2-rc.1\n"},
		{name: "rc is not a prefix match", version: "v0.12.2-rc.1", build: "webhookVersion: 111.0.2+up0.12.2-rc.11\n"},
		{name: "no build.yaml", version: "v0.12.2-rc.1", wantErr: "build.yaml not found"},
		{name: "key missing", version: "v0.12.2-rc.1", build: "other: x\n", wantErr: "webhookVersion missing"},
		{name: "bad version", version: "0.12.2", build: "webhookVersion: x\n", wantErr: "must be vX.Y.Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.build != "" {
				writeFile(t, filepath.Join(dir, "build.yaml"), tt.build)
			}
			s := scriptStrategy{name: "wait-webhook", body: scripts.WaitWebhook}
			var err error
			stderr := captureStderr(t, func() {
				err = s.Apply(context.Background(), dir, Module{Version: tt.version})
			})
			switch {
			case tt.wantErr != "":
				if err == nil || errors.Is(err, ErrNotReady) || !strings.Contains(stderr, tt.wantErr) {
					t.Fatalf("err = %v, stderr %q, want a plain error containing %q", err, stderr, tt.wantErr)
				}
			case tt.wantReady:
				if err != nil {
					t.Fatalf("Apply: %v", err)
				}
			default:
				if !errors.Is(err, ErrNotReady) {
					t.Fatalf("err = %v, want ErrNotReady", err)
				}
			}
			if tt.build != "" {
				if got := readFile(t, filepath.Join(dir, "build.yaml")); got != tt.build {
					t.Errorf("build.yaml modified: %q", got)
				}
			}
		})
	}
}

// TestWaitBumpRemotedialerProxyScript runs the embedded
// wait-bump-remotedialer-proxy script with a `go` stub that records its calls
// and, when asked, edits go.mod like a real bump would. go.mod is synced first,
// so a PR can open before rancher-assets has touched build.yaml; only once
// go.mod needs no change does the script wait on build.yaml. It never edits
// build.yaml.
func TestWaitBumpRemotedialerProxyScript(t *testing.T) {
	requireTools(t, "yq", "cksum")
	bin := t.TempDir()
	goLog := filepath.Join(bin, "go.log")
	// `go get` appends to go.mod when STUB_GO_CHANGES_GOMOD is set.
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\necho \"$*\" >> '"+goLog+"'\n"+
		"if [ \"$1\" = get ] && [ -n \"$STUB_GO_CHANGES_GOMOD\" ]; then echo '// bumped' >> go.mod; fi\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	const goCalls = "get github.com/rancher/remotedialer-proxy@v0.10.0-rc.6\nmod tidy"
	tests := []struct {
		name         string
		build        string
		gomodChanges bool
		wantReady    bool // false: ErrNotReady
	}{
		// The point of the design: go.mod needs the bump, so the strategy
		// succeeds (a PR opens) even though rancher-assets hasn't landed yet.
		{name: "go.mod bumped before assets landed", build: "remoteDialerProxyVersion: 111.0.1+up0.9.1\n", gomodChanges: true, wantReady: true},
		{name: "go.mod bumped, assets already landed", build: "remoteDialerProxyVersion: 112.0.0+up0.10.0-rc.6\n", gomodChanges: true, wantReady: true},
		// After its PR merged, go.mod is current: wait for build.yaml.
		{name: "go.mod current, assets not landed yet", build: "remoteDialerProxyVersion: 111.0.1+up0.9.1\n"},
		{name: "go.mod current, assets landed", build: "remoteDialerProxyVersion: 112.0.0+up0.10.0-rc.6\n", wantReady: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = os.Remove(goLog)
			if tt.gomodChanges {
				t.Setenv("STUB_GO_CHANGES_GOMOD", "1")
			} else {
				t.Setenv("STUB_GO_CHANGES_GOMOD", "")
			}
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "build.yaml"), tt.build)
			writeFile(t, filepath.Join(dir, "go.mod"), "module github.com/rancher/rancher\n")
			writeFile(t, filepath.Join(dir, "go.sum"), "")
			s := scriptStrategy{name: "wait-bump-remotedialer-proxy", body: scripts.WaitBumpRemotedialerProxy}
			var err error
			captureStderr(t, func() {
				err = s.Apply(context.Background(), dir, Module{Version: "v0.10.0-rc.6"})
			})
			if tt.wantReady && err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if !tt.wantReady && !errors.Is(err, ErrNotReady) {
				t.Fatalf("err = %v, want ErrNotReady", err)
			}
			if got := strings.TrimSpace(readFileIfExists(goLog)); got != goCalls {
				t.Errorf("go calls = %q, want %q", got, goCalls)
			}
			if got := readFile(t, filepath.Join(dir, "build.yaml")); got != tt.build {
				t.Errorf("build.yaml modified: %q", got)
			}
		})
	}
}

func readFileIfExists(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

// TestApplyBundle_NotReadyIsPending drives the bumper's local pipeline against
// a throwaway git repo: a strategy that isn't ready makes applyBundle return a
// Pending result with no error and no commit, and once it is ready the same
// call reports a no-op (the wait strategies never change the tree).
func TestApplyBundle_NotReadyIsPending(t *testing.T) {
	requireTools(t, "yq", "git")
	for _, tt := range []struct {
		name        string
		build       string
		wantPending bool
	}{
		{name: "not landed", build: "webhookVersion: 111.0.2+up0.12.2-rc.1\n", wantPending: true},
		{name: "landed", build: "webhookVersion: 111.0.2+up0.12.2-rc.2\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "build.yaml"), tt.build)
			for _, args := range [][]string{
				{"init", "--quiet", "-b", "main"},
				{"-c", "user.name=t", "-c", "user.email=t@example.com", "add", "-A"},
				{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "-m", "init"},
			} {
				if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			b := &Bumper{}
			req := Request{
				Repo:       "x/rancher",
				BaseBranch: "main",
				HeadBranch: "automation/test",
				Modules:    []Module{{Path: "github.com/rancher/webhook", Version: "v0.12.2-rc.2", Strategy: config.StrategyWaitWebhook}},
			}
			var res *Result
			var err error
			captureStderr(t, func() { res, err = b.applyBundle(context.Background(), dir, req) })
			if err != nil {
				t.Fatalf("applyBundle: %v", err)
			}
			if res == nil {
				t.Fatalf("applyBundle returned nil (a commit), want a Pending or NoOp result")
			}
			if res.Pending != tt.wantPending || res.NoOp == tt.wantPending {
				t.Errorf("Pending=%v NoOp=%v, want Pending=%v NoOp=%v (%s)", res.Pending, res.NoOp, tt.wantPending, !tt.wantPending, res.Notes)
			}
		})
	}
}
