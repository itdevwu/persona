package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/wirecount"
)

func executionDomain(pkg string) bool {
	return slices.ContainsFunc(executionDomains, func(root string) bool { return under(pkg, root) })
}

func localExecutor(pkg string) bool {
	return slices.ContainsFunc(localExecutors, func(root string) bool { return under(pkg, root) })
}

// executionRoot returns the recognized execution-domain or local-executor root
// containing pkg. Node homes live below internal/node, so their own subtree must
// not be mistaken for the forbidden node root.
func executionRoot(pkg string) string {
	for _, root := range slices.Concat(executionDomains, localExecutors) {
		if under(pkg, root) {
			return root
		}
	}
	return ""
}

// taskWorkspaceLocalExecutor is the original scope of the typed-payload ratchet.
// Other local executors have separate legacy allowances and must not be pulled in.
func taskWorkspaceLocalExecutor(pkg string) bool {
	return under(pkg, "internal/taskworkspace/local") || under(pkg, "internal/node/taskworkspace/local")
}

// executionImportAllowed keeps a root's own subtree out of the forbidden node
// predicate. Registered node-home local executors are also shared device-local
// leaves: legacy execution domains still link them while W10-2 moves their own
// homes. Sibling execution domains remain forbidden.
func executionImportAllowed(dep, ownRoot string) bool {
	if ownRoot != "" && under(dep, ownRoot) {
		return true
	}
	return slices.ContainsFunc(localExecutors, func(root string) bool {
		return strings.HasPrefix(root, "internal/node/") && under(dep, root)
	})
}

// Inspect the local import graph across build tags and platforms. Domain tests
// must stand alone too. Tests of unrelated dependencies do not enter the graph.
func executionImportProblems(files []goFile) []string {
	imports := make(map[string][]string)
	var roots []string
	for _, f := range files {
		if executionDomain(f.pkg) || localExecutor(f.pkg) {
			roots = append(roots, f.pkg)
		} else if f.test {
			continue
		}
		for _, imp := range f.imports {
			if dep, ok := strings.CutPrefix(imp, modulePath); ok {
				imports[f.pkg] = append(imports[f.pkg], dep)
			}
		}
	}

	forbidden := slices.Concat([]string{"internal/node", "internal/nodecmd"}, hubPart, managerPart)
	var problems []string
	seen := make(map[string]bool)
	var visit func(string, string, string)
	visit = func(pkg, path, ownRoot string) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		for _, dep := range imports[pkg] {
			next := path + " -> " + dep
			if slices.ContainsFunc(forbidden, func(root string) bool {
				return under(dep, root) && !executionImportAllowed(dep, ownRoot)
			}) {
				problems = append(problems, next)
				continue
			}
			visit(dep, next, ownRoot)
		}
	}
	for _, root := range roots {
		visit(root, root, executionRoot(root))
	}
	return problems
}

func TestExecutionDomainsDoNotImportNode(t *testing.T) {
	for _, path := range executionImportProblems(serverGoFiles(t)) {
		t.Errorf("execution domain imports a node or management package: %s; depend on contracts and inject implementations from nodecmd", path)
	}
}

// A node-home execution domain or local executor may import itself from an external
// test and its own subpackages. Registered local executors are shared leaves, while
// the node root, shared node packages, sibling execution domains and hub/manager stay forbidden.
func TestExecutionNodeHomeAllowsOnlyItsOwnSubtree(t *testing.T) {
	for _, tc := range []struct {
		own           string
		subpkg        string
		siblingDomain string
	}{
		{"internal/node/execpolicy", "records", "internal/node/sessionexec"},
		{"internal/node/taskworkspace/local", "managedworkspace", "internal/node/execpolicy"},
	} {
		t.Run(tc.own, func(t *testing.T) {
			files := []goFile{
				{pkg: tc.own, test: true, imports: []string{modulePath + tc.own}},
				{pkg: tc.own, imports: []string{modulePath + tc.own + "/" + tc.subpkg}},
			}
			if got := executionImportProblems(files); len(got) != 0 {
				t.Fatalf("own-subtree imports = %v, want none", got)
			}
			if tc.own != "internal/node/taskworkspace/local" {
				got := executionImportProblems([]goFile{{
					pkg: tc.own, imports: []string{modulePath + "internal/node/taskworkspace/local"},
				}})
				if len(got) != 0 {
					t.Errorf("shared local-executor import = %v, want none", got)
				}
			}
			for _, dep := range []string{
				"internal/node", "internal/node/nodekit", "internal/node/workspace",
				"internal/node/taskworkspace", tc.siblingDomain,
				"internal/nodecmd", "internal/hub",
			} {
				got := executionImportProblems([]goFile{{pkg: tc.own, imports: []string{modulePath + dep}}})
				want := []string{tc.own + " -> " + dep}
				if !slices.Equal(got, want) {
					t.Errorf("forbidden import %s problems = %v, want %v", dep, got, want)
				}
			}
		})
	}
}

// Check signatures, aliases and literals as well as the contract fields counted
// by the wire ratchet, including in adapter subpackages.
func executionUntypedMaps(file *ast.File) []token.Pos {
	var positions []token.Pos
	for m := range ast.Preorder(file) {
		if typ, ok := m.(*ast.MapType); ok && wirecount.IsMapAny(typ) {
			positions = append(positions, typ.Pos())
		}
	}
	return positions
}

func TestExecutionDomainsKeepPayloadsTyped(t *testing.T) {
	for _, f := range serverGoFiles(t) {
		if f.test || !(executionDomain(f.pkg) || taskWorkspaceLocalExecutor(f.pkg)) {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, filepath.Join(serverDir, f.pkg, f.name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, pos := range executionUntypedMaps(file) {
			t.Errorf("%s: use a typed execution payload or an existing protocol type instead of an untyped map", set.Position(pos))
		}
	}
}
