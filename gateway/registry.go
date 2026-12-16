package gateway

import (
	"log"
	"sort"
	"sync"
	"time"

	"command-relay-mcp/internal/proto"
)

type DeviceInfo struct {
	DeviceID     string
	OS           string
	Arch         string
	AgentVersion string
	Capabilities proto.Capabilities
	// Update is the last auto-update status the Agent reported; nil when it
	// never reported one (an Agent that predates the feature).
	Update *proto.UpdateStatus
	// Probes is the last set of measured probes the Agent reported; nil when
	// it reported none.
	Probes    *proto.Probes
	Connected bool
	// LastSeenAt is the last connect or disconnect time.
	LastSeenAt time.Time
}

// KnownDevice is what the Gateway remembers about a device after it has
// connected. It never holds the device secret.
type KnownDevice struct {
	DeviceID     string              `json:"device_id"`
	OS           string              `json:"os"`
	Arch         string              `json:"arch"`
	AgentVersion string              `json:"agent_version"`
	Capabilities proto.Capabilities  `json:"capabilities"`
	Update       *proto.UpdateStatus `json:"update,omitempty"`
	Probes       *proto.Probes       `json:"probes,omitempty"`
	LastSeenAt   time.Time           `json:"last_seen_at"`
}

// Registry tracks online Agents and remembers every device that has
// connected until it deregisters. Memory-only unless built with NewPersistentRegistry.
type Registry struct {
	mu      sync.Mutex
	conns   map[string]*AgentConn
	known   map[string]*KnownDevice
	now     func() time.Time
	persist *persister

	startedAt time.Time
}

func NewRegistry() *Registry {
	r := &Registry{conns: make(map[string]*AgentConn), known: make(map[string]*KnownDevice), now: time.Now}
	r.startedAt = r.now()
	return r
}

// StartedAt is the time the Registry was created, i.e. the Gateway start.
func (r *Registry) StartedAt() time.Time { return r.startedAt }

// Register replaces any existing connection for the same device_id,
// closing the old one (the new connection wins).
func (r *Registry) Register(c *AgentConn) {
	r.mu.Lock()
	old, existed := r.conns[c.deviceID]
	r.conns[c.deviceID] = c
	r.known[c.deviceID] = &KnownDevice{
		DeviceID: c.deviceID, OS: c.os, Arch: c.arch, AgentVersion: c.agentVersion,
		Capabilities: c.capabilities, Update: c.update, Probes: c.probes, LastSeenAt: r.now(),
	}
	save := r.snapshotLocked()
	r.mu.Unlock()
	if existed {
		old.Close()
	}
	save()
}

// SetUpdateStatus records an auto-update status pushed by c. It is ignored
// unless c is still the connection registered for its device, so a status
// from a superseded connection cannot overwrite the new one's.
func (r *Registry) SetUpdateStatus(c *AgentConn, st proto.UpdateStatus) {
	clean := st.Sanitized()
	if clean.State != st.State {
		log.Printf("gateway: device %q reported unrecognized update state %q", c.deviceID, st.State)
	}
	r.mu.Lock()
	if r.conns[c.deviceID] != c {
		r.mu.Unlock()
		return
	}
	r.known[c.deviceID].Update = &clean
	save := r.snapshotLocked()
	r.mu.Unlock()
	save()
}

// SetProbes records the probes pushed by c, with the same superseded-connection
// rule as SetUpdateStatus. A frame with no probe left after sanitizing clears
// the stored value.
func (r *Registry) SetProbes(c *AgentConn, p proto.Probes) {
	clean := p.Sanitized()
	r.mu.Lock()
	if r.conns[c.deviceID] != c {
		r.mu.Unlock()
		return
	}
	if clean.IsEmpty() {
		r.known[c.deviceID].Probes = nil
	} else {
		r.known[c.deviceID].Probes = &clean
	}
	save := r.snapshotLocked()
	r.mu.Unlock()
	save()
}

// Deregister forgets the device of c entirely, so it no longer appears in
// List and the persisted file drops it. It applies only when deviceID is the
// device c authenticated as and c is still the connection registered for it,
// so one Agent can neither forget another device nor act from a superseded
// session. It reports whether the device was removed; the caller closes c.
func (r *Registry) Deregister(c *AgentConn, deviceID string) bool {
	r.mu.Lock()
	if deviceID != c.deviceID || r.conns[c.deviceID] != c {
		r.mu.Unlock()
		return false
	}
	delete(r.conns, c.deviceID)
	delete(r.known, c.deviceID)
	save := r.snapshotLocked()
	r.mu.Unlock()
	save()
	log.Printf("gateway: device %q deregistered", c.deviceID)
	return true
}

// Unregister removes c from the registry, but only if c is still the
// connection currently registered for its device_id. This identity
// check matters on reconnect. Register's own old.Close() makes the OLD
// connection's readLoop return and its deferred Unregister(old) fire.
// Without the check, that would unconditionally delete the device_id
// even though Register had already replaced it with the new
// connection, evicting a live connection — the new connection must be
// the one the registry keeps serving.
func (r *Registry) Unregister(c *AgentConn) {
	r.mu.Lock()
	if r.conns[c.deviceID] != c {
		r.mu.Unlock()
		return
	}
	delete(r.conns, c.deviceID)
	r.markSeenLocked(c.deviceID)
	save := r.snapshotLocked()
	r.mu.Unlock()
	save()
}

func (r *Registry) Get(deviceID string) (*AgentConn, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.conns[deviceID]
	return c, ok
}

// CloseAll closes every registered Agent connection. Call it on Gateway
// shutdown: http.Server.Close/Shutdown does not know about hijacked
// WebSocket connections, so without this an Agent's read would simply
// hang instead of erroring and triggering its reconnect backoff.
func (r *Registry) CloseAll() {
	r.mu.Lock()
	conns := make([]*AgentConn, 0, len(r.conns))
	for id, c := range r.conns {
		conns = append(conns, c)
		r.markSeenLocked(id)
	}
	r.conns = make(map[string]*AgentConn)
	save := r.snapshotLocked()
	r.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
	save()
}

// List returns every known device sorted by device_id.
func (r *Registry) List() []DeviceInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]DeviceInfo, 0, len(r.known))
	for id, k := range r.known {
		_, connected := r.conns[id]
		info := DeviceInfo{
			DeviceID: id, OS: k.OS, Arch: k.Arch, AgentVersion: k.AgentVersion,
			Capabilities: k.Capabilities, Connected: connected, LastSeenAt: k.LastSeenAt,
		}
		if k.Update != nil {
			u := *k.Update
			info.Update = &u
		}
		if k.Probes != nil {
			p := *k.Probes
			info.Probes = &p
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeviceID < out[j].DeviceID })
	return out
}

func (r *Registry) markSeenLocked(deviceID string) {
	if k, ok := r.known[deviceID]; ok {
		k.LastSeenAt = r.now()
	}
}
