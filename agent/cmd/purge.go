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

// deregisterDevice asks every configured Gateway to forget the device
// described by the stored service settings. It never fails the uninstall: a
// missing setting or a failed call prints a warning, because the Gateway record
// is the only thing that can then remain.
func deregisterDevice(settings map[string]string, out, errOut io.Writer) {
	warn := func(gateway, reason string) {
		fmt.Fprintf(errOut, "warning: could not remove the device from the Gateway%s (%s); the Gateway may keep listing it as an offline device\n", gateway, reason)
	}
	for _, key := range requiredServiceEnvKeys {
		if settings[key] == "" {
			warn("", key+" is not stored for the installed service")
			return
		}
	}
	gateways := agent.Config{
		DeviceID: settings["DEVICE_ID"], DeviceSecret: settings["DEVICE_SECRET"], GatewayURL: settings["GATEWAY_URL"],
		DeviceSecret2: settings["DEVICE_SECRET_2"], GatewayURL2: settings["GATEWAY_URL_2"], AgentVersion: version.Version,
	}.Gateways()
	for _, cfg := range gateways {
		// The URL tells the lines apart only when there is more than one.
		name := ""
		if len(gateways) > 1 {
			name = " " + cfg.RedactedGatewayURL()
		}
		ctx, cancel := context.WithTimeout(context.Background(), agent.DeregisterTimeout)
		err := deregisterFromGateway(ctx, cfg)
		cancel()
		if err != nil {
			warn(name, err.Error())
			continue
		}
		fmt.Fprintf(out, "removed the device from the Gateway%s\n", name)
	}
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
