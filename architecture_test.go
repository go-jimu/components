package components_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/go-jimu/components"

type layer int

const (
	layerRoot layer = iota
	layerL0
	layerL1
	layerL2
)

// packageLayers classifies every package in the repository. Adding a new
// package requires placing it in a layer so dependency direction stays
// intentional.
var packageLayers = map[string]layer{
	"":                            layerRoot,
	"encoding":                    layerL0,
	"event":                       layerL0,
	"fsm":                         layerL0,
	"lifecycle":                   layerL0,
	"observe":                     layerL0,
	"retry":                       layerL0,
	"sweep":                       layerL0,
	"transaction":                 layerL0,
	"transaction/transactiontest": layerL0,
	"validation":                  layerL0,
	"config":                      layerL1,
	"config/env":                  layerL1,
	"config/file":                 layerL1,
	"config/inmem":                layerL1,
	"config/loader":               layerL1,
	"encoding/json":               layerL1,
	"encoding/proto":              layerL1,
	"encoding/toml":               layerL1,
	"encoding/yaml":               layerL1,
	"logging":                     layerL1,
	"event/inmem":                 layerL2,
	"event/outbox":                layerL2,
	"event/outbox/outboxtest":     layerL2,
	"event/outbox/publish":        layerL2,
	"idempotency":                 layerL2,
	"idempotency/idempotencytest": layerL2,
	"message":                     layerL2,
	"message/inbox":               layerL2,
	"message/inbox/inboxtest":     layerL2,
	"task":                        layerL2,
}

// allowedSameLayerImports lists the only permitted dependencies between
// packages in the same L0 or L2 layer.
var allowedSameLayerImports = map[string][]string{
	"transaction/transactiontest": {"transaction"},
	"event/outbox/outboxtest":     {"event/outbox"},
	"event/outbox/publish":        {"event/outbox", "message"},
	"idempotency/idempotencytest": {"idempotency"},
	"message/inbox":               {"message"},
	"message/inbox/inboxtest":     {"message", "message/inbox"},
}

// forbiddenPrefixes are heavy infrastructure, protocol, DI, or deprecated
// dependencies that must never enter non-test code in components.
var forbiddenPrefixes = []string{
	"connectrpc.com/",
	"database/sql",
	"github.com/hibiken/asynq",
	"github.com/pkg/errors",
	"github.com/prometheus/",
	"github.com/twmb/franz-go/",
	"go.opentelemetry.io/",
	"go.uber.org/fx",
	"google.golang.org/grpc",
	"net/http",
	"xorm.io/",
}

// Intent: every non-test Go file in components must obey the L2 -> L1 -> L0
// dependency hierarchy, L0 packages must depend only on the Go standard
// library, and no package may pull in forbidden external SDKs.
func TestArchitectureDependencyBoundaries(t *testing.T) {
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			name := entry.Name()
			if name == ".git" || name == "testdata" || strings.HasPrefix(name, ".") && name != "." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		pkg := filepath.ToSlash(filepath.Dir(path))
		if pkg == "." {
			pkg = ""
		}
		pkgLayer, ok := packageLayers[pkg]
		if !ok {
			t.Errorf("%s: package %q is not classified in packageLayers", path, pkg)
			return nil
		}

		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", path, err)
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("unquote import %s in %s: %v", spec.Path.Value, path, err)
			}
			if reason := checkImport(pkg, pkgLayer, imported); reason != "" {
				t.Errorf("%s imports %q: %s", path, imported, reason)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Intent: a forbidden SDK reached through a third-party dependency, as
// go.opentelemetry.io/otel/trace once was through github.com/samber/oops,
// burdens applications just as a direct import does.
func TestArchitectureTransitiveDependencies(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "./...").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for dep := range strings.Lines(string(out)) {
		dep = strings.TrimSpace(dep)
		if reason := forbiddenDependency(dep); reason != "" {
			t.Errorf("non-test code depends on %q: %s; find the path with go mod why -m or go list -deps", dep, reason)
		}
	}
}

func forbiddenDependency(imported string) string {
	for _, prefix := range forbiddenPrefixes {
		if imported == prefix || strings.HasPrefix(imported, prefix) {
			return "forbidden heavy or deprecated dependency"
		}
	}
	return ""
}

func checkImport(pkg string, pkgLayer layer, imported string) string {
	if reason := forbiddenDependency(imported); reason != "" {
		return reason
	}

	if pkgLayer == layerRoot {
		return "root package must have no runtime imports"
	}

	if imported == modulePath {
		return "must not import root package"
	}

	if target, internal := strings.CutPrefix(imported, modulePath+"/"); internal {
		targetLayer, ok := packageLayers[target]
		if !ok {
			return "imports unclassified internal package"
		}
		if targetLayer == layerRoot {
			return "must not import root package"
		}
		switch pkgLayer {
		case layerL0:
			if targetLayer != layerL0 {
				return "L0 package must not import L1 or L2 package"
			}
			if !slices.Contains(allowedSameLayerImports[pkg], target) {
				return "L0 package must remain independent of other L0 packages"
			}
		case layerL1:
			if targetLayer == layerL2 {
				return "L1 package must not import L2 package"
			}
		case layerL2:
			if targetLayer == layerL2 && !slices.Contains(allowedSameLayerImports[pkg], target) {
				return "L2 package must not import sibling L2 package unless explicitly allowed"
			}
		}
		return ""
	}

	if pkgLayer == layerL0 && !isStdlib(imported) {
		return "L0 package may import only Go standard library packages"
	}
	return ""
}

func isStdlib(importPath string) bool {
	first, _, _ := strings.Cut(importPath, "/")
	return !strings.Contains(first, ".")
}

func TestCheckImportRejectsRootPackage(t *testing.T) {
	if reason := checkImport("logging", layerL1, modulePath); reason == "" {
		t.Fatalf("checkImport allowed L1 package to import root module %q", modulePath)
	}
	if reason := checkImport("task", layerL2, modulePath); reason == "" {
		t.Fatalf("checkImport allowed L2 package to import root module %q", modulePath)
	}
}
