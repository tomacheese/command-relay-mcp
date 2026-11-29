package backend

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// AppContainerProfileName is the single profile every command_read call runs
// under. One profile keeps the read grants to one SID; a profile per call
// would need a fresh grant on every root for each call.
const AppContainerProfileName = "command-relay-read"

const (
	fileGenericRead    = 0x120089
	fileGenericWrite   = 0x120116
	fileGenericExecute = 0x1200A0
	deleteAccess       = 0x10000

	// ReadAccessMask is what the read grants give the sandbox SID.
	ReadAccessMask = fileGenericRead | fileGenericExecute
	// ScratchAccessMask lets the sandboxed command use its scratch directory
	// and lets it delete the files it created there.
	ScratchAccessMask = fileGenericRead | fileGenericWrite | fileGenericExecute | deleteAccess

	// Object-specific rights plus READ_CONTROL only: no WRITE_DAC,
	// WRITE_OWNER or DELETE, so the sandbox cannot rewrite the window
	// station's or desktop's own DACL.
	windowStationAllAccess = 0x0002037F
	desktopAllAccess       = 0x000201FF

	hrAlreadyExists = 0x800700B7
)

var (
	userenv           = windows.NewLazySystemDLL("userenv.dll")
	procCreateProfile = userenv.NewProc("CreateAppContainerProfile")
	procDeriveSID     = userenv.NewProc("DeriveAppContainerSidFromAppContainerName")
	procDeleteProfile = userenv.NewProc("DeleteAppContainerProfile")
	procGetFolderPath = userenv.NewProc("GetAppContainerFolderPath")

	procCoTaskMemFree = windows.NewLazySystemDLL("ole32.dll").NewProc("CoTaskMemFree")
	procDeleteAce     = windows.NewLazySystemDLL("advapi32.dll").NewProc("DeleteAce")

	user32                  = windows.NewLazySystemDLL("user32.dll")
	procGetProcessWindowSta = user32.NewProc("GetProcessWindowStation")
	procOpenWindowStation   = user32.NewProc("OpenWindowStationW")
	procCloseWindowStation  = user32.NewProc("CloseWindowStation")
	procGetThreadDesktop    = user32.NewProc("GetThreadDesktop")
	procOpenDesktop         = user32.NewProc("OpenDesktopW")
	procCloseDesktop        = user32.NewProc("CloseDesktop")
	procGetUserObjectInfo   = user32.NewProc("GetUserObjectInformationW")
)

// AppContainerProfile identifies the AppContainer a sandboxed command runs in.
type AppContainerProfile struct {
	Name string
	SID  *windows.SID
}

// EnsureAppContainerProfile creates the named profile, or derives the SID of
// the existing one.
func EnsureAppContainerProfile(name string) (*AppContainerProfile, error) {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	var created *windows.SID
	hr, _, _ := procCreateProfile.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(namePtr)), 0, 0, uintptr(unsafe.Pointer(&created)))
	var owned *windows.SID
	switch {
	case hr == 0:
		defer windows.FreeSid(created)
		if owned, err = created.Copy(); err != nil {
			return nil, fmt.Errorf("copy AppContainer SID for %q: %w", name, err)
		}
	case uint32(hr) == hrAlreadyExists:
		if owned, err = DeriveAppContainerSID(name); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("CreateAppContainerProfile %q: HRESULT 0x%08x", name, uint32(hr))
	}
	profile := &AppContainerProfile{Name: name, SID: owned}
	if err := RestrictProfileStorage(profile); err != nil {
		return nil, fmt.Errorf("restrict storage of AppContainer %q: %w", name, err)
	}
	return profile, nil
}

// DeriveAppContainerSID returns the SID of the named profile without creating
// it. The SID depends only on the name, so it is the same for every account.
func DeriveAppContainerSID(name string) (*windows.SID, error) {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	var sid *windows.SID
	hr, _, _ := procDeriveSID.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(&sid)))
	if hr != 0 {
		return nil, fmt.Errorf("DeriveAppContainerSidFromAppContainerName %q: HRESULT 0x%08x", name, uint32(hr))
	}
	defer windows.FreeSid(sid)
	return sid.Copy()
}

// DeleteAppContainerProfile removes the named profile. A profile that does
// not exist is not an error.
func DeleteAppContainerProfile(name string) error {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	hr, _, _ := procDeleteProfile.Call(uintptr(unsafe.Pointer(namePtr)))
	const hrNotFound = 0x80070002 // HRESULT_FROM_WIN32(ERROR_FILE_NOT_FOUND)
	if hr != 0 && uint32(hr) != hrNotFound {
		return fmt.Errorf("DeleteAppContainerProfile %q: HRESULT 0x%08x", name, uint32(hr))
	}
	return nil
}

func trusteeForSID(sid *windows.SID) windows.TRUSTEE {
	return windows.TRUSTEE{
		TrusteeForm:  windows.TRUSTEE_IS_SID,
		TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
		TrusteeValue: windows.TrusteeValueFromSID(sid),
	}
}

const (
	accessAllowedCallbackACEType = 9
	accessDeniedCallbackACEType  = 10
)

// aceWithSID returns the ACE at index i when it has the plain
// header/mask/SID layout: allow, deny, and their callback variants (Windows
// uses the callback type for the grant it puts on an AppContainer's own
// folder). Other ACE types are reported as not matching.
func aceWithSID(dacl *windows.ACL, i uint32) (*windows.ACCESS_ALLOWED_ACE, *windows.SID, bool) {
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(dacl, i, &ace); err != nil {
		return nil, nil, false
	}
	switch ace.Header.AceType {
	case windows.ACCESS_ALLOWED_ACE_TYPE, windows.ACCESS_DENIED_ACE_TYPE, accessAllowedCallbackACEType, accessDeniedCallbackACEType:
		return ace, (*windows.SID)(unsafe.Pointer(&ace.SidStart)), true
	}
	return nil, nil, false
}

func hasAllowACE(dacl *windows.ACL, sid *windows.SID, mask uint32, flags uint8) bool {
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		ace, aceSID, ok := aceWithSID(dacl, i)
		if ok && ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE && aceSID.Equals(sid) &&
			uint32(ace.Mask)&mask == mask && ace.Header.AceFlags&flags == flags {
			return true
		}
	}
	return false
}

var errNullDACL = errors.New("object has a NULL DACL (full access for everyone); refusing to replace it with a restrictive one")

func inheritFlags(inherit bool) (explicit uint32, aceFlags uint8) {
	if inherit {
		return windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT, 0x3 // OBJECT_INHERIT_ACE | CONTAINER_INHERIT_ACE
	}
	return windows.NO_INHERITANCE, 0
}

// GrantPathAccess adds an allow ACE for sid on path, inheritable when inherit
// is set. It is idempotent and only ever adds an ACE for sid.
func GrantPathAccess(path string, sid *windows.SID, mask uint32, inherit bool) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read DACL of %q: %w", path, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("read DACL of %q: %w", path, err)
	}
	if dacl == nil {
		return fmt.Errorf("%q: %w", path, errNullDACL)
	}
	explicit, aceFlags := inheritFlags(inherit)
	if hasAllowACE(dacl, sid, mask, aceFlags) {
		return nil
	}
	merged, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.ACCESS_MASK(mask),
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       explicit,
		Trustee:           trusteeForSID(sid),
	}}, dacl)
	if err != nil {
		return fmt.Errorf("build DACL for %q: %w", path, err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, merged, nil); err != nil {
		return fmt.Errorf("grant access on %q: %w", path, err)
	}
	return nil
}

// RevokePathAccess removes every ACE of sid from path, inherited ones
// included, and lets the change propagate to inheriting children. It never
// touches another principal's ACEs, and does nothing when sid has no ACE on
// path.
func RevokePathAccess(path string, sid *windows.SID) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read DACL of %q: %w", path, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("read DACL of %q: %w", path, err)
	}
	if dacl == nil {
		return nil
	}
	deleted := false
	for i := int(dacl.AceCount) - 1; i >= 0; i-- {
		if _, aceSID, ok := aceWithSID(dacl, uint32(i)); ok && aceSID.Equals(sid) {
			if r, _, callErr := procDeleteAce.Call(uintptr(unsafe.Pointer(dacl)), uintptr(i)); r == 0 {
				return fmt.Errorf("delete ACE %d of %q: %w", i, path, callErr)
			}
			deleted = true
		}
	}
	if !deleted {
		return nil
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("revoke access on %q: %w", path, err)
	}
	return nil
}

// FixedDriveRoots returns the root directory (for example `C:\`) of every
// fixed local drive. Removable and network drives are excluded.
func FixedDriveRoots() ([]string, error) {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, fmt.Errorf("GetLogicalDrives: %w", err)
	}
	var roots []string
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		rootPtr, err := windows.UTF16PtrFromString(root)
		if err != nil {
			return nil, err
		}
		if windows.GetDriveType(rootPtr) == windows.DRIVE_FIXED {
			roots = append(roots, root)
		}
	}
	return roots, nil
}

var (
	windowObjectsMu      sync.Mutex
	windowObjectsGranted = map[string]bool{}
)

// GrantWindowObjects gives sid access to the Agent's window station and
// desktop. user32 fails to initialize in an AppContainer without it, which
// stops PowerShell from starting. The ACE is only for sid and is idempotent.
func GrantWindowObjects(sid *windows.SID) error {
	windowObjectsMu.Lock()
	defer windowObjectsMu.Unlock()
	if windowObjectsGranted[sid.String()] {
		return nil
	}

	const readControl, writeDAC = 0x20000, 0x40000
	station, _, _ := procGetProcessWindowSta.Call()
	if station == 0 {
		return errors.New("GetProcessWindowStation failed")
	}
	stationName, err := userObjectName(station)
	if err != nil {
		return err
	}
	stationNamePtr, err := windows.UTF16PtrFromString(stationName)
	if err != nil {
		return err
	}
	hStation, _, callErr := procOpenWindowStation.Call(uintptr(unsafe.Pointer(stationNamePtr)), 0, readControl|writeDAC)
	if hStation == 0 {
		return fmt.Errorf("OpenWindowStation %q: %w", stationName, callErr)
	}
	defer procCloseWindowStation.Call(hStation)
	if err := addWindowObjectACE(windows.Handle(hStation), sid, windowStationAllAccess); err != nil {
		return fmt.Errorf("window station %q: %w", stationName, err)
	}

	desktop, _, _ := procGetThreadDesktop.Call(uintptr(windows.GetCurrentThreadId()))
	if desktop == 0 {
		return errors.New("GetThreadDesktop failed")
	}
	desktopName, err := userObjectName(desktop)
	if err != nil {
		return err
	}
	desktopNamePtr, err := windows.UTF16PtrFromString(desktopName)
	if err != nil {
		return err
	}
	hDesktop, _, callErr := procOpenDesktop.Call(uintptr(unsafe.Pointer(desktopNamePtr)), 0, 0, readControl|writeDAC)
	if hDesktop == 0 {
		return fmt.Errorf("OpenDesktop %q: %w", desktopName, callErr)
	}
	defer procCloseDesktop.Call(hDesktop)
	if err := addWindowObjectACE(windows.Handle(hDesktop), sid, desktopAllAccess); err != nil {
		return fmt.Errorf("desktop %q: %w", desktopName, err)
	}

	windowObjectsGranted[sid.String()] = true
	return nil
}

func userObjectName(handle uintptr) (string, error) {
	const uoiName = 2
	buf := make([]uint16, 256)
	var needed uint32
	ok, _, callErr := procGetUserObjectInfo.Call(handle, uoiName, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&needed)))
	if ok == 0 {
		return "", fmt.Errorf("GetUserObjectInformation: %w", callErr)
	}
	return windows.UTF16ToString(buf), nil
}

var (
	nullDeviceMu      sync.Mutex
	nullDeviceGranted = map[string]bool{}
)

// GrantNullDevice lets sid write to the null device. The device's DACL has no
// entry for AppContainers, so `> NUL` would be denied inside the container
// without it. The change is on a kernel object and lasts until reboot, so it
// is applied again by every Agent process; it adds an ACE for sid only.
func GrantNullDevice(sid *windows.SID) error {
	nullDeviceMu.Lock()
	defer nullDeviceMu.Unlock()
	if nullDeviceGranted[sid.String()] {
		return nil
	}
	const readControl, writeDAC = 0x20000, 0x40000
	namePtr, err := windows.UTF16PtrFromString(`\\.\NUL`)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(namePtr, readControl|writeDAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return fmt.Errorf("open the null device: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := addObjectACE(h, windows.SE_KERNEL_OBJECT, sid, fileGenericRead|fileGenericWrite); err != nil {
		return fmt.Errorf("null device: %w", err)
	}
	nullDeviceGranted[sid.String()] = true
	return nil
}

// RestrictProfileStorage turns the profile SID's access to the AC folder that
// Windows creates under the account's LocalAppData\Packages\<profile> from
// full control into read-only. That folder backs the forced TEMP/TMP of an
// AppContainer process and is persistent, so leaving it writable would be a
// second writable place besides the per-call scratch directory. It stays
// readable because PowerShell reports an error on every start when TEMP is not
// even visible.
func RestrictProfileStorage(profile *AppContainerProfile) error {
	sidPtr, err := windows.UTF16PtrFromString(profile.SID.String())
	if err != nil {
		return err
	}
	var folder *uint16
	hr, _, _ := procGetFolderPath.Call(uintptr(unsafe.Pointer(sidPtr)), uintptr(unsafe.Pointer(&folder)))
	if hr != 0 {
		return fmt.Errorf("GetAppContainerFolderPath %q: HRESULT 0x%08x", profile.Name, uint32(hr))
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(folder)))
	// The API returns the AC folder itself.
	acDir := windows.UTF16PtrToString(folder)
	if _, err := os.Stat(acDir); err != nil {
		return fmt.Errorf("AppContainer storage folder: %w", err)
	}
	if err := RevokePathAccess(acDir, profile.SID); err != nil {
		return err
	}
	return GrantPathAccess(acDir, profile.SID, ReadAccessMask, true)
}

func addWindowObjectACE(h windows.Handle, sid *windows.SID, mask uint32) error {
	return addObjectACE(h, windows.SE_WINDOW_OBJECT, sid, mask)
}

func addObjectACE(h windows.Handle, objectType windows.SE_OBJECT_TYPE, sid *windows.SID, mask uint32) error {
	sd, err := windows.GetSecurityInfo(h, objectType, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read DACL: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("read DACL: %w", err)
	}
	if dacl == nil {
		return errNullDACL
	}
	if hasAllowACE(dacl, sid, mask, 0) {
		return nil
	}
	merged, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.ACCESS_MASK(mask),
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee:           trusteeForSID(sid),
	}}, dacl)
	if err != nil {
		return fmt.Errorf("build DACL: %w", err)
	}
	if err := windows.SetSecurityInfo(h, objectType, windows.DACL_SECURITY_INFORMATION, nil, nil, merged, nil); err != nil {
		return fmt.Errorf("set DACL: %w", err)
	}
	return nil
}
