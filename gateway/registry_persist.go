package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

type registryFile struct {
	Devices []KnownDevice `json:"devices"`
}

// persister writes the known-device list to one JSON file. Each snapshot
// carries a sequence number so a write that lost the race against a newer
// one is skipped: the file always ends up reflecting the latest event
// without the registry mutex being held during file I/O.
type persister struct {
	path      string
	writeFile func(path string, data []byte) error

	seq       uint64 // guarded by Registry.mu
	fileMu    sync.Mutex
	writtenAt uint64 // guarded by fileMu
}

// NewPersistentRegistry loads path (a missing file is an empty registry)
// and saves after every connect, disconnect and update status change. A file that exists but
// cannot be parsed is an error; it is never repaired or overwritten.
func NewPersistentRegistry(path string) (*Registry, error) {
	r := NewRegistry()
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		var f registryFile
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, fmt.Errorf("device registry %s: invalid JSON: %w", path, err)
		}
		for i := range f.Devices {
			d := f.Devices[i]
			if d.DeviceID == "" {
				return nil, fmt.Errorf("device registry %s: entry %d has an empty device_id", path, i)
			}
			d.Capabilities = d.Capabilities.Sanitized()
			if d.Update != nil {
				u := d.Update.Sanitized()
				d.Update = &u
			}
			if d.Probes != nil {
				p := d.Probes.Sanitized()
				if p.IsEmpty() {
					d.Probes = nil
				} else {
					d.Probes = &p
				}
			}
			r.known[d.DeviceID] = &d
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("device registry %s: %w", path, err)
	}

	r.persist = &persister{path: path, writeFile: writeFileAtomic}
	// An initial save surfaces an unwritable location now, not at the first connect.
	body, err := r.marshalLocked()
	if err != nil {
		return nil, fmt.Errorf("device registry %s: %w", path, err)
	}
	if err := r.persist.writeFile(path, body); err != nil {
		return nil, fmt.Errorf("device registry %s: %w", path, err)
	}
	log.Printf("gateway: device registry %s loaded (%d known devices)", path, len(r.known))
	return r, nil
}

func (r *Registry) marshalLocked() ([]byte, error) {
	devices := make([]KnownDevice, 0, len(r.known))
	for _, k := range r.known {
		devices = append(devices, *k)
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].DeviceID < devices[j].DeviceID })
	return json.Marshal(registryFile{Devices: devices})
}

// snapshotLocked serializes the current state while r.mu is held and
// returns the function that writes it; call that function after releasing
// r.mu. It is a no-op for a memory-only registry.
func (r *Registry) snapshotLocked() func() {
	p := r.persist
	if p == nil {
		return func() {}
	}
	body, err := r.marshalLocked()
	if err != nil {
		log.Printf("gateway: device registry %s: marshal failed: %v", p.path, err)
		return func() {}
	}
	p.seq++
	seq := p.seq
	return func() {
		p.fileMu.Lock()
		defer p.fileMu.Unlock()
		if seq <= p.writtenAt {
			return
		}
		if err := p.writeFile(p.path, body); err != nil {
			log.Printf("gateway: device registry %s: write failed: %v", p.path, err)
			return
		}
		p.writtenAt = seq
	}
}

// writeFileAtomic replaces path via a same-directory temp file so a crash
// mid-write never leaves a truncated registry behind. os.CreateTemp makes
// the file owner-only (0600), which is the mode the registry file needs.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".devices-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}
