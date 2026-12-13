package service

import (
	"encoding/json"
	"errors"
	"gorm.io/gorm"
	"time"
	"x-ui/database/model"
	"x-ui/util/json_util"
)

var StaleInbound = errors.New("refresh the inbound before editing")
var unsafeInbound = errors.New("incomplete or destructive replacement")

func inboundVersion(in *model.Inbound) string {
	return hashValues(in.Id, in.UserId, in.Generation, in.Tag, in.Protocol, in.Listen, in.Port, in.Remark, in.Settings, in.StreamSettings, in.Sniffing, in.Enable, in.Total, in.ExpiryTime)
}

func advance(tx *gorm.DB, id int) error {
	return tx.Model(&model.Inbound{}).Where("id=?", id).UpdateColumn("generation", gorm.Expr("generation + 1")).Error
}

func checkedInbound(tx *gorm.DB, owner, id int, version string) (*model.Inbound, error) {
	var old model.Inbound
	if err := tx.Preload("ClientStats").Where("id=? AND user_id=?", id, owner).First(&old).Error; err != nil {
		return nil, err
	}
	if version == "" || version != inboundVersion(&old) {
		return nil, StaleInbound
	}
	data, err := json.Marshal(old)
	if err != nil {
		return nil, err
	}
	if err = tx.Create(&model.InboundBackup{InboundID: id, Owner: owner, CreatedMS: time.Now().UnixMilli(), Payload: string(data)}).Error; err != nil {
		return nil, err
	}
	return &old, nil
}

func validateReplacement(old, in *model.Inbound) error {
	if in.Port <= 0 || in.Port > 65535 || in.Protocol == "" || in.Protocol != old.Protocol || in.Total < 0 || in.ExpiryTime < 0 {
		return unsafeInbound
	}
	for _, v := range []string{in.StreamSettings, in.Sniffing} {
		if v != "" {
			if _, err := json_util.Object([]byte(v)); err != nil {
				return unsafeInbound
			}
		}
	}
	obj, err := json_util.Object([]byte(in.Settings))
	if err != nil {
		return unsafeInbound
	}
	if old.Protocol != model.VMess && old.Protocol != model.VLESS && old.Protocol != model.Trojan {
		return nil
	}
	if !canonicalKeys(obj, "clients") {
		return unsafeInbound
	}
	var raw []json.RawMessage
	if json.Unmarshal(obj["clients"], &raw) != nil || raw == nil {
		return unsafeInbound
	}
	prior, err := getClients(old)
	if err != nil {
		return err
	}
	current, err := getClients(in)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	for i, c := range current {
		fields, err := json_util.Object(raw[i])
		if err != nil || !canonicalKeys(fields, "email", "id", "totalGB", "expiryTime", "limitIp") || c.TotalGB < 0 || c.ExpiryTime < 0 || c.LimitIP < 0 {
			return unsafeInbound
		}
		ids[hashValues(c.Email, c.ID)] = true
	}
	for _, c := range prior {
		if !ids[hashValues(c.Email, c.ID)] {
			return unsafeInbound
		}
	}
	return nil
}
