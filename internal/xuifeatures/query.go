package xuifeatures

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type Filter struct {
	From, Until                time.Time
	Client, Destination        string
	DestinationPort, LocalPort int
}

func (f Filter) matches(event Event) bool {
	if event.Time.Before(f.From) || !event.Time.Before(f.Until) {
		return false
	}
	if f.Client != "" && f.Client != event.Ref && f.Client != event.Email {
		return false
	}
	remote, remotePort, _ := net.SplitHostPort(event.Remote)
	if f.Destination != "" && f.Destination != event.Destination && f.Destination != remote {
		return false
	}
	if f.DestinationPort != 0 && f.DestinationPort != event.DestinationPort && strconv.Itoa(f.DestinationPort) != remotePort {
		return false
	}
	if f.LocalPort != 0 {
		_, port, _ := net.SplitHostPort(event.Local)
		return port == strconv.Itoa(f.LocalPort)
	}
	return true
}

// Query writes matching metadata as JSON lines. A crash or a concurrent append
// may truncate the last gzip member; complete lines remain searchable.
func Query(dir string, filter Filter, out io.Writer) error {
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	var partial []error
	for _, entry := range files {
		bucket, ok := segmentBucket(entry.Name())
		if !ok || !entry.Type().IsRegular() || !bucket.Before(filter.Until) || !bucket.Add(time.Hour).After(filter.From) {
			continue
		}
		err := searchFile(filepath.Join(dir, entry.Name()), filter, encoder)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			partial = append(partial, fmt.Errorf("%s: last compressed batch was incomplete", entry.Name()))
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: %w", entry.Name(), err)
		}
	}
	if len(partial) != 0 {
		return fmt.Errorf("%d audit segment(s) had an incomplete last batch, including %w", len(partial), partial[0])
	}
	return nil
}

func searchFile(path string, filter Filter, encoder *json.Encoder) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	zipper, err := gzip.NewReader(file)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	defer zipper.Close()
	lines := bufio.NewReader(zipper)
	for {
		line, readErr := lines.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			var event Event
			if err := json.Unmarshal(line, &event); err != nil {
				return err
			}
			if filter.matches(event) {
				if err := encoder.Encode(event); err != nil {
					return err
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}
