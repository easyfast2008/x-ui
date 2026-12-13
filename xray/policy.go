package xray

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
	"x-ui/internal/xuifeatures"
)

// Keep authentication data in the paired core, even for suspended accounts.
// Its admission check runs after authentication and before dispatch. The
// extra fields below are never read from an untrusted client payload.
func (c *InboundConfig) PrepareClients(disabled map[string]bool, epochs map[string]int64) error {
	if len(c.Settings) == 0 && c.Protocol != "vmess" && c.Protocol != "vless" {
		return nil
	}
	var settings map[string]interface{}
	d := json.NewDecoder(bytes.NewReader(c.Settings))
	d.UseNumber()
	if err := d.Decode(&settings); err != nil {
		return err
	}
	raw, ok := settings["clients"]
	if !ok {
		return nil
	}
	list, ok := raw.([]interface{})
	if !ok {
		return errors.New("invalid clients array")
	}
	managed := c.Protocol == "vmess" || c.Protocol == "vless"
	keep := list[:0]
	for _, value := range list {
		client, ok := value.(map[string]interface{})
		if !ok {
			return errors.New("invalid client")
		}
		email, _ := client["email"].(string)
		if !managed {
			if !disabled[email] {
				keep = append(keep, client)
			}
			continue
		}
		for key := range client {
			for _, field := range []string{"email", "id", "limitIp"} {
				if strings.EqualFold(key, field) && key != field {
					return errors.New("invalid client field casing")
				}
			}
			if strings.EqualFold(key, "xuiDisabled") || strings.EqualFold(key, "xuiEpoch") {
				delete(client, key)
			}
		}
		id, _ := client["id"].(string)
		limit := 0
		if n, ok := client["limitIp"]; ok {
			var err error
			limit, err = parseLimit(n)
			if err != nil {
				return err
			}
		}
		c.policies = append(c.policies, xuifeatures.Policy{Inbound: c.Tag, ID: id, Limit: limit, Disabled: disabled[email], Epoch: epochs[email]})
		for _, k := range []string{"expiryTime", "totalGB", "limitIp"} {
			delete(client, k)
		}
		keep = append(keep, client)
	}
	settings["clients"] = keep
	var err error
	if managed {
		c.structural, err = json.Marshal(settings)
		if err != nil {
			return err
		}
		for i, policy := range c.policies {
			client := keep[i].(map[string]interface{})
			client["limitIp"] = policy.Limit
			client["xuiDisabled"] = policy.Disabled
			client["xuiEpoch"] = policy.Epoch
		}
	}
	c.Settings, err = json.Marshal(settings)
	return err
}

func parseLimit(raw interface{}) (int, error) {
	n, ok := raw.(json.Number)
	if !ok {
		return 0, errors.New("invalid IP limit")
	}
	v, err := n.Int64()
	if err != nil || v < 0 || int64(int(v)) != v {
		return 0, errors.New("invalid IP limit")
	}
	return int(v), nil
}

func (c *Config) structure() *Config {
	copyConfig := *c
	copyConfig.InboundConfigs = append([]InboundConfig(nil), c.InboundConfigs...)
	for i := range copyConfig.InboundConfigs {
		in := &copyConfig.InboundConfigs[i]
		if in.structural != nil {
			in.Settings = in.structural
		}
	}
	return &copyConfig
}

func (c *Config) HasPolicy(tag, id string, limit int, disabled bool, epoch int64) bool {
	for _, in := range c.InboundConfigs {
		if in.Tag != tag {
			continue
		}
		for _, p := range in.policies {
			if p.ID == id {
				return p.Limit == limit && p.Disabled == disabled && p.Epoch == epoch
			}
		}
	}
	return false
}

func controlPair() (net.Conn, *os.File, error) {
	fd, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	syscall.CloseOnExec(fd[0])
	syscall.CloseOnExec(fd[1])
	parent := os.NewFile(uintptr(fd[0]), "xui-parent")
	child := os.NewFile(uintptr(fd[1]), "xui-child")
	conn, err := net.FileConn(parent)
	parent.Close()
	if err != nil {
		child.Close()
		return nil, nil, err
	}
	return conn, child, nil
}

// Called under the service lifecycle lock. A timeout invalidates the channel
// so a delayed acknowledgment can never be mistaken for the next command.
func (p *Process) SyncPolicies(next *Config) (bool, error) {
	if p.control == nil {
		return false, errors.New("core control unavailable")
	}
	if p.config.Equals(next) {
		return true, nil
	}
	if !p.config.structure().Equals(next.structure()) {
		return false, nil
	}
	var changes []xuifeatures.Policy
	for i, in := range next.InboundConfigs {
		old := p.config.InboundConfigs[i].policies
		if len(in.policies) != len(old) {
			return false, nil
		}
		for j, policy := range in.policies {
			if policy.ID != old[j].ID {
				return false, nil
			}
			if policy != old[j] {
				changes = append(changes, policy)
			}
		}
	}
	if len(changes) == 0 {
		return false, nil
	}
	candidate, err := writeConfig(next)
	if err != nil {
		return false, err
	}
	defer os.Remove(candidate)
	var ack bool
	err = p.control.SetDeadline(time.Now().Add(2 * time.Second))
	if err == nil {
		err = json.NewEncoder(p.control).Encode(changes)
	}
	if err == nil {
		err = json.NewDecoder(p.control).Decode(&ack)
	}
	if err != nil || !ack {
		p.control.Close()
		p.control = nil
		return false, fmt.Errorf("core did not confirm policy update (ack=%v, error=%v)", ack, err)
	}
	if err = os.Rename(candidate, GetConfigPath()); err != nil {
		p.control.Close()
		p.control = nil
		return false, err
	}
	p.config = next
	return true, nil
}

func (p *Process) PolicyKnown() bool { return p.control != nil }
