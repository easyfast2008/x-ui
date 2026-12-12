package json_util

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// Object retains raw values (including 64-bit counters) and rejects duplicate
// keys before encoding/json can silently pick the last one.
func Object(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errors.New("expected object")
	}
	raw := map[string]json.RawMessage{}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok || seen[strings.ToLower(key)] {
			return nil, errors.New("duplicate key")
		}
		seen[strings.ToLower(key)] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		raw[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return raw, nil
}
