package service

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"x-ui/database"
	"x-ui/database/model"
	"x-ui/util/json_util"
	"x-ui/xray"

	"gorm.io/gorm"
)

const ReceiptLifetime = 30 * 24 * time.Hour

type ClientRequest struct {
	Email           string `json:"email"`
	ID              string `json:"id"`
	RequestID       string `json:"requestId,omitempty"`
	ExpectedVersion string `json:"expectedVersion,omitempty"`
	LimitIP         *int   `json:"limitIp,omitempty"`
	Total           *int64 `json:"totalGB,omitempty"`
	Expiry          *int64 `json:"expiryTime,omitempty"`
	Reset           *bool  `json:"resetTraffic,omitempty"`
}

type ClientResult struct {
	ActiveIPs []string       `json:"activeIps,omitempty"`
	History   []ClientResult `json:"history,omitempty"`

	Operation      string             `json:"operation"`
	RequestID      string             `json:"requestId,omitempty"`
	At             int64              `json:"at"`
	Version        string             `json:"version"`
	Replayed       bool               `json:"replayed"`
	Runtime        string             `json:"runtime"`
	InboundEnabled bool               `json:"inboundEnabled"`
	LimitIP        int                `json:"limitIp"`
	Traffic        xray.ClientTraffic `json:"traffic"`
	Reason         string             `json:"reason"`
}

type ClientError struct {
	Status int
	Code   string
}

func (e *ClientError) Error() string { return e.Code }

var (
	uuidPattern    = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
	versionPattern = regexp.MustCompile("^[0-9a-f]{64}$")
	invalid        = &ClientError{400, "invalid_request"}
	notFound       = &ClientError{404, "client_not_found"}
	badSettings    = &ClientError{409, "inconsistent_client"}
)

func hashValues(values ...interface{}) string {
	data, err := json.Marshal(values)
	if err != nil {
		panic(err) // only scalar values and typed requests are passed here
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (r *ClientRequest) validate(action string) error {
	r.ID = strings.ToLower(r.ID)
	r.RequestID = strings.ToLower(r.RequestID)
	if !uuidPattern.MatchString(r.ID) || r.ID == "00000000-0000-0000-0000-000000000000" || r.Email == "" || len(r.Email) > 254 || strings.TrimSpace(r.Email) != r.Email ||
		strings.ContainsAny(r.Email, ">\r\n\x00") {
		return invalid
	}
	if !clientRead(action) && (!uuidPattern.MatchString(r.RequestID) || r.RequestID == "00000000-0000-0000-0000-000000000000") {
		return invalid
	}
	if !clientRead(action) && action != "operation" && action != "create" && !versionPattern.MatchString(r.ExpectedVersion) {
		return invalid
	}
	if r.LimitIP != nil && (*r.LimitIP < 0 || *r.LimitIP > 65535) ||
		r.Total != nil && *r.Total < 0 || r.Expiry != nil && (*r.Expiry < 0 || *r.Expiry > 253402300799999) {
		return invalid
	}
	switch action {
	case "update":
		if r.Expiry == nil && r.Total == nil && r.LimitIP == nil {
			return invalid
		}
	case "renew", "create":
		if r.Expiry == nil || r.Total == nil || r.LimitIP == nil {
			return invalid
		}
		if action == "renew" && (r.Reset == nil || *r.Total == 0 || *r.Expiry == 0) {
			return invalid
		}
	case "lookup", "operation", "disable", "enable", "reset-traffic", "delete", "restore", "disconnect", "sessions", "history":
		if r.Expiry != nil || r.Total != nil || r.LimitIP != nil {
			return invalid
		}
	default:
		return invalid
	}
	if action != "renew" && r.Reset != nil {
		return invalid
	}
	return nil
}

type clientRecord struct {
	in       *model.Inbound
	settings map[string]json.RawMessage
	clients  []json.RawMessage
	fields   map[string]json.RawMessage
	index    int
	client   model.Client
	stat     xray.ClientTraffic
}

func canonicalKeys(obj map[string]json.RawMessage, names ...string) bool {
	for key, val := range obj {
		for _, name := range names {
			if strings.EqualFold(name, key) && (key != name || string(val) == "null") {
				return false
			}
		}
	}
	return true
}

// Scope identity to the owned inbound, exact label AND credential. Refuse
// ambiguous aliases, stale traffic rows and quota/expiry mismatches.
func selectClient(tx *gorm.DB, in *model.Inbound, r ClientRequest, create bool) (*clientRecord, error) {
	obj, err := json_util.Object([]byte(in.Settings))
	if err != nil || !canonicalKeys(obj, "clients") {
		return nil, badSettings
	}
	rec := &clientRecord{in: in, settings: obj, index: -1}
	if err = json.Unmarshal(obj["clients"], &rec.clients); err != nil || rec.clients == nil {
		return nil, badSettings
	}
	for i, raw := range rec.clients {
		// Decode sibling identities independently. A legacy empty expiry on
		// another account must not prevent this account's renewal.
		var c struct {
			Email string
			ID    string
		}
		if json.Unmarshal(raw, &c) != nil {
			return nil, badSettings
		}
		if !strings.EqualFold(c.Email, r.Email) && !strings.EqualFold(strings.ReplaceAll(c.ID, "-", ""), strings.ReplaceAll(r.ID, "-", "")) {
			continue
		}
		if create {
			return nil, &ClientError{409, "client_exists"}
		}
		if rec.index != -1 {
			return nil, badSettings
		}
		if c.Email != r.Email || !strings.EqualFold(c.ID, r.ID) {
			return nil, notFound
		}
		fields, err := json_util.Object(raw)
		if err != nil || !canonicalKeys(fields, "email", "id", "totalGB", "expiryTime", "limitIp") {
			return nil, badSettings
		}
		if json.Unmarshal(raw, &rec.client) != nil {
			return nil, badSettings
		}
		rec.fields, rec.index = fields, i
	}
	var rows []xray.ClientTraffic
	if err := tx.Where("email = ? COLLATE NOCASE", r.Email).Limit(2).Find(&rows).Error; err != nil {
		return nil, err
	}
	if create {
		if len(rows) > 0 {
			return nil, &ClientError{409, "client_exists"}
		}
		rec.index = len(rec.clients)
		rec.clients = append(rec.clients, nil)
		rec.client = model.Client{ID: r.ID, Email: r.Email}
		rec.fields = map[string]json.RawMessage{"id": rawString(r.ID), "email": rawString(r.Email)}
		if in.Protocol == model.VMess {
			rec.fields["alterId"] = json.RawMessage("0")
		}
		rec.stat = xray.ClientTraffic{InboundId: in.Id, Email: r.Email}
		return rec, nil
	}
	if rec.index < 0 {
		return nil, notFound
	}
	if len(rows) != 1 {
		return nil, badSettings
	}
	rec.stat = rows[0]
	st := rec.stat
	if st.InboundId != in.Id || st.Email != r.Email || st.Total != rec.client.TotalGB || st.ExpiryTime != rec.client.ExpiryTime ||
		st.Up < 0 || st.Down < 0 || st.Total < 0 || st.ExpiryTime < 0 || rec.client.LimitIP < 0 {
		return nil, badSettings
	}
	return rec, nil
}

func rawString(s string) json.RawMessage { b, _ := json.Marshal(s); return b }

func (rec *clientRecord) snapshot(now int64) ClientResult {
	st, in := rec.stat, rec.in
	parent := in.Enable && (in.ExpiryTime <= 0 || in.ExpiryTime > now) && (in.Total <= 0 || (in.Up < in.Total && in.Down < in.Total-in.Up))
	reason := "active"
	switch {
	case st.Archived:
		reason = "archived"
	case st.Suspended:
		reason = "suspended"
	case st.ExpiryTime > 0 && st.ExpiryTime <= now:
		reason = "expired"
	case !eligible(st, now):
		reason = "quota"
	case !st.Enable:
		reason = "disabled"
	case !parent:
		reason = "inbound_disabled"
	}
	st.Enable = reason == "active" || reason == "inbound_disabled"
	// Changing counters alone should not reject a paid plan. Crossing a
	// threshold must invalidate a quote, as must any intervening reset.
	version := hashValues(in.Id, in.Tag, in.Protocol, parent, st.Id, st.Revision, rec.client, reason)
	return ClientResult{At: now, Version: version, InboundEnabled: parent, Traffic: st, Reason: reason, LimitIP: rec.client.LimitIP}
}

func (rec *clientRecord) change(tx *gorm.DB, action string, r ClientRequest, now int64) error {
	before := rec.snapshot(now)
	if action != "create" && before.Version != r.ExpectedVersion {
		return &ClientError{409, "stale_version"}
	}
	st := &rec.stat
	if (action == "renew" || action == "create" || action == "enable") && !before.InboundEnabled {
		return &ClientError{409, "inbound_disabled"}
	}
	if action == "renew" && st.Suspended {
		return &ClientError{409, "suspended"}
	}
	if st.Archived && action != "restore" {
		return &ClientError{409, "archived"}
	}
	if action == "restore" {
		if !st.Archived {
			return &ClientError{409, "not_archived"}
		}
		st.Archived = false
		st.Suspended = true
	}
	if action == "disconnect" {
		st.DisconnectEpoch++
	}
	if action == "delete" {
		st.Archived = true
		st.Suspended = true
	}
	if action == "disable" {
		st.Suspended = true
	}
	if action == "enable" {
		st.Suspended = false
	}
	if action == "reset-traffic" || (action == "renew" && *r.Reset) {
		st.Up, st.Down = 0, 0
	}
	if r.Total != nil {
		rec.client.TotalGB, st.Total = *r.Total, *r.Total
		rec.fields["totalGB"] = json.RawMessage(fmt.Sprint(*r.Total))
	}
	if r.Expiry != nil {
		rec.client.ExpiryTime, st.ExpiryTime = *r.Expiry, *r.Expiry
		rec.fields["expiryTime"] = json.RawMessage(fmt.Sprint(*r.Expiry))
	}
	if r.LimitIP != nil {
		rec.client.LimitIP = *r.LimitIP
		rec.fields["limitIp"] = json.RawMessage(fmt.Sprint(*r.LimitIP))
	}
	if action == "enable" || action == "renew" || action == "create" {
		if !eligible(*st, now) {
			return &ClientError{409, "ineligible"}
		}
		st.Enable = true
	} else {
		// Editing a plan never implicitly enables a blocked client.
		st.Enable = before.Traffic.Enable && !st.Suspended && eligible(*st, now)
	}
	if action == "update" || action == "renew" || action == "create" {
		var err error
		rec.clients[rec.index], err = json.Marshal(rec.fields)
		if err != nil {
			return err
		}
		rec.settings["clients"], err = json.Marshal(rec.clients)
		if err != nil {
			return err
		}
		settings, err := json.Marshal(rec.settings)
		if err != nil {
			return err
		}
		res := tx.Model(&model.Inbound{}).Where("id = ? AND user_id = ?", rec.in.Id, rec.in.UserId).UpdateColumn("settings", string(settings))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return badSettings
		}
	}
	st.Revision++
	if st.Id == 0 {
		return tx.Create(st).Error
	}
	res := tx.Model(&xray.ClientTraffic{}).Where("id = ? AND inbound_id = ? AND email = ?", st.Id, st.InboundId, st.Email).
		Select("DisconnectEpoch", "Archived", "Suspended", "Revision", "Enable", "Up", "Down", "Total", "ExpiryTime").Updates(st)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return badSettings
	}
	return nil
}

// Client commits the operation receipt with the exact settings/stat changes.
// Runtime synchronization happens only after the SQLite transaction closes.
func (s *InboundService) Client(owner, inbound int, action string, r ClientRequest) (*ClientResult, error) {
	if owner <= 0 || inbound <= 0 || r.validate(action) != nil {
		return nil, invalid
	}
	key := hashValues(owner, r.RequestID)
	subject := hashValues(owner, inbound, r.Email, r.ID)
	fingerprint := hashValues(subject, action, r)
	var result ClientResult
	var tag, id string
	reset := action == "reset-traffic" || action == "renew" && *r.Reset
	if reset {
		trafficMu.Lock()
		defer trafficMu.Unlock()
	}
	preflight := reset
	apply := func(tx *gorm.DB) error {
		var in model.Inbound
		err := tx.Where("id = ? AND user_id = ?", inbound, owner).First(&in).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return notFound
		}
		if err != nil {
			return err
		}
		if in.Protocol != model.VMess && in.Protocol != model.VLESS {
			return &ClientError{422, "unsupported_protocol"}
		}
		now := time.Now().UnixMilli()
		if !clientRead(action) {
			var receipt model.ClientOperation
			err = tx.Where("key = ?", key).First(&receipt).Error
			if err == nil {
				if receipt.Subject != subject || action != "operation" && receipt.Fingerprint != fingerprint {
					return &ClientError{409, "request_id_conflict"}
				}
				if err := json.Unmarshal([]byte(receipt.Result), &result); err != nil {
					return err
				}
				result.Replayed = true
				return nil
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if action == "operation" {
				return &ClientError{404, "operation_not_found"}
			}
		}
		rec, err := selectClient(tx, &in, r, action == "create")
		if err != nil {
			return err
		}
		if preflight {
			if before := rec.snapshot(now); before.Version != r.ExpectedVersion {
				return &ClientError{409, "stale_version"}
			}
			if action == "renew" && rec.stat.Suspended {
				return &ClientError{409, "suspended"}
			}
			return nil
		}
		tag, id = in.Tag, rec.client.ID
		if !clientRead(action) {
			if err := rec.change(tx, action, r, now); err != nil {
				return err
			}
		}
		result = rec.snapshot(now)
		result.Operation, result.RequestID = action, r.RequestID
		if action == "history" {
			var ops []model.ClientOperation
			if err := tx.Where("subject = ?", subject).Order("created_ms DESC").Limit(50).Find(&ops).Error; err != nil {
				return err
			}
			for _, op := range ops {
				var row ClientResult
				if err := json.Unmarshal([]byte(op.Result), &row); err != nil {
					return err
				}
				row.Runtime = "historical"
				row.Replayed = true
				result.History = append(result.History, row)
			}
		}
		if clientRead(action) {
			return nil
		}
		data, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if err := advance(tx, inbound); err != nil {
			return err
		}
		return tx.Create(&model.ClientOperation{Key: key, Subject: subject, Fingerprint: fingerprint, CreatedMS: now, Result: string(data)}).Error
	}
	// Drain samples before a reset, but never block recovery of an existing
	// receipt on core availability. The transaction rechecks the version.
	if reset {
		if err := database.GetDB().Transaction(apply); err != nil {
			return nil, err
		}
		if result.Replayed {
			result.Runtime = "historical"
			return &result, nil
		}
		preflight = false
		var core XrayService
		if core.IsXrayRunning() {
			if err := s.collectTraffic(); err != nil {
				return nil, &ClientError{503, "traffic_unavailable"}
			}
		}
	}
	if err := database.GetDB().Transaction(apply); err != nil {
		return nil, err
	}
	if result.Replayed {
		result.Runtime = "historical"
		return &result, nil
	}
	if !clientRead(action) {
		var core XrayService
		core.SyncClients()
	}
	if action == "sessions" {
		var core XrayService
		ips, err := core.ActiveIPs(r.Email)
		if err != nil {
			return nil, &ClientError{503, "snapshot_unavailable"}
		}
		result.ActiveIPs = ips
	}
	result.Runtime = clientRuntime(tag, id, result.LimitIP, !result.Traffic.Enable, result.Traffic.DisconnectEpoch)
	return &result, nil
}

func (s *InboundService) PruneReceipts() error {
	if err := database.GetDB().Where("created_ms < ?", time.Now().Add(-ReceiptLifetime).UnixMilli()).Delete(&model.InboundBackup{}).Error; err != nil {
		return err
	}
	return database.GetDB().Where("created_ms < ?", time.Now().Add(-ReceiptLifetime).UnixMilli()).Delete(&model.ClientOperation{}).Error
}

func clientRead(action string) bool {
	return action == "lookup" || action == "sessions" || action == "history"
}
