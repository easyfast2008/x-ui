package xray

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"x-ui/config"
	"x-ui/internal/xuifeatures"
	"x-ui/util/common"

	"github.com/Workiva/go-datastructures/queue"
	statsservice "github.com/xtls/xray-core/app/stats/command"
	"google.golang.org/grpc"
)

var trafficRegex = regexp.MustCompile("(inbound|outbound)>>>([^>]+)>>>traffic>>>(downlink|uplink)")
var ClientTrafficRegex = regexp.MustCompile("(user)>>>([^>]+)>>>traffic>>>(downlink|uplink)")

func GetBinaryName() string {
	return fmt.Sprintf("xray-%s-%s", runtime.GOOS, runtime.GOARCH)
}

func GetBinaryPath() string {
	return "bin/" + GetBinaryName()
}

func GetConfigPath() string {
	return "bin/config.json"
}

func GetGeositePath() string {
	return "bin/geosite.dat"
}

func GetGeoipPath() string {
	return "bin/geoip.dat"
}

func stopProcess(p *Process) {
	p.Stop()
}

type Process struct {
	*process
}

func NewProcess(xrayConfig *Config) *Process {
	p := &Process{newProcess(xrayConfig)}
	runtime.SetFinalizer(p, stopProcess)
	return p
}

type process struct {
	mu   sync.RWMutex
	cmd  *exec.Cmd
	done chan struct{}

	version string
	apiPort int

	control net.Conn
	config  *Config
	lines   *queue.Queue
	exitErr error
}

func newProcess(config *Config) *process {
	return &process{
		version: "Unknown",
		config:  config,
		lines:   queue.New(100),
	}
}

func (p *process) IsRunning() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.isRunningLocked()
}

func (p *process) isRunningLocked() bool {
	if p.done == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *process) GetErr() error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.exitErr
}

func (p *process) GetResult() string {
	if err := p.GetErr(); p.lines.Empty() && err != nil {
		return err.Error()
	}
	items, _ := p.lines.TakeUntil(func(item interface{}) bool {
		return true
	})
	lines := make([]string, 0, len(items))
	for _, item := range items {
		lines = append(lines, item.(string))
	}
	return strings.Join(lines, "\n")
}

func (p *process) GetVersion() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.version
}

func (p *process) GetAPIPort() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.apiPort
}

func (p *Process) GetConfig() *Config {
	return p.config
}

func (p *process) refreshAPIPort() {
	for _, inbound := range p.config.InboundConfigs {
		if inbound.Tag == "api" {
			p.apiPort = inbound.Port
			break
		}
	}
}

func managedEnv(path string) []string {
	return append(os.Environ(), xuifeatures.ConfigEnv+"="+path, xuifeatures.AuditEnv+"="+config.GetAuditDir())
}

// Validate checks the bundled core and the proposed configuration while an
// existing process can still serve traffic.
func (p *process) Validate() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	version, err := exec.CommandContext(ctx, GetBinaryPath(), "version").Output()
	if err != nil {
		return fmt.Errorf("read Xray version: %w", err)
	}
	if !strings.Contains(string(version), xuifeatures.Marker) {
		return errors.New("Xray must be installed with the matching x-ui release")
	}
	candidate, err := writeConfig(p.config)
	if err != nil {
		return err
	}
	defer os.Remove(candidate)
	cmd := exec.CommandContext(ctx, GetBinaryPath(), "run", "-test", "-c", candidate)
	cmd.Env = managedEnv(candidate)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("Xray configuration check failed: %w: %s", err, bytes.TrimSpace(output))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if fields := strings.Fields(string(version)); len(fields) > 1 {
		p.version = fields[1]
	}
	return nil
}

func writeConfig(config *Config) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(GetConfigPath()), ".xray-config-*.json")
	if err != nil {
		return "", err
	}
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	encodeErr := encoder.Encode(config)
	closeErr := file.Close()
	if encodeErr != nil || closeErr != nil {
		_ = os.Remove(file.Name())
		if encodeErr != nil {
			return "", encodeErr
		}
		return "", closeErr
	}
	return file.Name(), nil
}

func (p *process) Start() (err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isRunningLocked() {
		return errors.New("xray is already running")
	}
	defer func() { p.exitErr = err }()
	if p.version == "Unknown" {
		return errors.New("Xray configuration must be validated before starting")
	}
	candidate, err := writeConfig(p.config)
	if err != nil {
		return err
	}
	defer os.Remove(candidate)
	configPath := GetConfigPath()
	if err := os.Rename(candidate, configPath); err != nil {
		return err
	}
	cmd := exec.Command(GetBinaryPath(), "run", "-c", configPath)
	control, child, err := controlPair()
	if err != nil {
		return err
	}
	defer child.Close()
	defer func() {
		if err != nil {
			control.Close()
		}
	}()
	cmd.ExtraFiles = []*os.File{child}
	cmd.Env = append(managedEnv(configPath), xuifeatures.ControlEnv+"=3")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		stdout.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		stdout.Close()
		stderr.Close()
		return err
	}
	p.control = control
	p.cmd = cmd
	done := make(chan struct{})
	p.done = done
	p.refreshAPIPort()

	var readers sync.WaitGroup
	readers.Add(2)
	for _, pipe := range []io.ReadCloser{stdout, stderr} {
		go func(pipe io.ReadCloser) {
			defer readers.Done()
			defer pipe.Close()
			reader := bufio.NewReaderSize(pipe, 8192)
			for {
				line, _, err := reader.ReadLine()
				if err != nil {
					return
				}
				if p.lines.Len() >= 100 {
					_, _ = p.lines.Get(1)
				}
				_ = p.lines.Put(string(line))
			}
		}(pipe)
	}
	go func() {
		readers.Wait()
		err := cmd.Wait()
		control.Close()
		p.mu.Lock()
		p.exitErr = err
		close(done)
		p.mu.Unlock()
	}()
	return nil
}

func (p *process) Stop() error {
	p.mu.RLock()
	if !p.isRunningLocked() {
		p.mu.RUnlock()
		return errors.New("xray is not running")
	}
	process, done := p.cmd.Process, p.done
	p.mu.RUnlock()

	if err := process.Signal(syscall.SIGTERM); err == nil {
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
			return nil
		case <-timer.C:
		}
	}
	if err := process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	<-done
	return nil
}

func (p *process) ActiveIPs(email string) ([]string, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.isRunningLocked() {
		return nil, nil
	}
	return xuifeatures.ReadActive(config.GetAuditDir(), p.cmd.Process.Pid, email)
}

func (p *process) GetTraffic(reset bool) ([]*Traffic, []*ClientTraffic, error) {
	port := p.GetAPIPort()
	if port == 0 {
		return nil, nil, common.NewError("xray api port wrong:", p.apiPort)
	}
	conn, err := grpc.Dial(fmt.Sprintf("127.0.0.1:%v", port), grpc.WithInsecure())
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()

	client := statsservice.NewStatsServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*10)
	defer cancel()
	request := &statsservice.QueryStatsRequest{
		Reset_: reset,
	}
	resp, err := client.QueryStats(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	tagTrafficMap := map[string]*Traffic{}
	emailTrafficMap := map[string]*ClientTraffic{}

	clientTraffics := make([]*ClientTraffic, 0)
	traffics := make([]*Traffic, 0)
	for _, stat := range resp.GetStat() {
		matchs := trafficRegex.FindStringSubmatch(stat.Name)
		if len(matchs) < 3 {

			matchs := ClientTrafficRegex.FindStringSubmatch(stat.Name)
			if len(matchs) < 3 {
				continue
			} else {

				isUser := matchs[1] == "user"
				email := matchs[2]
				isDown := matchs[3] == "downlink"
				if !isUser {
					continue
				}
				traffic, ok := emailTrafficMap[email]
				if !ok {
					traffic = &ClientTraffic{
						Email: email,
					}
					emailTrafficMap[email] = traffic
					clientTraffics = append(clientTraffics, traffic)
				}
				if isDown {
					traffic.Down = stat.Value
				} else {
					traffic.Up = stat.Value
				}

			}
			continue
		}
		isInbound := matchs[1] == "inbound"
		tag := matchs[2]
		isDown := matchs[3] == "downlink"
		if tag == "api" {
			continue
		}
		traffic, ok := tagTrafficMap[tag]
		if !ok {
			traffic = &Traffic{
				IsInbound: isInbound,
				Tag:       tag,
			}
			tagTrafficMap[tag] = traffic
			traffics = append(traffics, traffic)
		}
		if isDown {
			traffic.Down = stat.Value
		} else {
			traffic.Up = stat.Value
		}
	}

	return traffics, clientTraffics, nil
}
