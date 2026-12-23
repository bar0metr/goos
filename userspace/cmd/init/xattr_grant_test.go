//go:build !goos_userspace

package main

import (
	"os"
	"strings"
	"testing"
)

// XattrAdmin is requested only by a local, grantable launch; account, remote
// and Linux launches never reach the administrative session constructor.
func TestApplicationXattrAdminIsLocalOnly(t *testing.T) {
	source, err := os.ReadFile("applications.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, want := range []string{
		"useXattrAdmin := grantable && localLaunch && grantsRequested&commands.GrantXattrAdmin != 0",
		"vfs.Authority{MetadataAdmin: metadataAdmin, XattrAdmin: xattrAdmin}",
		"session, reason = openAdminVFSSession(useMetadataAdmin, useXattrAdmin)",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("applications.go lacks %q", want)
		}
	}
	// Account sessions keep their rooted remote authority, which the grant
	// allowlist does not include XattrAdmin in and this file never augments.
	if strings.Contains(text, "authority.XattrAdmin") || strings.Contains(text, "remoteShellAuthority(principal.Home[:principal.HomeLen], remoteAccountGrant(principal)) {") &&
		strings.Contains(text, "principal.XattrAdmin") {
		t.Fatal("account authority widened with XattrAdmin")
	}
}
