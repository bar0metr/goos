//go:build !goos_userspace

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

func TestRemoteShellGrantsMatchStartupContract(t *testing.T) {
	parse := func(path string) *ast.File {
		t.Helper()
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	literal := func(expression ast.Expr) string {
		value, ok := expression.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return ""
		}
		text, _ := strconv.Unquote(value.Value)
		return text
	}
	required := make(map[string]bool)
	for _, declaration := range parse("../shell/main.go").Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != "userspaceMain" {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			assignment, ok := node.(*ast.AssignStmt)
			if !ok || len(assignment.Lhs) != 2 || len(assignment.Rhs) != 1 {
				return true
			}
			if name, ok := assignment.Lhs[1].(*ast.Ident); !ok || name.Name == "_" {
				return true
			}
			call, ok := assignment.Rhs[0].(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			method, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || method.Sel.Name != "Handle" {
				return true
			}
			if receiver, ok := method.X.(*ast.Ident); ok && receiver.Name == "startupData" {
				required[literal(call.Args[0])] = true
			}
			return true
		})
	}
	granted := make(map[string]bool)
	for _, declaration := range parse("remote.go").Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != "launchRemoteShell" {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			if field, ok := node.(*ast.KeyValueExpr); ok {
				if name, ok := field.Key.(*ast.Ident); ok && name.Name == "Name" {
					granted[literal(field.Value)] = true
				}
			}
			return true
		})
	}
	if len(required) == 0 || len(granted) == 0 {
		t.Fatal("startup or launch contract missing")
	}
	for name := range required {
		if !granted[name] {
			t.Errorf("remote shell lacks required startup grant %q", name)
		}
	}
}

func nativeFunction(t *testing.T, path, name string) *ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Name.Name == name {
			return function
		}
	}
	t.Fatalf("missing %s in %s", name, path)
	return nil
}

func TestRemoteExecRejectClosesHandlesBeforeSnapshotMutation(t *testing.T) {
	function := nativeFunction(t, "remote.go", "pollRemoteWorker")
	cleanup := false
	var check, snapshot token.Pos
	ast.Inspect(function.Body, func(node ast.Node) bool {
		if deferred, ok := node.(*ast.DeferStmt); ok {
			if name, ok := deferred.Call.Fun.(*ast.Ident); ok && name.Name == "closeMessageHandles" {
				cleanup = true
			}
		}
		if call, ok := node.(*ast.CallExpr); ok {
			if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "copyRemoteCommand" {
				snapshot = call.Pos()
			}
			if method, ok := call.Fun.(*ast.SelectorExpr); ok && method.Sel.Name == "CheckOpen" {
				check = call.Pos()
			}
		}
		return true
	})
	if !cleanup {
		t.Fatal("rejected request can retain transferred command handle")
	}
	if check == 0 || snapshot == 0 || check >= snapshot {
		t.Fatal("duplicate Open can overwrite pending command")
	}
}

func TestLauncherPreservesSessionOwnedExecInput(t *testing.T) {
	application := nativeFunction(t, "applications.go", "launchExecutable")
	captured, installed := false, false
	ast.Inspect(application.Body, func(node ast.Node) bool {
		assignment, ok := node.(*ast.AssignStmt)
		if !ok || len(assignment.Lhs) != 1 || len(assignment.Rhs) != 1 {
			return true
		}
		if name, ok := assignment.Lhs[0].(*ast.Ident); ok && name.Name == "inputBorrowed" {
			if shared, ok := assignment.Rhs[0].(*ast.SelectorExpr); ok && shared.Sel.Name == "Shared" {
				captured = true
			}
		}
		if field, ok := assignment.Lhs[0].(*ast.SelectorExpr); ok && field.Sel.Name == "inputBorrowed" {
			if name, ok := assignment.Rhs[0].(*ast.Ident); ok && name.Name == "inputBorrowed" {
				installed = true
			}
		}
		return true
	})
	guarded := false
	ast.Inspect(nativeFunction(t, "launcher.go", "closeLauncher").Body, func(node ast.Node) bool {
		if expression, ok := node.(*ast.UnaryExpr); ok && expression.Op == token.NOT {
			if field, ok := expression.X.(*ast.SelectorExpr); ok && field.Sel.Name == "inputBorrowed" {
				guarded = true
			}
		}
		return true
	})
	if !captured || !installed || !guarded {
		t.Fatal("launcher may close session-owned exec stdin")
	}
}

func TestVFSControlsUseSharedOwnership(t *testing.T) {
	files := []string{"applications.go", "filesystem.go", "remotestorage.go", "shutdown.go", "system.go"}
	shared := 0
	for _, path := range files {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Control" {
				if owner, ok := selector.X.(*ast.Ident); ok && owner.Name == "filesystemRequests" {
					shared++
				}
			}
			if name, ok := call.Fun.(*ast.Ident); ok && (name.Name == "sendMessage" || name.Name == "receive") && len(call.Args) != 0 {
				if endpoint, ok := call.Args[0].(*ast.Ident); ok && endpoint.Name == "vfsControlHandle" {
					t.Errorf("%s bypasses VFS control quarantine", path)
				}
			}
			return true
		})
	}
	if shared != 7 {
		t.Fatalf("%d protected VFS control exchanges, want 7", shared)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "prepare.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	checked := false
	ast.Inspect(file, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if ok && selector.Sel.Name == "Complete" {
			if owner, ok := selector.X.(*ast.Ident); ok && owner.Name == "filesystemRequests" {
				checked = true
			}
		}
		return true
	})
	if !checked {
		t.Fatal("async executable completion bypasses endpoint ownership")
	}
}

// TestAdmissionBindsThroughCoherentLookup enforces §2's admission rule: the
// principal must be authorized and resolved in one committed snapshot, never by
// authorizing a key and then fetching a principal by name in a second request.
func TestAdmissionBindsThroughCoherentLookup(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "remote.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var body *ast.FuncDecl
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if ok && function.Name.Name == "resolveRemotePrincipal" {
			body = function
			break
		}
	}
	if body == nil {
		t.Fatal("resolveRemotePrincipal not found")
	}
	var coherent, splitAuthorize, splitResolve int
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		identifier, ok := call.Fun.(*ast.Ident)
		if !ok {
			return true
		}
		switch identifier.Name {
		case "identityAuthorizeAndResolve":
			coherent++
		case "identityAuthorizeKey":
			splitAuthorize++
		case "identityGetAccount":
			splitResolve++
		}
		return true
	})
	if coherent != 1 {
		t.Fatalf("resolveRemotePrincipal makes %d coherent authorize-and-resolve calls, want 1", coherent)
	}
	if splitAuthorize != 0 || splitResolve != 0 {
		t.Fatalf("resolveRemotePrincipal still splits authorization (%d) from resolution (%d)", splitAuthorize, splitResolve)
	}
}

// TestAdmissionUsesOneUseToken enforces §2's admission rule at the source
// level: a handshake probe must issue a bounded one-use token, and the signed
// authentication must consume it before binding the principal.
func TestAdmissionUsesOneUseToken(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "remote.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var poll *ast.FuncDecl
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if ok && function.Name.Name == "pollRemoteWorker" {
			poll = function
			break
		}
	}
	if poll == nil {
		t.Fatal("pollRemoteWorker not found")
	}
	var issues, consumes int
	ast.Inspect(poll, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.IncDecStmt:
			if identifier, ok := typed.X.(*ast.Ident); ok && identifier.Name == "remoteAdmissionTokens" {
				issues++
			}
		case *ast.CallExpr:
			selector, ok := typed.Fun.(*ast.SelectorExpr)
			if ok && selector.Sel.Name == "Admit" {
				if identifier, ok := selector.X.(*ast.Ident); ok && identifier.Name == "remoteadmission" {
					consumes++
				}
			}
		}
		return true
	})
	if issues != 1 {
		t.Fatalf("probe issues %d admission tokens, want 1", issues)
	}
	if consumes != 1 {
		t.Fatalf("signed authentication consumes %d admission tokens, want 1", consumes)
	}
	// Teardown must clear an outstanding token so a closed connection cannot resume.
	var closes bool
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != "closeRemoteWorker" {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			assignment, ok := node.(*ast.AssignStmt)
			if ok && len(assignment.Lhs) == 1 {
				if selector, ok := assignment.Lhs[0].(*ast.SelectorExpr); ok && selector.Sel.Name == "pending" {
					closes = true
				}
			}
			return true
		})
	}
	if !closes {
		t.Fatal("closeRemoteWorker does not clear the outstanding admission")
	}
}
