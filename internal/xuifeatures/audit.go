package xuifeatures

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const Retention = 30 * 24 * time.Hour
const bucketFormat = "20060102T15Z"
const snapshotName = "active-ips.json"

type Event struct {
	Time time.Time `json:"time"`
	Client
	Flow            string `json:"flow"`
	Kind            string `json:"kind"`
	Outbound        string `json:"outbound"`
	Network         string `json:"network"`
	Destination     string `json:"destination"`
	DestinationPort int    `json:"destination_port"`
	Local           string `json:"local_socket,omitempty"`
	Remote          string `json:"remote_socket,omitempty"`
	Result          string `json:"result,omitempty"`
}

type clientKey struct{}
type flowKey struct{}

func WithClient(ctx context.Context, client Client) context.Context {
	return context.WithValue(ctx, clientKey{}, client)
}

// WithoutClient prevents attribution of a shared outbound mux socket to one account.
func WithoutClient(ctx context.Context) context.Context {
	return WithClient(ctx, Client{})
}

func BeginFlow(ctx context.Context, outbound, network, destination string, port int) context.Context {
	client, _ := ctx.Value(clientKey{}).(Client)
	if Current == nil || Current.audit == nil || client.Ref == "" {
		return ctx
	}
	flow, _ := ctx.Value(flowKey{}).(string)
	if flow == "" {
		flow = fmt.Sprintf("%s-%x", Current.audit.runID, Current.audit.flowID.Add(1))
		ctx = context.WithValue(ctx, flowKey{}, flow)
	}
	Current.audit.add(Event{Time: time.Now().UTC(), Client: client, Flow: flow, Kind: "route",
		Outbound: outbound, Network: network, Destination: destination, DestinationPort: port})
	return ctx
}

func RecordDial(ctx context.Context, outbound, network, destination string, port int, conn net.Conn, dialErr error) {
	client, _ := ctx.Value(clientKey{}).(Client)
	flow, _ := ctx.Value(flowKey{}).(string)
	if Current == nil || Current.audit == nil || client.Ref == "" || flow == "" {
		return
	}
	event := Event{Time: time.Now().UTC(), Client: client, Flow: flow, Kind: "dial",
		Outbound: outbound, Network: network, Destination: destination, DestinationPort: port, Result: "connected"}
	if dialErr != nil {
		event.Result = "failed"
	} else if conn != nil {
		if addr := conn.LocalAddr(); addr != nil {
			event.Local = addr.String()
		}
		if addr := conn.RemoteAddr(); addr != nil {
			event.Remote = addr.String()
		}
	}
	Current.audit.add(event)
}

type Recorder struct {
	dir     string
	runID   string
	flowID  atomic.Uint64
	dropped atomic.Uint64
	entries chan Event
	stop    chan struct{}
	done    chan struct{}
	mu      sync.RWMutex
	closed  bool
}

func (m *Manager) StartAudit(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	stat, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !stat.IsDir() || stat.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("audit directory %q must be a private directory", dir)
	}
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}
	r := &Recorder{dir: dir, runID: hex.EncodeToString(token[:]), entries: make(chan Event, 8192),
		stop: make(chan struct{}), done: make(chan struct{})}
	if _, err := r.writeSnapshot(m.Active(), nil); err != nil {
		return err
	}
	m.audit = r
	if os.Getenv(ControlEnv) == "3" {
		go m.serveControl(os.NewFile(3, "panel-control"))
	}
	go r.run(m)
	return nil
}

func (m *Manager) Close() {
	if m == nil || m.audit == nil {
		return
	}
	r := m.audit
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.stop)
	}
	r.mu.Unlock()
	<-r.done
}

func (r *Recorder) add(event Event) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return
	}
	select {
	case r.entries <- event:
	default:
		r.dropped.Add(1)
	}
}

func (r *Recorder) run(m *Manager) {
	defer close(r.done)
	flushClock := time.NewTicker(5 * time.Second)
	snapshotClock := time.NewTicker(2 * time.Second)
	retentionClock := time.NewTicker(time.Minute)
	defer flushClock.Stop()
	defer snapshotClock.Stop()
	defer retentionClock.Stop()

	segment := auditSegment{dir: r.dir, runID: r.runID}
	defer segment.close()
	batch := make([]Event, 0, 512)
	var previousSnapshot []byte
	var flushErr error
	flush := func() {
		for len(batch) != 0 {
			bucket := batch[0].Time.Format(bucketFormat)
			end := 1
			for end < len(batch) && batch[end].Time.Format(bucketFormat) == bucket {
				end++
			}
			if err := segment.append(bucket, batch[:end]); err != nil {
				flushErr = err
				r.dropped.Add(uint64(end))
			}
			batch = batch[end:]
		}
		batch = make([]Event, 0, 512)
	}
	report := func() {
		if count := r.dropped.Swap(0); count > 0 {
			log.Printf("x-ui abuse audit lost %d records (last storage error: %v)", count, flushErr)
		}
		flushErr = nil
	}
	prune := func() {
		if err := pruneSegments(r.dir, time.Now()); err != nil {
			log.Printf("x-ui abuse audit retention: %v", err)
		}
	}
	prune()
	for {
		select {
		case event := <-r.entries:
			batch = append(batch, event)
			if len(batch) == cap(batch) {
				flush()
			}
		case <-flushClock.C:
			flush()
			report()
		case <-retentionClock.C:
			prune()
		case <-snapshotClock.C:
			data, err := r.writeSnapshot(m.Active(), previousSnapshot)
			if err != nil {
				log.Printf("x-ui active IP snapshot: %v", err)
			} else {
				previousSnapshot = data
			}
		case <-r.stop:
			for {
				select {
				case event := <-r.entries:
					batch = append(batch, event)
					if len(batch) == cap(batch) {
						flush()
					}
				default:
					flush()
					report()
					return
				}
			}
		}
	}
}

// Each batch is a complete gzip member. A later process writes a fresh file,
// so a partial member left by a crash cannot hide subsequently logged events.
type auditSegment struct {
	dir    string
	runID  string
	bucket string
	file   *os.File
	index  uint64
}

func (s *auditSegment) append(bucket string, events []Event) error {
	if s.file == nil || s.bucket != bucket {
		s.close()
		s.index++
		name := fmt.Sprintf("%s-%s-%d.jsonl.gz", bucket, s.runID, s.index)
		file, err := os.OpenFile(filepath.Join(s.dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		s.bucket, s.file = bucket, file
	}
	var compressed bytes.Buffer
	zipper, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(zipper)
	for _, event := range events {
		if err := encoder.Encode(event); err != nil {
			return err
		}
	}
	if err := zipper.Close(); err != nil {
		return err
	}
	if _, err := s.file.Write(compressed.Bytes()); err != nil {
		s.close()
		return err
	}
	if err := s.file.Sync(); err != nil {
		s.close()
		return err
	}
	return nil
}

func (s *auditSegment) close() {
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
}

func segmentBucket(name string) (time.Time, bool) {
	prefix, _, found := strings.Cut(name, "-")
	if !found || !strings.HasSuffix(name, ".jsonl.gz") {
		return time.Time{}, false
	}
	bucket, err := time.Parse(bucketFormat, prefix)
	return bucket, err == nil
}

func pruneSegments(dir string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var lastErr error
	cutoff := now.UTC().Add(-Retention)
	for _, entry := range entries {
		bucket, ok := segmentBucket(entry.Name())
		if !ok || !entry.Type().IsRegular() || bucket.Add(time.Hour).After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			lastErr = err
		}
	}
	return lastErr
}

func (r *Recorder) writeSnapshot(snapshot Snapshot, old []byte) ([]byte, error) {
	data, err := json.Marshal(snapshot)
	if err != nil || bytes.Equal(data, old) {
		return data, err
	}
	file, err := os.CreateTemp(r.dir, ".active-ips-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(file.Name(), filepath.Join(r.dir, snapshotName)); err != nil {
		return nil, err
	}
	return data, nil
}

func ReadActive(dir string, pid int, email string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, snapshotName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var snapshot Snapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return nil, err
	}
	if snapshot.PID != pid {
		return nil, nil
	}
	return snapshot.Clients[email], nil
}
