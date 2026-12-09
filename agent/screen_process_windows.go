//go:build windows

package agent

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

func ownUserSID() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("read the Agent's token user: %w", err)
	}
	return user.User.Sid, nil
}

// processSessionAndOwner reports the session and the token user of pid.
func processSessionAndOwner(pid uint32) (uint32, *windows.SID, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, nil, fmt.Errorf("OpenProcess %d: %w", pid, err)
	}
	defer windows.CloseHandle(process)
	var session uint32
	if err := windows.ProcessIdToSessionId(pid, &session); err != nil {
		return 0, nil, fmt.Errorf("ProcessIdToSessionId %d: %w", pid, err)
	}
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return 0, nil, fmt.Errorf("OpenProcessToken %d: %w", pid, err)
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return 0, nil, fmt.Errorf("read the token user of process %d: %w", pid, err)
	}
	return session, user.User.Sid, nil
}

// StopScreenHelpers terminates the calling user's other processes that run
// exe. A resident helper keeps its image open, which would block replacing
// the installed binary.
func StopScreenHelpers(exe string) error {
	self, err := ownUserSID()
	if err != nil {
		return err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer windows.CloseHandle(snapshot)

	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	var errs []error
	for next := windows.Process32First(snapshot, &entry); next == nil; next = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID == windows.GetCurrentProcessId() {
			continue
		}
		if err := terminateIfRunning(entry.ProcessID, exe, self); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// terminateIfRunning ends pid when it is a process of owner running exe. A
// process that cannot be opened (another account's, or already gone) is not
// one of ours and is skipped.
func terminateIfRunning(pid uint32, exe string, owner *windows.SID) error {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(process)

	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(process, 0, &buf[0], &size); err != nil {
		return nil
	}
	if !sameExecutable(windows.UTF16ToString(buf[:size]), exe) {
		return nil
	}
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return nil
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil || !user.User.Sid.Equals(owner) {
		return nil
	}
	if err := windows.TerminateProcess(process, 1); err != nil {
		return fmt.Errorf("terminate the screen capture helper (pid %d): %w", pid, err)
	}
	return nil
}
