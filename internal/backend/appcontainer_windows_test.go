package backend

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func testProfile(t *testing.T) *AppContainerProfile {
	t.Helper()
	name := fmt.Sprintf("command-relay-test-%d", os.Getpid())
	profile, err := EnsureAppContainerProfile(name)
	if err != nil {
		t.Fatalf("EnsureAppContainerProfile: %v", err)
	}
	t.Cleanup(func() {
		if err := DeleteAppContainerProfile(name); err != nil {
			t.Errorf("DeleteAppContainerProfile: %v", err)
		}
	})
	return profile
}

func pathSDDL(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%q): %v", path, err)
	}
	// Only the ACE list is compared: re-reading after a change drops the
	// owner/group prefix and may add the auto-inherited flag.
	sddl := sd.String()
	return sddl[strings.Index(sddl, "("):]
}

func TestEnsureAppContainerProfile_IsIdempotent(t *testing.T) {
	first := testProfile(t)
	second, err := EnsureAppContainerProfile(first.Name)
	if err != nil {
		t.Fatalf("second EnsureAppContainerProfile: %v", err)
	}
	if !first.SID.Equals(second.SID) {
		t.Fatalf("SID changed between calls: %s vs %s", first.SID, second.SID)
	}
	if !strings.HasPrefix(first.SID.String(), "S-1-15-2-") {
		t.Fatalf("SID %s is not an AppContainer SID", first.SID)
	}
}

func TestGrantAndRevokePathAccess_RoundTripsTheDACL(t *testing.T) {
	profile := testProfile(t)
	dir := t.TempDir()
	original := pathSDDL(t, dir)

	if err := GrantPathAccess(dir, profile.SID, ReadAccessMask, true); err != nil {
		t.Fatalf("GrantPathAccess: %v", err)
	}
	granted := pathSDDL(t, dir)
	if granted == original || !strings.Contains(granted, profile.SID.String()) {
		t.Fatalf("grant did not add an ACE for %s:\nbefore %s\nafter  %s", profile.SID, original, granted)
	}

	if err := GrantPathAccess(dir, profile.SID, ReadAccessMask, true); err != nil {
		t.Fatalf("second GrantPathAccess: %v", err)
	}
	if again := pathSDDL(t, dir); again != granted {
		t.Fatalf("second grant changed the DACL:\nfirst  %s\nsecond %s", granted, again)
	}

	if err := RevokePathAccess(dir, profile.SID); err != nil {
		t.Fatalf("RevokePathAccess: %v", err)
	}
	if revoked := pathSDDL(t, dir); revoked != original {
		t.Fatalf("revoke did not restore the DACL:\nbefore %s\nafter  %s", original, revoked)
	}
	if err := RevokePathAccess(dir, profile.SID); err != nil {
		t.Fatalf("revoke with no ACE present: %v", err)
	}
}

func TestFixedDriveRoots_IncludesSystemDrive(t *testing.T) {
	roots, err := FixedDriveRoots()
	if err != nil {
		t.Fatalf("FixedDriveRoots: %v", err)
	}
	want := strings.ToUpper(os.Getenv("SystemDrive")) + `\`
	for _, root := range roots {
		if strings.EqualFold(root, want) {
			return
		}
	}
	t.Fatalf("roots = %v, want them to include %s", roots, want)
}
