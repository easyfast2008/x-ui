package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"x-ui/database"
	"x-ui/database/model"
	"x-ui/xray"

	"gorm.io/gorm"
)

type InboundService struct {
}

func (s *InboundService) GetInbounds(userId int) ([]*model.Inbound, error) {
	db := database.GetDB()
	var inbounds []*model.Inbound
	err := db.Model(model.Inbound{}).Preload("ClientStats").Where("user_id = ?", userId).Find(&inbounds).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return nil, err
	}
	for _, in := range inbounds {
		in.Version = inboundVersion(in)
	}
	return inbounds, nil
}

func (s *InboundService) GetAllInbounds() ([]*model.Inbound, error) {
	db := database.GetDB()
	var inbounds []*model.Inbound
	err := db.Model(model.Inbound{}).Preload("ClientStats").Find(&inbounds).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return nil, err
	}
	return inbounds, nil
}

func getClients(inbound *model.Inbound) ([]model.Client, error) {
	if inbound.Protocol != model.VMess && inbound.Protocol != model.VLESS && inbound.Protocol != model.Trojan {
		return nil, nil
	}
	var settings struct {
		Clients []model.Client `json:"clients"`
	}
	if err := json.Unmarshal([]byte(inbound.Settings), &settings); err != nil {
		return nil, errors.New("invalid client settings")
	}
	return settings.Clients, nil
}

func (s *InboundService) AddInbound(in *model.Inbound) (*model.Inbound, error) {
	err := s.AddInbounds([]*model.Inbound{in})
	return in, err
}

func (s *InboundService) AddInbounds(inbounds []*model.Inbound) error {
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		for _, in := range inbounds {
			in.Id = 0
			in.ClientStats = nil
			if err := tx.Omit("ClientStats").Create(in).Error; err != nil {
				return err
			}
			if err := syncLegacyStats(tx, in); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *InboundService) DelInbound(owner, id int, version string) error {
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		if _, err := checkedInbound(tx, owner, id, version); err != nil {
			return err
		}
		result := tx.Where("id = ? AND user_id = ?", id, owner).Delete(&model.Inbound{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return tx.Where("inbound_id = ?", id).Delete(&xray.ClientTraffic{}).Error
	})
}

func (s *InboundService) GetInbound(owner, id int) (*model.Inbound, error) {
	var in model.Inbound
	err := database.GetDB().Preload("ClientStats").Where("user_id = ? AND id = ?", owner, id).First(&in).Error
	in.Version = inboundVersion(&in)
	return &in, err
}

func (s *InboundService) UpdateInbound(in *model.Inbound) (*model.Inbound, error) {
	in.Tag = fmt.Sprintf("inbound-%v", in.Port)
	in.ClientStats = nil
	err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		old, err := checkedInbound(tx, in.UserId, in.Id, in.Version)
		if err != nil {
			return err
		}
		if err = validateReplacement(old, in); err != nil {
			return err
		}
		in.Generation = old.Generation + 1
		in.Up, in.Down = old.Up, old.Down
		if in.ResetCounters {
			in.Up, in.Down = 0, 0
		}
		res := tx.Model(&model.Inbound{}).Where("id = ? AND user_id = ?", in.Id, in.UserId).
			Select("Generation", "Up", "Down", "Total", "Remark", "Enable", "ExpiryTime", "Listen", "Port", "Protocol", "Settings", "StreamSettings", "Tag", "Sniffing").Updates(in)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return syncLegacyStats(tx, in)
	})
	in.Version = inboundVersion(in)
	return in, err
}

// Legacy form posts replace an entire inbound. Reconcile only the affected
// rows and never let this path lift a manual suspension.
func syncLegacyStats(tx *gorm.DB, in *model.Inbound) error {
	clients, err := getClients(in)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	ids := map[string]bool{}
	var existing []xray.ClientTraffic
	if err := tx.Where("inbound_id = ?", in.Id).Find(&existing).Error; err != nil {
		return err
	}
	byEmail := make(map[string]xray.ClientTraffic)
	for _, st := range existing {
		byEmail[st.Email] = st
	}
	for _, c := range clients {
		key := strings.ToLower(c.Email)
		id := strings.ToLower(c.ID)
		if (in.Protocol != model.Trojan && (ids[id] || id == "")) || c.LimitIP < 0 {
			return errors.New("invalid or duplicate client")
		}
		ids[id] = true
		if c.Email == "" {
			continue
		}
		if seen[key] {
			return errors.New("duplicate client email")
		}
		seen[key] = true
		st, ok := byEmail[c.Email]
		if !ok {
			var count int64
			if err := tx.Model(&xray.ClientTraffic{}).Where("email = ? COLLATE NOCASE", c.Email).Count(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				return errors.New("duplicate client email")
			}
			st = xray.ClientTraffic{InboundId: in.Id, Email: c.Email}
		}
		delete(byEmail, c.Email)
		if ok && st.Total == c.TotalGB && st.ExpiryTime == c.ExpiryTime {
			continue
		}
		st.Total, st.ExpiryTime = c.TotalGB, c.ExpiryTime
		st.Enable = !st.Archived && !st.Suspended && eligible(st, time.Now().UnixMilli())
		st.Revision++
		if err := tx.Save(&st).Error; err != nil {
			return err
		}
	}
	// A replacement is never an instruction to delete historical traffic.
	if len(byEmail) > 0 {
		return errors.New("review unmatched traffic rows before editing")
	}
	return nil
}

func eligible(st xray.ClientTraffic, now int64) bool {
	return (st.ExpiryTime <= 0 || st.ExpiryTime > now) &&
		(st.Total <= 0 || (st.Up < st.Total && st.Down < st.Total-st.Up))
}

// StatsService resets its counters on read. Serialize collection with billing
// resets so an in-flight batch cannot be posted after the reset.
var trafficMu sync.Mutex

func (s *InboundService) CollectTraffic() error {
	trafficMu.Lock()
	defer trafficMu.Unlock()
	return s.collectTraffic()
}

func (s *InboundService) collectTraffic() error {
	var core XrayService
	in, clients, err := core.GetXrayTraffic()
	if err != nil {
		return err
	}
	return s.addTraffic(in, clients)
}

func (s *InboundService) addTraffic(in []*xray.Traffic, clients []*xray.ClientTraffic) error {
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		for _, t := range in {
			if !t.IsInbound || (t.Up == 0 && t.Down == 0) {
				continue
			}
			if err := tx.Model(&model.Inbound{}).Where("tag = ?", t.Tag).UpdateColumns(map[string]interface{}{
				"up": gorm.Expr("up + ?", t.Up), "down": gorm.Expr("down + ?", t.Down),
			}).Error; err != nil {
				return err
			}
		}
		for _, t := range clients {
			if t.Email == "" || (t.Up == 0 && t.Down == 0) {
				continue
			}
			// The panel enforces a unique email per node. A late sample for
			// a removed client must never recreate a row or change its status.
			if err := tx.Model(&xray.ClientTraffic{}).Where("email = ?", t.Email).UpdateColumns(map[string]interface{}{
				"up": gorm.Expr("up + ?", t.Up), "down": gorm.Expr("down + ?", t.Down),
			}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *InboundService) DisableInvalidInbounds() (int64, error) {
	db := database.GetDB()
	now := time.Now().UnixMilli()
	result := db.Model(model.Inbound{}).
		Where("((total > 0 and up + down >= total) or (expiry_time > 0 and expiry_time <= ?)) and enable = ?", now, true).
		Update("enable", false)
	err := result.Error
	count := result.RowsAffected
	return count, err
}
func (s *InboundService) DisableInvalidClients() (int64, error) {
	db := database.GetDB()
	now := time.Now().UnixMilli()
	result := db.Model(xray.ClientTraffic{}).
		Where("((total > 0 and up + down >= total) or (expiry_time > 0 and expiry_time <= ?)) and enable = ?", now, true).
		Update("enable", false)
	err := result.Error
	count := result.RowsAffected
	return count, err
}
func (s *InboundService) GetInboundClientIps(clientEmail string) (string, error) {
	db := database.GetDB()
	InboundClientIps := &model.InboundClientIps{}
	err := db.Model(model.InboundClientIps{}).Where("client_email = ?", clientEmail).First(InboundClientIps).Error
	if err != nil {
		return "", err
	}
	return InboundClientIps.Ips, nil
}
func (s *InboundService) ClearClientIps(clientEmail string) error {
	db := database.GetDB()

	result := db.Model(model.InboundClientIps{}).
		Where("client_email = ?", clientEmail).
		Update("ips", "")
	err := result.Error

	if err != nil {
		return err
	}
	return nil
}
func ownedTraffic(db *gorm.DB, owner int, email string) *gorm.DB {
	return db.Model(&xray.ClientTraffic{}).Where("email = ? AND inbound_id IN (?)", email,
		db.Model(&model.Inbound{}).Select("id").Where("user_id = ?", owner))
}

func (s *InboundService) OwnsClient(owner int, email string) bool {
	var count int64
	return ownedTraffic(database.GetDB(), owner, email).Count(&count).Error == nil && count == 1
}

func (s *InboundService) ResetClientTraffic(owner int, email, version string) (string, error) {
	trafficMu.Lock()
	defer trafficMu.Unlock()
	var next string
	err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		var rows []xray.ClientTraffic
		if err := ownedTraffic(tx, owner, email).Limit(2).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != 1 {
			return gorm.ErrRecordNotFound
		}
		st := rows[0]
		var in model.Inbound
		if err := tx.Where("id=? AND user_id=?", st.InboundId, owner).First(&in).Error; err != nil {
			return err
		}
		if version != inboundVersion(&in) || st.Archived {
			return StaleInbound
		}
		if err := advance(tx, st.InboundId); err != nil {
			return err
		}
		in.Generation++
		next = inboundVersion(&in)
		st.Up, st.Down = 0, 0
		st.Enable = st.Enable && !st.Suspended && eligible(st, time.Now().UnixMilli())
		st.Revision++
		return tx.Save(&st).Error
	})
	return next, err
}

func (s *InboundService) GetClientTrafficById(uuid string) (*xray.ClientTraffic, error) {
	if uuid == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var matching *xray.ClientTraffic
	inbounds, err := s.GetAllInbounds()
	if err != nil {
		return nil, err
	}
	for _, in := range inbounds {
		clients, err := getClients(in)
		if err != nil {
			return nil, err
		}
		for _, c := range clients {
			if c.ID != uuid || c.Email == "" {
				continue
			}
			for n, st := range in.ClientStats {
				if st.Email != c.Email {
					continue
				}
				if matching != nil {
					return nil, errors.New("ambiguous client")
				}
				matching = &in.ClientStats[n]
			}
		}
	}
	if matching == nil {
		return nil, gorm.ErrRecordNotFound
	}
	return matching, nil
}
