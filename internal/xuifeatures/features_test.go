package xuifeatures

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testManager(t *testing.T, data string, proxies string) *Manager {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := Load(path, func(s string) (string, error) { return s, nil }, proxies)
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

const exampleConfig = `{"inbounds":[{"tag":"vmess-in","protocol":"vmess","settings":{"clients":[{"id":"one","limitIp":1},{"id":"two","limitIp":1},{"id":"unlimited","limitIp":0}]}},{"tag":"vless-in","protocol":"vless","settings":{"clients":[{"id":"one","limitIp":1}]}}]}`

func TestAccountHandoffIsScopedAndAtomic(t *testing.T) {
	m := testManager(t, exampleConfig, "")
	first := netip.MustParseAddr("198.51.100.40")
	second := netip.MustParseAddr("2001:db8::40")
	admit := func(id string, addr netip.Addr) (*Lease, error) {
		_, lease, err := m.Authorized("vmess-in", id, id, addr, 0, nil)
		return lease, err
	}
	l1, err := admit("one", first)
	if err != nil {
		t.Fatal(err)
	}
	l2, err := admit("one", netip.MustParseAddr("::ffff:198.51.100.40"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := admit("two", second)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	_, otherInbound, err := m.Authorized("vless-in", "one", "one", second, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer otherInbound.Release()
	if lease, err := admit("unlimited", second); err != nil || lease == nil || lease.timeout != 0 {
		t.Fatalf("unlimited account: lease=%v error=%v", lease, err)
	}
	l1.Release()
	l1.Release()
	if _, err := admit("one", second); err == nil {
		t.Fatal("released a slot that still had a live session")
	}
	l2.Release()

	var attempts sync.WaitGroup
	var successes atomic.Int32
	for i := 1; i <= 30; i++ {
		attempts.Add(1)
		go func(octet byte) {
			defer attempts.Done()
			if _, err := admit("one", netip.AddrFrom4([4]byte{192, 0, 2, octet})); err == nil {
				successes.Add(1)
			}
		}(byte(i))
	}
	attempts.Wait()
	if actual := successes.Load(); actual != 1 {
		t.Fatalf("admitted %d competing addresses, want 1", actual)
	}
}

func TestExpiredLeaseIsRevokedBeforeAdmission(t *testing.T) {
	m := testManager(t, exampleConfig, "")
	oldIP := netip.MustParseAddr("192.0.2.1")
	newIP := netip.MustParseAddr("192.0.2.2")
	var revocations int
	_, old, err := m.Authorized("vmess-in", "one", "account", oldIP, time.Minute, func() { revocations++ })
	if err != nil {
		t.Fatal(err)
	}
	old.owner.mu.Lock()
	old.deadline = time.Now().Add(time.Second)
	originalDeadline := old.deadline
	old.owner.mu.Unlock()
	old.Touch()
	if !old.deadline.After(originalDeadline) {
		t.Fatal("client activity did not renew deadline")
	}
	old.owner.mu.Lock()
	old.deadline = time.Now().Add(-time.Second)
	old.owner.mu.Unlock()
	old.Touch()
	_, next, err := m.Authorized("vmess-in", "one", "account", newIP, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Release()
	old.Release()
	if revocations != 1 {
		t.Fatalf("revoked old transport %d times", revocations)
	}
	if _, _, err := m.Authorized("vmess-in", "one", "account", oldIP, time.Minute, nil); err == nil {
		t.Fatal("cleanup of old lease released the new session")
	}
}

func TestForwardedSourceRequiresTrustedPeer(t *testing.T) {
	m := testManager(t, exampleConfig, "192.0.2.10/32,2001:db8::10/128")
	peer := func(ip string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: 35000} }
	untrusted := m.Source(peer("198.51.100.7"), []string{"203.0.113.8"})
	if untrusted.String() != "198.51.100.7" {
		t.Fatalf("accepted untrusted forwarded address: %s", untrusted)
	}
	trusted := m.Source(peer("192.0.2.10"), []string{"203.0.113.8, 198.51.100.7, 2001:db8::10"})
	if trusted.String() != "198.51.100.7" {
		t.Fatalf("did not stop at nearest untrusted hop: %s", trusted)
	}
}

func TestAuditFlushQueryAndRetention(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 12, 9, 23, 0, 0, time.UTC)
	recent := now.Add(-time.Hour)
	old := now.Add(-Retention - time.Hour)
	ev := Event{Time: recent, Client: Client{Ref: "client"}, Kind: "dial", Destination: "192.0.2.42",
		DestinationPort: 22, Local: "192.0.2.1:41234", Remote: "192.0.2.42:22"}
	s := auditSegment{dir: dir, runID: "test"}
	if err := s.append(recent.Format(bucketFormat), []Event{ev}); err != nil {
		t.Fatal(err)
	}
	ev.Time = recent.Add(time.Second)
	if err := s.append(recent.Format(bucketFormat), []Event{ev}); err != nil {
		t.Fatal(err)
	}
	ev.Time = old
	if err := s.append(old.Format(bucketFormat), []Event{ev}); err != nil {
		t.Fatal(err)
	}
	s.close()
	if err := os.WriteFile(filepath.Join(dir, "snapshot.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := pruneSegments(dir, now); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 {
		t.Fatalf("expected one segment and unrelated file: %v, %v", files, err)
	}
	var out bytes.Buffer
	filter := Filter{From: recent.Add(-time.Second), Until: now, Client: "client", Destination: "192.0.2.42",
		DestinationPort: 22, LocalPort: 41234}
	if err := Query(dir, filter, &out); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&out)
	for i := 0; i < 2; i++ {
		var got Event
		if err := decoder.Decode(&got); err != nil {
			t.Fatal(err)
		}
		if got.Client.Ref != "client" || got.DestinationPort != 22 {
			t.Fatalf("unexpected event: %+v", got)
		}
	}
	var extra Event
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("expected two events, got %+v and %v", extra, err)
	}
}

func TestLivePolicyRevokesOnlyTheTarget(t *testing.T) {
	m := testManager(t, exampleConfig, "")
	addr := netip.MustParseAddr("203.0.113.1")
	var revoked atomic.Int32
	_, held, err := m.Authorized("vmess-in", "unlimited", "first", addr, time.Minute, func() { revoked.Add(1) })
	if err != nil || held == nil || held.timeout != 0 {
		t.Fatal(err)
	}
	defer held.Release()
	_, sibling, err := m.Authorized("vmess-in", "two", "second", addr, 0, func() { t.Error("wrong account revoked") })
	if err != nil {
		t.Fatal(err)
	}
	defer sibling.Release()
	change := Policy{Inbound: "vmess-in", ID: "unlimited", Disabled: true}
	if m.apply([]Policy{change, {Inbound: "invalid", ID: "unknown"}}) || revoked.Load() != 0 {
		t.Fatal("partially applied invalid request")
	}
	if !m.apply([]Policy{change}) || revoked.Load() != 1 {
		t.Fatal("unlimited client remained active")
	}
	if _, _, err := m.Authorized("vmess-in", "unlimited", "first", addr, 0, nil); err == nil {
		t.Fatal("suspended client admitted")
	}
	change.Disabled = false
	change.Limit = 1
	if !m.apply([]Policy{change}) {
		t.Fatal("enable failed")
	}
	_, next, err := m.Authorized("vmess-in", "unlimited", "first", addr, time.Minute, nil)
	if err != nil || next == nil || next.timeout == 0 {
		t.Fatal(err)
	}
	defer next.Release()
	if _, _, err := m.Authorized("vmess-in", "unlimited", "first", netip.MustParseAddr("203.0.113.2"), 0, nil); err == nil {
		t.Fatal("new limit ignored")
	}
}
