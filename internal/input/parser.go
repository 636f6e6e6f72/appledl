package input

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"

	"github.com/636f6e6e6f72/appledl/internal/model"
)

var empty = errors.New("no playlist entries")

// Read parses songs from r. name is the file name or path (or "-" for stdin)
// and selects the format: TXT, M3U, CSV, JSON, JSONL, Apple XML plist or
// property list. Input is limited to 64 MiB.
func Read(name string, r io.Reader) ([]model.Song, error) {
	const limit = 64 << 20
	b, e := io.ReadAll(io.LimitReader(r, limit+1))
	if e != nil || len(b) > limit {
		return nil, errors.New("unreadable input or larger than 64 MiB")
	}
	b = bytes.TrimSpace(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")))
	if len(b) == 0 {
		return nil, empty
	}
	ext := strings.ToLower(filepath.Ext(name))
	var out []model.Song
	switch {
	case ext == ".xml" || ext == ".plist" || b[0] == '<':
		return xmlTracks(b)
	case ext == ".json" || ext == ".jsonl" || b[0] == '{' || b[0] == '[' || b[0] == '"' && ext != ".csv" && json.Valid(b):
		dec := json.NewDecoder(bytes.NewReader(b))
		for {
			var raw json.RawMessage
			e := dec.Decode(&raw)
			if e == io.EOF {
				break
			}
			if e != nil {
				return nil, errors.New("invalid JSON input")
			}
			if e = entries(raw, &out); e != nil {
				return nil, e
			}
		}
	case ext == ".csv" || bytes.Contains(bytes.SplitN(b, []byte("\n"), 2)[0], []byte(",")):
		c := csv.NewReader(bytes.NewReader(b))
		c.FieldsPerRecord = -1
		c.TrimLeadingSpace = true
		for {
			row, e := c.Read()
			if e == io.EOF {
				break
			}
			if e != nil {
				return nil, errors.New("invalid CSV")
			}
			for _, v := range row {
				if strings.Contains(v, "://") {
					out = append(out, model.Song{URL: strings.TrimSpace(v)})
				}
			}
		}
	default:
		for _, line := range strings.Split(string(b), "\n") {
			v := strings.TrimSpace(line)
			if v != "" && !strings.HasPrefix(v, "#") {
				out = append(out, model.Song{URL: v})
			}
		}
	}
	if len(out) == 0 {
		return nil, empty
	}
	return out, nil
}

func entries(raw json.RawMessage, out *[]model.Song) error {
	if raw[0] == '[' {
		var rows []json.RawMessage
		if err := json.Unmarshal(raw, &rows); err != nil {
			return err
		}
		for _, r := range rows {
			if e := entries(r, out); e != nil {
				return e
			}
		}
		return nil
	}
	var s model.Song
	if raw[0] == '"' {
		return appendURL(raw, out)
	}
	var obj struct {
		model.Song
		Songs, Tracks, URLs json.RawMessage
	}
	if json.Unmarshal(raw, &obj) != nil {
		return errors.New("invalid song record")
	}
	for _, list := range []json.RawMessage{obj.Songs, obj.Tracks, obj.URLs} {
		if list != nil {
			return entries(list, out)
		}
	}
	s = obj.Song
	if s.URL == "" {
		return errors.New("JSON record missing URL")
	}
	*out = append(*out, s)
	return nil
}

func appendURL(raw json.RawMessage, out *[]model.Song) error {
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	*out = append(*out, model.Song{URL: v})
	return nil
}
