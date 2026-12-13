package service

import (
	"strings"
	"testing"
	"time"
	"x-ui/database"
	"x-ui/database/model"
)

func TestGuardLegacy(t *testing.T) {
	s, id := newFixture(t)
	old, _ := s.GetInbound(1, id)
	for _, in := range []*model.Inbound{{Id: id, UserId: 1}, {Id: id, UserId: 1, Version: old.Version}} {
		if _, err := s.UpdateInbound(in); err == nil {
			t.Fatal("empty replacement")
		}
	}
	copy := *old
	copy.Settings = "{}"
	if _, err := s.UpdateInbound(&copy); err == nil {
		t.Fatal("missing clients")
	}
	now := s.must(t, id, "lookup", testAccount)
	req := op(61, now.Version)
	total, expiry, limit, reset := int64(50<<30), time.Now().Add(time.Hour).UnixMilli(), 2, true
	req.Total, req.Expiry, req.LimitIP, req.Reset = &total, &expiry, &limit, &reset
	s.must(t, id, "renew", req)
	old.Remark = "stale"
	if _, err := s.UpdateInbound(old); err != StaleInbound {
		t.Fatal(err)
	}
	in, _ := s.GetInbound(1, id)
	if in.Port != 8666 || len(in.ClientStats) != 2 || !strings.Contains(in.Settings, "53687091200") {
		t.Fatal("lost data")
	}
	if err := s.DelInbound(1, id, old.Version); err != StaleInbound {
		t.Fatal("stale delete")
	}
	var count int64
	database.GetDB().Model(&model.InboundBackup{}).Count(&count)
	if count != 0 {
		t.Fatal("failed transactions left backups")
	}
}

func TestArchiveRestore(t *testing.T) {
	s, id := newFixture(t)
	first := s.must(t, id, "lookup", testAccount)
	d := s.must(t, id, "delete", op(1, first.Version))
	if d.Traffic.Enable || d.Reason != "archived" {
		t.Fatal(d)
	}
	_, err := s.Client(1, id, "enable", op(2, d.Version))
	expectError(t, "archived", err)
	r := s.must(t, id, "restore", op(3, d.Version))
	if r.Reason != "suspended" || r.Traffic.Down != 20 {
		t.Fatal(r)
	}
	active := s.must(t, id, "enable", op(4, r.Version))
	s.must(t, id, "disconnect", op(5, active.Version))
	h := s.must(t, id, "history", testAccount)
	if len(h.History) != 4 || h.Traffic.DisconnectEpoch != 1 {
		t.Fatal(h)
	}
}

func TestLegacySiblingBlankExpiry(t *testing.T) {
	s, id := newFixture(t)
	in, err := s.GetInbound(1, id)
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.Replace(in.Settings, `"totalGB":10`, `"totalGB":10,"expiryTime":""`, 1)
	if err := database.GetDB().Model(&model.Inbound{}).Where("id=?", id).UpdateColumn("settings", raw).Error; err != nil {
		t.Fatal(err)
	}
	current := s.must(t, id, "lookup", testAccount)
	r := op(70, current.Version)
	total, expiry, limit, reset := int64(50<<30), time.Now().Add(time.Hour).UnixMilli(), 2, true
	r.Total, r.Expiry, r.LimitIP, r.Reset = &total, &expiry, &limit, &reset
	if s.must(t, id, "renew", r).Traffic.Total != total {
		t.Fatal("renewal lost")
	}
	_, err = s.Client(1, id, "lookup", ClientRequest{ID: otherID, Email: "a99xx"})
	expectError(t, "inconsistent_client", err)
}
