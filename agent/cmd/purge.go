package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/version"
)

// deregisterFromGateway is replaced by tests.
var deregisterFromGateway = agent.Deregister

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// deregisterDevice asks the Gateway to forget the device described by the
// stored service settings. It never fails the uninstall: a missing setting or
// a failed call prints a warning, because the Gateway record is the only thing
// that can then remain.
func deregisterDevice(settings map[string]string, out, errOut io.Writer) {
	warn := func(reason string) {
		fmt.Fprintf(errOut, "warning: could not remove the device from the Gateway (%s); the Gateway may keep listing it as an offline device\n", reason)
	}
	for _, key := range requiredServiceEnvKeys {
		if settings[key] == "" {
			warn(key + " is not stored for the installed service")
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), agent.DeregisterTimeout)
	defer cancel()
	cfg := agent.Config{DeviceID: settings["DEVICE_ID"], DeviceSecret: settings["DEVICE_SECRET"], GatewayURL: settings["GATEWAY_URL"], AgentVersion: version.Version}
	if err := deregisterFromGateway(ctx, cfg); err != nil {
		warn(err.Error())
		return
	}
	fmt.Fprintln(out, "removed the device from the Gateway")
}

// removeTree deletes dir recursively except the file keep, which on Windows
// is the running executable and cannot be deleted. kept reports that keep was
// found and left in place. A missing dir is success; every other failure is
// collected so the caller can report all of them.
func removeTree(dir, keep string) (kept bool, err error) {
	// A symlinked dir is removed as a link: following it would delete the
	// contents of whatever it points at.
	if info, statErr := os.Lstat(dir); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return false, os.Remove(dir)
	}
	var keepInfo os.FileInfo
	if keep != "" {
		keepInfo, _ = os.Stat(keep)
	}
	entries, readErr := os.ReadDir(dir)
	if errors.Is(readErr, os.ErrNotExist) {
		return false, nil
	}
	if readErr != nil {
		return false, readErr
	}
	var errs []error
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			subKept, subErr := removeTree(path, keep)
			kept = kept || subKept
			errs = append(errs, subErr)
			continue
		}
		if info, statErr := os.Lstat(path); keepInfo != nil && statErr == nil && os.SameFile(info, keepInfo) {
			kept = true
			continue
		}
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			errs = append(errs, rmErr)
		}
	}
	if !kept && errors.Join(errs...) == nil {
		if rmErr := os.Remove(dir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			errs = append(errs, rmErr)
		}
	}
	return kept, errors.Join(errs...)
}
