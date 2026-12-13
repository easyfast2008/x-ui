package xuifeatures

import (
	"encoding/json"
	"os"
)

const ControlEnv = "XUI_CONTROL_FD"

// Policy changes travel only over a socket inherited from the panel. No
// listener, path or TCP port is exposed. IDs use the spelling in config.json.
type Policy struct {
	Inbound  string
	ID       string
	Limit    int
	Disabled bool
	Epoch    int64
}

func (m *Manager) apply(changes []Policy) bool {
	for _, change := range changes {
		if m.byConfig[accountKey{change.Inbound, change.ID}] == nil || change.Limit < 0 {
			return false
		}
	}
	for _, change := range changes {
		state := m.byConfig[accountKey{change.Inbound, change.ID}]
		state.mu.Lock()
		if change.Epoch != state.epoch || change.Disabled || change.Limit != state.limit {
			// A new limit starts with a clean admission order for this account.
			for _, leases := range state.slots {
				for lease := range leases {
					lease.removeLocked(true)
				}
			}
		}
		state.epoch = change.Epoch
		state.disabled = change.Disabled
		state.limit = change.Limit
		state.mu.Unlock()
	}
	return true
}

func (m *Manager) serveControl(file *os.File) {
	defer file.Close()
	in, out := json.NewDecoder(file), json.NewEncoder(file)
	for {
		var changes []Policy
		if in.Decode(&changes) != nil || out.Encode(m.apply(changes)) != nil {
			return
		}
	}
}
