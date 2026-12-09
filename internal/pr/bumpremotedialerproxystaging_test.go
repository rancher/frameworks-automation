package pr

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/release-automation/internal/scripts"
)

// rdpStagingIndex mimics rancher/charts' charts v2 staging index.yaml for
// remotedialer-proxy: one index for every Rancher release line, told apart by
// catalog.cattle.io/rancher-version. The two 0.11.0 entries on 2.18 are a
// broken index the script must refuse.
const rdpStagingIndex = `apiVersion: v1
entries:
  remotedialer-proxy:
  - version: 112.0.0+up0.10.0-rc.6
    appVersion: 0.10.0-rc.6
    annotations:
      catalog.cattle.io/rancher-version: '>= 2.17.0-0 < 2.18.0-0'
  - version: 111.0.1+up0.9.1
    appVersion: 0.9.1
    annotations:
      catalog.cattle.io/rancher-version: '>= 2.16.0-0 < 2.17.0-0'
  - version: 111.0.9+up0.10.0-rc.6
    appVersion: 0.10.0-rc.6
    annotations:
      catalog.cattle.io/rancher-version: '>= 2.16.0-0 < 2.17.0-0'
  - version: 113.0.0+up0.11.0
    appVersion: 0.11.0
    annotations:
      catalog.cattle.io/rancher-version: '>= 2.18.0-0 < 2.19.0-0'
  - version: 113.0.1+up0.11.0
    appVersion: 0.11.0
    annotations:
      catalog.cattle.io/rancher-version: '>= 2.18.0-0 < 2.19.0-0'
`

// TestBumpRemotedialerProxyStagingScript runs the embedded
// bump-remotedialer-proxy-staging script through scriptStrategy against a fake
// rancher tree, with `curl` serving rdpStagingIndex and `go` recording its
// calls: only the entries of the RANCHER_MINOR line count, exactly one must
// match, and go.mod is synced to the plain app version.
func TestBumpRemotedialerProxyStagingScript(t *testing.T) {
	if _, err := exec.LookPath("yq"); err != nil {
		t.Skip("yq not on PATH")
	}
	bin := t.TempDir()
	index := filepath.Join(bin, "index.yaml")
	writeFile(t, index, rdpStagingIndex)
	goLog := filepath.Join(bin, "go.log")
	for name, body := range map[string]string{
		"curl": "#!/bin/sh\ncat '" + index + "'\n",
		"go":   "#!/bin/sh\necho \"$*\" >> '" + goLog + "'\n",
	} {
		writeFile(t, filepath.Join(bin, name), body)
		if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	const prev = "remoteDialerProxyVersion: 100.0.0+up0.1.0\n"
	tests := []struct {
		name         string
		version      string
		rancherMinor string
		build        string // build.yaml before the run; prev if empty
		want         string
		wantGoCalls  []string
		wantErr      string
	}{
		{
			name: "2.17 line", version: "v0.10.0-rc.6", rancherMinor: "2.17",
			want: "112.0.0+up0.10.0-rc.6",
			wantGoCalls: []string{
				"get github.com/rancher/remotedialer-proxy@v0.10.0-rc.6",
				"mod tidy",
				"generate ./...",
			},
		},
		{
			name: "same appVersion on the 2.16 line", version: "v0.10.0-rc.6", rancherMinor: "2.16",
			want: "111.0.9+up0.10.0-rc.6",
			wantGoCalls: []string{
				"get github.com/rancher/remotedialer-proxy@v0.10.0-rc.6",
				"mod tidy",
				"generate ./...",
			},
		},
		{
			// build.yaml is current but go.mod may have drifted: go.mod is
			// still synced, and the generate step is skipped.
			name: "build.yaml already current still syncs go.mod", version: "v0.9.1", rancherMinor: "2.16",
			build: "remoteDialerProxyVersion: 111.0.1+up0.9.1\n",
			want:  "111.0.1+up0.9.1",
			wantGoCalls: []string{
				"get github.com/rancher/remotedialer-proxy@v0.9.1",
				"mod tidy",
			},
		},
		{name: "not staged for that line", version: "v0.9.1", rancherMinor: "2.17", wantErr: "no remotedialer-proxy entry with appVersion=0.9.1 for Rancher 2.17"},
		{name: "minor is not a prefix match", version: "v0.10.0-rc.6", rancherMinor: "2.1", wantErr: "no remotedialer-proxy entry"},
		{name: "two entries for the line", version: "v0.11.0", rancherMinor: "2.18", wantErr: "more than one remotedialer-proxy entry"},
		{name: "missing RANCHER_MINOR", version: "v0.9.1", wantErr: "RANCHER_MINOR env var must be"},
		{name: "malformed RANCHER_MINOR", version: "v0.9.1", rancherMinor: "v2.16", wantErr: "RANCHER_MINOR env var must be"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.RemoveAll(goLog); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			before := tt.build
			if before == "" {
				before = prev
			}
			writeFile(t, filepath.Join(dir, "build.yaml"), before)

			s := scriptStrategy{name: "bump-remotedialer-proxy-staging", body: scripts.BumpRemotedialerProxyStaging}
			var err error
			stderr := captureStderr(t, func() {
				err = s.Apply(context.Background(), dir, Module{Version: tt.version, RancherMinor: tt.rancherMinor})
			})
			got := readFile(t, filepath.Join(dir, "build.yaml"))
			calls := strings.TrimSpace(readFileIfExists(goLog))
			if tt.wantErr != "" {
				// run() streams the script's stderr to the CI log rather than
				// into the error, so the message is read from there.
				if err == nil || !strings.Contains(stderr, tt.wantErr) {
					t.Fatalf("Apply error = %v, stderr %q, want containing %q", err, stderr, tt.wantErr)
				}
				if got != before {
					t.Errorf("build.yaml modified on error: %q", got)
				}
				if calls != "" {
					t.Errorf("go ran on error: %q", calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if want := "remoteDialerProxyVersion: " + tt.want + "\n"; got != want {
				t.Errorf("build.yaml = %q, want %q", got, want)
			}
			if want := strings.Join(tt.wantGoCalls, "\n"); calls != want {
				t.Errorf("go calls = %q, want %q", calls, want)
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
