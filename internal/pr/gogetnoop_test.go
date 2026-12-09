package pr

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestGoGetSkipsModuleNotInGoMod pins the behavior the charts v2 webhook
// cascades rely on: rancher's go.mod does not require webhook (only
// build.yaml carries its chart version), so the go-get strategy must leave
// the tree untouched and never run `go`. The bumper then reports a no-op and
// the cascade treats the rancher stage as already up to date.
func TestGoGetSkipsModuleNotInGoMod(t *testing.T) {
	bin := t.TempDir()
	goLog := filepath.Join(bin, "go.log")
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\necho \"$*\" >> '"+goLog+"'\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := t.TempDir()
	const goMod = "module github.com/rancher/rancher\n\ngo 1.24\n\nrequire github.com/rancher/remotedialer-proxy v0.9.1\n"
	writeFile(t, filepath.Join(dir, "go.mod"), goMod)
	writeFile(t, filepath.Join(dir, "pkg", "apis", "go.mod"), "module github.com/rancher/rancher/pkg/apis\n\ngo 1.24\n")

	err := goGetStrategy{}.Apply(context.Background(), dir, Module{Path: "github.com/rancher/webhook", Version: "v0.12.2-rc.1"})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := readFile(t, filepath.Join(dir, "go.mod")); got != goMod {
		t.Errorf("go.mod modified: %q", got)
	}
	if b, err := os.ReadFile(goLog); err == nil {
		t.Errorf("go ran for a module that no go.mod requires: %q", b)
	}
}
