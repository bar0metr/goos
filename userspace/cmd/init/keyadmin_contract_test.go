//go:build !goos_userspace

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

func contractFunction(t *testing.T, path, name string) *ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return fn
		}
	}
	t.Fatal("missing function", path, name)
	return nil
}

// TestListenerReloadIgnoresLegacyAuthorizedKeys enforces M5-F03: normal
// listener start/reload takes no legacy key candidate, never reads or parses
// the legacy authorized_keys file, and prepares the worker policy with the
// canonical empty key set. The retired key-reload branch must not return.
func TestListenerReloadIgnoresLegacyAuthorizedKeys(t *testing.T) {
	fn := contractFunction(t, "../remoted/main.go", "reloadCandidate")
	if fn.Type.Params != nil && len(fn.Type.Params.List) != 0 {
		t.Fatal("reloadCandidate still accepts a legacy key candidate")
	}
	prepared := 0
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.Ident:
			switch typed.Name {
			case "keyReader", "expectedRevision", "expectedPath", "keyReloadHost":
				t.Errorf("listener reload still uses retired key candidate %s", typed.Name)
			}
		case *ast.CallExpr:
			selector, ok := typed.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch selector.Sel.Name {
			case "Read", "ParseAuthorizedKeys", "LoadAuthorizedKeys", "ListAuthorizedKeys":
				t.Errorf("listener reload consumes legacy key data via %s", selector.Sel.Name)
			case "Prepare":
				if len(typed.Args) == 3 {
					if keys, ok := typed.Args[2].(*ast.Ident); ok && keys.Name == "nil" {
						prepared++
						return true
					}
				}
				t.Error("worker policy prepared with a non-empty key set")
			}
		}
		return true
	})
	if prepared != 1 {
		t.Fatalf("reloadCandidate prepares %d worker policies with the empty key set, want 1", prepared)
	}
}
func TestKeyControlTimeoutCancellationAndLateReplyReconciliation(t *testing.T) {
	calls := func(fn *ast.FuncDecl, name string) bool {
		found := false
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
					found = true
				}
			}
			return true
		})
		return found
	}
	notice := contractFunction(t, "../remoted/main.go", "notice")
	worker := contractFunction(t, "../remoted/main.go", "workerCall")
	if !calls(notice, "reconcileKeyReply") || !calls(worker, "reconcileKeyReply") {
		t.Fatal("late lease replies lost in shared control receiver")
	}
	// M5-F03: the retired KeyBegin grants nothing: no legacy key scope, no
	// file authority and no lease token.
	begin := contractFunction(t, "keyadmin.go", "remoteKeyControl")
	ast.Inspect(begin.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := ""
		switch function := call.Fun.(type) {
		case *ast.Ident:
			name = function.Name
		case *ast.SelectorExpr:
			name = function.Sel.Name
		}
		switch name {
		case "ensureRemotePolicyScopes", "remoteKeyScopes", "openRemoteKeyAuthority", "openRemoteAuthoritySession", "begin", "owns", "remoteKeyConfig", "remoteConfigPath", "openConfigSession":
			t.Errorf("retired key control still grants authority via %s", name)
		}
		return true
	})
}
