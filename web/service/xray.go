package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"go.uber.org/atomic"
	"sync"
	"x-ui/logger"
	"x-ui/xray"
)

var p *xray.Process
var lock sync.RWMutex
var isNeedXrayRestart atomic.Bool
var result string

type XrayService struct {
	inboundService InboundService
	settingService SettingService
}

func (s *XrayService) IsXrayRunning() bool {
	lock.RLock()
	defer lock.RUnlock()
	return p != nil && p.IsRunning()
}

func (s *XrayService) GetXrayErr() error {
	lock.RLock()
	defer lock.RUnlock()
	if p == nil {
		return nil
	}
	return p.GetErr()
}

func (s *XrayService) GetXrayResult() string {
	lock.Lock()
	defer lock.Unlock()
	if result != "" {
		return result
	}
	if p != nil && p.IsRunning() {
		return ""
	}
	if p == nil {
		return ""
	}
	result = p.GetResult()
	return result
}

func (s *XrayService) GetXrayVersion() string {
	lock.RLock()
	defer lock.RUnlock()
	if p == nil {
		return "Unknown"
	}
	return p.GetVersion()
}

func (s *XrayService) GetXrayConfig() (*xray.Config, error) {
	templateConfig, err := s.settingService.GetXrayConfigTemplate()
	if err != nil {
		return nil, err
	}

	xrayConfig := &xray.Config{}
	err = json.Unmarshal([]byte(templateConfig), xrayConfig)
	if err != nil {
		return nil, err
	}

	// The managed audit has its own rotation. The legacy access log must
	// not grow indefinitely now that the IP polling job is gone.
	var logConfig map[string]json.RawMessage
	if len(xrayConfig.LogConfig) != 0 {
		if err := json.Unmarshal(xrayConfig.LogConfig, &logConfig); err != nil {
			return nil, err
		}
	}
	if logConfig == nil {
		logConfig = make(map[string]json.RawMessage)
	}
	logConfig["access"] = json.RawMessage("\"none\"")
	xrayConfig.LogConfig, err = json.Marshal(logConfig)
	if err != nil {
		return nil, err
	}

	if _, err := s.inboundService.DisableInvalidClients(); err != nil {
		return nil, err
	}

	inbounds, err := s.inboundService.GetAllInbounds()
	if err != nil {
		return nil, err
	}
	for _, inbound := range inbounds {
		if !inbound.Enable {
			continue
		}
		epochs := map[string]int64{}
		disabled := make(map[string]bool)
		for _, stat := range inbound.ClientStats {
			epochs[stat.Email] = stat.DisconnectEpoch
			if !stat.Enable || stat.Suspended || stat.Archived {
				disabled[stat.Email] = true
			}
		}
		inboundConfig := inbound.GenXrayInboundConfig()
		if err := inboundConfig.PrepareClients(disabled, epochs); err != nil {
			return nil, fmt.Errorf("inbound %d settings: %w", inbound.Id, err)
		}
		xrayConfig.InboundConfigs = append(xrayConfig.InboundConfigs, *inboundConfig)
	}
	return xrayConfig, nil
}

func (s *XrayService) GetXrayTraffic() ([]*xray.Traffic, []*xray.ClientTraffic, error) {
	lock.RLock()
	current := p
	lock.RUnlock()
	if current == nil || !current.IsRunning() {
		return nil, nil, errors.New("xray is not running")
	}
	return current.GetTraffic(true)
}

func (s *XrayService) RestartXray(isForce bool) error {
	lock.Lock()
	defer lock.Unlock()
	logger.Debug("restart xray, force:", isForce)

	xrayConfig, err := s.GetXrayConfig()
	if err != nil {
		return err
	}

	if p != nil && p.IsRunning() && !isForce {
		if ok, err := p.SyncPolicies(xrayConfig); ok {
			return nil
		} else if err != nil {
			logger.Warning("live client sync failed, rebuilding validated core:", err)
		}
	}
	next := xray.NewProcess(xrayConfig)
	if err := next.Validate(); err != nil {
		result = err.Error()
		return err
	}
	previous := p
	wasRunning := previous != nil && previous.IsRunning()
	if wasRunning {
		if err := previous.Stop(); err != nil && previous.IsRunning() {
			return err
		}
	}
	if err := next.Start(); err != nil {
		if wasRunning {
			if restoreErr := previous.Start(); restoreErr != nil {
				return fmt.Errorf("start updated Xray: %v; restore previous Xray: %w", err, restoreErr)
			}
		}
		return err
	}
	p = next
	result = ""
	return nil
}

// Apply the latest committed policies only. Structural changes are left
// to the existing validated reload job.
func (s *XrayService) SyncClients() {
	lock.Lock()
	defer lock.Unlock()
	if p != nil && p.IsRunning() {
		cfg, err := s.GetXrayConfig()
		if err == nil {
			var applied bool
			applied, err = p.SyncPolicies(cfg)
			if applied {
				return
			}
		}
		if err != nil {
			logger.Warning("client policies pending:", err)
		}
	}
	s.SetToNeedRestart()
}

func clientRuntime(tag, id string, limit int, disabled bool, epoch int64) string {
	lock.RLock()
	defer lock.RUnlock()
	if p == nil || !p.IsRunning() {
		return "offline"
	}
	if p.PolicyKnown() && p.GetConfig().HasPolicy(tag, id, limit, disabled, epoch) {
		return "applied"
	}
	return "pending"
}

func (s *XrayService) StopXray() error {
	lock.Lock()
	defer lock.Unlock()
	if p != nil && p.IsRunning() {
		return p.Stop()
	}
	return errors.New("xray is not running")
}

func (s *XrayService) ActiveIPs(email string) ([]string, error) {
	lock.RLock()
	current := p
	lock.RUnlock()
	if current == nil {
		return nil, nil
	}
	return current.ActiveIPs(email)
}

func (s *XrayService) SetToNeedRestart() {
	isNeedXrayRestart.Store(true)
}

func (s *XrayService) IsNeedRestartAndSetFalse() bool {
	return isNeedXrayRestart.CAS(true, false)
}

func (s *XrayService) Pending() bool { return isNeedXrayRestart.Load() }
