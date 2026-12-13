package service

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"x-ui/database"
	"x-ui/database/model"
	"x-ui/xray"
)

const sampleID = "7e4483fa-71e6-4157-a1b8-bef6d4a9fb08"
const otherID = "35ad8974-0b75-4af6-b240-41967d5b6d02"
const sampleEmail = "a%_x"

var testAccount = ClientRequest{ID: sampleID, Email: sampleEmail}

func newFixture(t *testing.T) (*InboundService, int) {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), "panel.db")); err != nil {
		t.Fatal(err)
	}
	db, _ := database.GetDB().DB()
	t.Cleanup(func() { db.Close() })
	s := &InboundService{}
	in, err := s.AddInbound(&model.Inbound{UserId: 1, Protocol: model.VLESS, Tag: "inbound-8666", Port: 8666, Enable: true, Up: 500, Down: 400,
		Settings: fmt.Sprintf(`{"decryption":"none","opaque":9223372036854775806,"clients":[{"email":"a%%_x","id":"%s","totalGB":500,"limitIp":1,"expiryTime":0,"custom":{"preserve":true}},{"email":"a99xx","id":"%s","totalGB":10,"limitIp":1}]}`, sampleID, otherID)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.addTraffic(nil, []*xray.ClientTraffic{{Email: sampleEmail, Up: 80, Down: 20}, {Email: "a99xx", Down: 12}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DisableInvalidClients(); err != nil {
		t.Fatal(err)
	}
	return s, in.Id
}

func op(n int, v string) ClientRequest {
	r := testAccount
	r.ExpectedVersion = v
	r.RequestID = fmt.Sprintf("c4453980-ae72-4391-88c4-%012d", n)
	return r
}
func (s *InboundService) must(t *testing.T, in int, action string, r ClientRequest) *ClientResult {
	t.Helper()
	result, err := s.Client(1, in, action, r)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return result
}
func expectError(t *testing.T, want string, err error) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("want %q got %v", want, err)
	}
}

func TestRenewalReceiptAndIsolation(t *testing.T) {
	s, id := newFixture(t)
	initial := s.must(t, id, "lookup", testAccount)
	r := op(1, initial.Version)
	total, expiry, limit, reset := int64(100000000000), time.Now().Add(31*24*time.Hour).UnixMilli(), 2, true
	r.Total, r.Expiry, r.LimitIP, r.Reset = &total, &expiry, &limit, &reset
	after := s.must(t, id, "renew", r)
	if after.Traffic.Id != initial.Traffic.Id || after.Traffic.Up != 0 || after.Traffic.Down != 0 || after.Traffic.Total != total || after.Traffic.ExpiryTime != expiry || after.LimitIP != 2 || after.Replayed {
		t.Fatal(after)
	}
	if err := s.addTraffic(nil, []*xray.ClientTraffic{{Email: sampleEmail, Down: 15}}); err != nil {
		t.Fatal(err)
	}
	if replay := s.must(t, id, "renew", r); !replay.Replayed || replay.Version != after.Version || replay.Runtime != "historical" {
		t.Fatal(replay)
	}
	if receipt := s.must(t, id, "operation", op(1, "")); !receipt.Replayed || receipt.Operation != "renew" {
		t.Fatal(receipt)
	}
	limit = 3
	_, err := s.Client(1, id, "renew", r)
	expectError(t, "request_id_conflict", err)
	in, err := s.GetInbound(1, id)
	if err != nil {
		t.Fatal(err)
	}
	if in.Up != 500 || in.Down != 400 || len(in.ClientStats) != 2 || !strings.Contains(in.Settings, "9223372036854775806") || !strings.Contains(in.Settings, `"custom":{"preserve":true}`) {
		t.Fatal(in)
	}
	for _, st := range in.ClientStats {
		if st.Email == "a99xx" && (st.Enable || st.Total != 10 || st.Down != 12) {
			t.Fatal(st)
		}
		if st.Email == sampleEmail && (st.Down != 15 || !st.Enable) {
			t.Fatal(st)
		}
	}
	var saved model.ClientOperation
	if err := database.GetDB().First(&saved).Error; err != nil || strings.Contains(saved.Result, sampleID) {
		t.Fatalf("invalid receipt %v", err)
	}
	if err := database.GetDB().Model(&saved).Update("created_ms", int64(1)).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.PruneReceipts(); err != nil {
		t.Fatal(err)
	}
	_, err = s.Client(1, id, "operation", op(1, ""))
	expectError(t, "operation_not_found", err)
}

func TestSuspensionSurvivesLegacyTrafficAndRenewal(t *testing.T) {
	s, id := newFixture(t)
	current := s.must(t, id, "lookup", testAccount)
	stopped := s.must(t, id, "disable", op(1, current.Version))
	if stopped.Traffic.Enable || !stopped.Traffic.Suspended {
		t.Fatal(stopped)
	}
	if err := s.addTraffic(nil, []*xray.ClientTraffic{{Email: sampleEmail, Down: 10}}); err != nil {
		t.Fatal(err)
	}
	in, err := s.GetInbound(1, id)
	if err != nil {
		t.Fatal(err)
	}
	in.Remark = "legacy"
	if _, err := s.UpdateInbound(in); err != nil {
		t.Fatal(err)
	}
	now := s.must(t, id, "lookup", testAccount)
	if now.Traffic.Enable || now.Reason != "suspended" || now.Traffic.Down != 30 {
		t.Fatal(now)
	}
	r := op(2, now.Version)
	total, expiry, limit, reset := int64(5000), time.Now().Add(time.Hour).UnixMilli(), 1, true
	r.Total, r.Expiry, r.LimitIP, r.Reset = &total, &expiry, &limit, &reset
	_, err = s.Client(1, id, "renew", r)
	expectError(t, "suspended", err)
	if _, err := s.ResetClientTraffic(2, sampleEmail, in.Version); err == nil {
		t.Fatal("cross owner reset")
	}
	if _, err := s.ResetClientTraffic(1, sampleEmail, in.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResetClientTraffic(1, sampleEmail, in.Version); err != StaleInbound {
		t.Fatal("stale reset accepted")
	}
	now = s.must(t, id, "lookup", testAccount)
	if now.Reason != "suspended" || now.Traffic.Down != 0 || now.Traffic.Up != 0 {
		t.Fatal(now)
	}
	if restored := s.must(t, id, "enable", op(3, now.Version)); !restored.Traffic.Enable || restored.Traffic.Suspended {
		t.Fatal(restored)
	}
}

func TestConflictsAndIdentity(t *testing.T) {
	s, id := newFixture(t)
	_, err := s.Client(2, id, "lookup", testAccount)
	expectError(t, "client_not_found", err)
	if err := s.DelInbound(2, id, ""); err == nil {
		t.Fatal("cross owner delete")
	}
	if _, err := s.GetInbound(2, id); err == nil {
		t.Fatal("cross owner get")
	}
	for _, bad := range []ClientRequest{{ID: otherID, Email: sampleEmail}, {ID: sampleID, Email: "A%_x"}} {
		_, err := s.Client(1, id, "lookup", bad)
		expectError(t, "client_not_found", err)
	}
	first := s.must(t, id, "lookup", testAccount)
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := 1; i <= 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.Client(1, id, "disable", op(i, first.Version))
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		} else {
			expectError(t, "stale_version", err)
		}
	}
	if success != 1 {
		t.Fatalf("committed %d writes", success)
	}
	stopped := s.must(t, id, "lookup", testAccount)
	update := op(10, stopped.Version)
	n := int64(100)
	update.Total = &n
	conflict := s.must(t, id, "update", update)
	_, err = s.Client(1, id, "enable", op(11, conflict.Version))
	expectError(t, "ineligible", err)
	cleared := s.must(t, id, "reset-traffic", op(12, conflict.Version))
	if cleared.Reason != "suspended" {
		t.Fatal(cleared)
	}
	s.must(t, id, "enable", op(13, cleared.Version))
}

func TestAtomicRollbackAndCreate(t *testing.T) {
	s, id := newFixture(t)
	before := s.must(t, id, "lookup", testAccount)
	db := database.GetDB()
	if err := db.Exec("CREATE TRIGGER reject_receipt BEFORE INSERT ON client_operations BEGIN SELECT RAISE(ABORT, 'no room'); END").Error; err != nil {
		t.Fatal(err)
	}
	r := op(1, before.Version)
	total := int64(5678)
	r.Total = &total
	if _, err := s.Client(1, id, "update", r); err == nil {
		t.Fatal("write should roll back")
	}
	if after := s.must(t, id, "lookup", testAccount); after.Version != before.Version || after.Traffic.Total != 500 {
		t.Fatal(after)
	}
	if err := db.Exec("DROP TRIGGER reject_receipt").Error; err != nil {
		t.Fatal(err)
	}
	create := op(2, "")
	create.Email, create.ID = "new-account", "b5bc9345-39fb-49f7-892a-70bd7a86b626"
	exp, limit := int64(0), 0
	create.Total, create.Expiry, create.LimitIP = &total, &exp, &limit
	created := s.must(t, id, "create", create)
	if created.Reason != "active" || created.Traffic.Id == 0 || created.Traffic.Total != total {
		t.Fatal(created)
	}
	if !s.must(t, id, "create", create).Replayed {
		t.Fatal("retry wasn't idempotent")
	}
	create.RequestID = op(3, "").RequestID
	_, err := s.Client(1, id, "create", create)
	expectError(t, "client_exists", err)
	in, _ := s.GetInbound(1, id)
	var raw struct {
		Clients []json.RawMessage `json:"clients"`
	}
	if json.Unmarshal([]byte(in.Settings), &raw) != nil || len(raw.Clients) != 3 || len(in.ClientStats) != 3 {
		t.Fatal(in)
	}
}

func TestEligibilityAndInvalidTraffic(t *testing.T) {
	s, id := newFixture(t)
	base := s.must(t, id, "lookup", testAccount)
	update := op(11, base.Version)
	exp := time.Now().Add(-1 * time.Hour).UnixMilli()
	update.Expiry = &exp
	expired := s.must(t, id, "update", update)
	if expired.Reason != "expired" || expired.Traffic.Enable {
		t.Fatal(expired)
	}
	_, err := s.Client(1, id, "enable", op(12, expired.Version))
	expectError(t, "ineligible", err)
	renew := op(13, expired.Version)
	total, expiry, limit, reset := int64(100), time.Now().Add(24*time.Hour).UnixMilli(), 2, false
	renew.Total, renew.Expiry, renew.LimitIP, renew.Reset = &total, &expiry, &limit, &reset
	_, err = s.Client(1, id, "renew", renew)
	expectError(t, "ineligible", err)
	total = 101
	done := s.must(t, id, "renew", renew)
	if done.Reason != "active" || done.Traffic.Up != 80 || done.Traffic.Down != 20 {
		t.Fatal(done)
	}
	db := database.GetDB()
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", sampleEmail).Update("total", 42).Error; err != nil {
		t.Fatal(err)
	}
	_, err = s.Client(1, id, "lookup", testAccount)
	expectError(t, "inconsistent_client", err)
}

func TestMigrationPreservesLegacyStats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	legacy, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec("CREATE TABLE client_traffics (id integer primary key autoincrement, inbound_id integer, enable numeric, email text UNIQUE, up integer, down integer, expiry_time integer, total integer); INSERT INTO client_traffics VALUES(3,5,0,'legacy',123,456,0,555);")
	if err != nil {
		t.Fatal(err)
	}
	legacy.Close()
	if err := database.InitDB(path); err != nil {
		t.Fatal(err)
	}
	db, _ := database.GetDB().DB()
	defer db.Close()
	var st xray.ClientTraffic
	if err := database.GetDB().First(&st, 3).Error; err != nil {
		t.Fatal(err)
	}
	if st.Email != "legacy" || st.Enable || st.Up != 123 || st.Down != 456 || st.Suspended || st.Revision != 0 {
		t.Fatal(st)
	}
}
