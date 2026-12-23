package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// TestServiceRunStartsUndeliveredLoopOnlyThroughKernel pins the single-start guarantee: RegisterUndelivered already
// registers Component.Loop with the kernel, so a second direct goroutine in Service.Run would run two retry scans.
func TestServiceRunStartsUndeliveredLoopOnlyThroughKernel(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(serverDir, "internal/assistant/service_run.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var run *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "Run" {
			run = fn
		}
	}
	if run == nil {
		t.Fatal("Service.Run not found")
	}
	startLoops := 0
	ast.Inspect(run.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if selector.Sel.Name == "StartLoops" {
			startLoops++
		}
		if selector.Sel.Name != "Loop" {
			return true
		}
		receiver, ok := selector.X.(*ast.CallExpr)
		if !ok {
			return true
		}
		if kept, ok := receiver.Fun.(*ast.SelectorExpr); ok && kept.Sel.Name == "keptMessages" {
			t.Fatal("Service.Run starts keptMessages().Loop directly; RegisterUndelivered already registered it")
		}
		return true
	})
	if startLoops != 1 {
		t.Fatalf("Service.Run calls StartLoops %d times, want exactly 1", startLoops)
	}
}
