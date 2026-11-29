package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	policyCreateAccount = 0x00000010
	policyLookupNames   = 0x00000800
	serviceLogonRight   = "SeServiceLogonRight"
)

var (
	advapi32                  = windows.NewLazySystemDLL("advapi32.dll")
	procLsaOpenPolicy         = advapi32.NewProc("LsaOpenPolicy")
	procLsaAddAccountRights   = advapi32.NewProc("LsaAddAccountRights")
	procLsaClose              = advapi32.NewProc("LsaClose")
	procLsaNtStatusToWinError = advapi32.NewProc("LsaNtStatusToWinError")
)

// lsaUnicodeString mirrors LSA_UNICODE_STRING; lengths are in bytes.
type lsaUnicodeString struct {
	Length        uint16
	MaximumLength uint16
	Buffer        *uint16
}

// lsaObjectAttributes mirrors LSA_OBJECT_ATTRIBUTES; every field except
// Length must be zero for LsaOpenPolicy on the local machine.
type lsaObjectAttributes struct {
	Length                   uint32
	RootDirectory            windows.Handle
	ObjectName               *lsaUnicodeString
	Attributes               uint32
	SecurityDescriptor       uintptr
	SecurityQualityOfService uintptr
}

func newLSAString(s string) (lsaUnicodeString, error) {
	buf, err := windows.UTF16FromString(s)
	if err != nil {
		return lsaUnicodeString{}, err
	}
	byteLen := uint16((len(buf) - 1) * 2) // without the trailing NUL
	return lsaUnicodeString{Length: byteLen, MaximumLength: byteLen + 2, Buffer: &buf[0]}, nil
}

func lsaError(call string, status uintptr) error {
	code, _, _ := procLsaNtStatusToWinError.Call(status)
	return fmt.Errorf("%s: %w", call, syscall.Errno(code))
}

// grantServiceLogonRight lets account run a service: CreateService does not
// grant "Log on as a service" itself, and a service whose account lacks the
// right fails to start with error 1069.
func grantServiceLogonRight(account string) error {
	sid, _, _, err := windows.LookupSID("", account)
	if err != nil {
		return fmt.Errorf("look up account %q: %w", account, err)
	}
	right, err := newLSAString(serviceLogonRight)
	if err != nil {
		return err
	}

	attrs := lsaObjectAttributes{Length: uint32(unsafe.Sizeof(lsaObjectAttributes{}))}
	var policy windows.Handle
	// LazyProc.Call keeps the pointed-to values alive for the duration of
	// the call, so passing their addresses as uintptr is safe.
	status, _, _ := procLsaOpenPolicy.Call(0, uintptr(unsafe.Pointer(&attrs)), policyCreateAccount|policyLookupNames, uintptr(unsafe.Pointer(&policy)))
	if status != 0 {
		return lsaError("LsaOpenPolicy", status)
	}
	defer procLsaClose.Call(uintptr(policy))

	status, _, _ = procLsaAddAccountRights.Call(uintptr(policy), uintptr(unsafe.Pointer(sid)), uintptr(unsafe.Pointer(&right)), 1)
	if status != 0 {
		return lsaError("LsaAddAccountRights", status)
	}
	return nil
}
