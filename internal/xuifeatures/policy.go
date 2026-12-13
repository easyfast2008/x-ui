package xuifeatures

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	ConfigEnv     = "XUI_FEATURES_CONFIG"
	AuditEnv      = "XUI_AUDIT_DIR"
	ProxiesEnv    = "XUI_TRUSTED_PROXIES"
	Marker        = "x-ui connection policy and audit v3"
	SilentTimeout = 60 * time.Second
	Heartbeat     = 20 * time.Second
)

type accountKey struct {
	inbound string
	id      string
}

type account struct {
	limit    int
	disabled bool
	epoch    int64
	mu       sync.Mutex
	slots    map[netip.Addr]map[*Lease]struct{}
}

type Manager struct {
	accounts map[accountKey]*account
	byConfig map[accountKey]*account
	proxies  []netip.Prefix
	audit    *Recorder
}

// Current is set once, before the core starts accepting traffic.
var Current *Manager

type Client struct {
	Ref     string `json:"client_ref"`
	Email   string `json:"client_email,omitempty"`
	Inbound string `json:"inbound"`
	Source  string `json:"source_ip,omitempty"`
}

type Lease struct {
	owner    *account
	source   netip.Addr
	email    string
	timeout  time.Duration
	deadline time.Time
	revoke   func()
	timer    *time.Timer
	released bool
}

type Snapshot struct {
	PID     int                 `json:"pid"`
	Clients map[string][]string `json:"clients"`
}

func Load(path string, canonical func(string) (string, error), trustedProxies string) (*Manager, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var config struct {
		Inbounds []struct {
			Tag      string
			Protocol string
			Settings struct {
				Clients []struct {
					ID       string
					Limit    int   `json:"limitIp"`
					Disabled bool  `json:"xuiDisabled"`
					Epoch    int64 `json:"xuiEpoch"`
				}
			}
		}
	}
	if err := json.NewDecoder(file).Decode(&config); err != nil {
		return nil, fmt.Errorf("decode managed Xray configuration: %w", err)
	}

	m := &Manager{accounts: make(map[accountKey]*account), byConfig: make(map[accountKey]*account)}
	if trustedProxies != "" {
		for _, raw := range strings.Split(trustedProxies, ",") {
			prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
			if err != nil || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
				return nil, fmt.Errorf("invalid trusted proxy CIDR %q", raw)
			}
			m.proxies = append(m.proxies, prefix.Masked())
		}
	}
	for _, inbound := range config.Inbounds {
		if inbound.Protocol != "vmess" && inbound.Protocol != "vless" {
			continue
		}
		for _, client := range inbound.Settings.Clients {
			if client.Limit < 0 {
				return nil, fmt.Errorf("negative IP limit in inbound %q", inbound.Tag)
			}
			id, err := canonical(client.ID)
			if err != nil {
				return nil, fmt.Errorf("invalid client ID in inbound %q", inbound.Tag)
			}
			key := accountKey{inbound.Tag, id}
			if _, duplicate := m.accounts[key]; duplicate {
				return nil, fmt.Errorf("duplicate client ID in inbound %q", inbound.Tag)
			}
			state := &account{limit: client.Limit, disabled: client.Disabled, epoch: client.Epoch, slots: make(map[netip.Addr]map[*Lease]struct{})}
			m.accounts[key] = state
			m.byConfig[accountKey{inbound.Tag, client.ID}] = state
		}
	}
	return m, nil
}

func ParseAddr(addr net.Addr) netip.Addr {
	if addr == nil {
		return netip.Addr{}
	}
	if address, err := netip.ParseAddrPort(addr.String()); err == nil {
		return normalize(address.Addr())
	}
	ip, _ := netip.ParseAddr(addr.String())
	return normalize(ip)
}

func normalize(ip netip.Addr) netip.Addr {
	return ip.Unmap().WithZone("")
}

func (m *Manager) Source(addr net.Addr, forwarded []string) netip.Addr {
	source := ParseAddr(addr)
	if m == nil {
		return source
	}
	for i := len(forwarded) - 1; i >= 0; i-- {
		hops := strings.Split(forwarded[i], ",")
		for j := len(hops) - 1; j >= 0; j-- {
			trusted := false
			for _, prefix := range m.proxies {
				if prefix.Contains(source) {
					trusted = true
					break
				}
			}
			if !trusted {
				return source
			}
			next, err := netip.ParseAddr(strings.TrimSpace(hops[j]))
			if err != nil {
				return netip.Addr{}
			}
			source = normalize(next)
		}
	}
	return source
}

func (m *Manager) Authorized(inbound, id, email string, source netip.Addr, timeout time.Duration, revoke func()) (Client, *Lease, error) {
	source = normalize(source)
	sum := sha256.Sum256([]byte("x-ui client reference\x00" + inbound + "\x00" + id))
	client := Client{Ref: hex.EncodeToString(sum[:12]), Email: email, Inbound: inbound}
	if source.IsValid() {
		client.Source = source.String()
	}
	state := m.accounts[accountKey{inbound, id}]
	if state == nil {
		return client, nil, nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.disabled {
		return client, nil, fmt.Errorf("account disabled")
	}
	if state.limit == 0 {
		// Track the transport for targeted suspension, without imposing an idle timeout.
		timeout = 0
	} else if !source.IsValid() {
		return client, nil, fmt.Errorf("cannot determine source IP")
	}

	now := time.Now()
	leases := state.slots[source]
	if leases == nil {
		if state.limit > 0 && len(state.slots) >= state.limit {
			for _, current := range state.slots {
				for lease := range current {
					if lease.timeout > 0 && !now.Before(lease.deadline) {
						lease.removeLocked(true)
					}
				}
			}
			if len(state.slots) >= state.limit {
				return client, nil, fmt.Errorf("account IP limit reached")
			}
		}
		leases = make(map[*Lease]struct{})
		state.slots[source] = leases
	}
	lease := &Lease{owner: state, source: source, email: email, timeout: timeout, revoke: revoke}
	leases[lease] = struct{}{}
	if timeout > 0 {
		lease.deadline = now.Add(timeout)
		lease.timer = time.AfterFunc(timeout, lease.expire)
	}
	return client, lease, nil
}

// Touch records authenticated data or a matching Pong for this session.
func (l *Lease) Touch() {
	l.owner.mu.Lock()
	defer l.owner.mu.Unlock()
	now := time.Now()
	if !l.released && l.timeout > 0 && now.Before(l.deadline) {
		l.deadline = now.Add(l.timeout)
	}
}

func (l *Lease) expire() {
	l.owner.mu.Lock()
	defer l.owner.mu.Unlock()
	if l.released {
		return
	}
	if remaining := time.Until(l.deadline); remaining > 0 {
		l.timer.Reset(remaining)
		return
	}
	l.removeLocked(true)
}

func (l *Lease) Release() {
	l.owner.mu.Lock()
	defer l.owner.mu.Unlock()
	if !l.released {
		l.removeLocked(false)
	}
}

func (l *Lease) removeLocked(expired bool) {
	l.released = true
	if l.timer != nil {
		l.timer.Stop()
	}
	if expired && l.revoke != nil {
		l.revoke()
	}
	leases := l.owner.slots[l.source]
	delete(leases, l)
	if len(leases) == 0 {
		delete(l.owner.slots, l.source)
	}
}

func (m *Manager) Active() Snapshot {
	snapshot := Snapshot{PID: os.Getpid(), Clients: make(map[string][]string)}
	byEmail := make(map[string]map[string]struct{})
	for _, state := range m.accounts {
		state.mu.Lock()
		for ip, leases := range state.slots {
			if !ip.IsValid() {
				continue
			}
			for lease := range leases {
				if lease.email == "" {
					continue
				}
				if byEmail[lease.email] == nil {
					byEmail[lease.email] = make(map[string]struct{})
				}
				byEmail[lease.email][ip.String()] = struct{}{}
			}
		}
		state.mu.Unlock()
	}
	for email, ips := range byEmail {
		for ip := range ips {
			snapshot.Clients[email] = append(snapshot.Clients[email], ip)
		}
		sort.Strings(snapshot.Clients[email])
	}
	return snapshot
}
