package downloadlib

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// HLS playlist parsing. Apple serves full tracks as fragmented MP4 over HLS:
// a master playlist lists variants, and each variant's media playlist points
// at an fMP4 init segment (#EXT-X-MAP) and the media segments, often as
// #EXT-X-BYTERANGE slices of one resource.

// MasterVariant is one #EXT-X-STREAM-INF entry of an HLS master playlist.
type MasterVariant struct {
	URL       string
	Bandwidth int
	Codecs    string
	Audio     string
}

// MasterPlaylist is a parsed HLS master playlist.
type MasterPlaylist struct {
	Variants []MasterVariant
}

// First returns the first variant, which is the one Apple orders first.
func (m *MasterPlaylist) First() (*MasterVariant, error) {
	if len(m.Variants) == 0 {
		return nil, errors.New("hls: master playlist has no #EXT-X-STREAM-INF variants")
	}
	return &m.Variants[0], nil
}

// ByteRange is a sub-range of a resource, in bytes.
type ByteRange struct {
	Offset int64
	Length int64
}

// Segment is one resource (or byte range of one) to download.
type Segment struct {
	URL   string
	Range *ByteRange // nil means the whole resource
}

// Key is one #EXT-X-KEY entry.
type Key struct {
	Method    string
	URI       string
	KeyFormat string
	IV        string
}

// MediaPlaylist is a parsed HLS media playlist.
type MediaPlaylist struct {
	Keys     []Key
	Init     *Segment // #EXT-X-MAP, nil when absent
	Segments []Segment
	EndList  bool
}

// playlistLines splits an M3U8 document into trimmed lines.
func playlistLines(data []byte) []string {
	s := strings.TrimPrefix(string(data), "\ufeff")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(strings.TrimSuffix(l, "\r"))
	}
	return lines
}

func checkHeader(lines []string, kind string) error {
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "#EXTM3U") {
		return fmt.Errorf("hls: %s does not start with #EXTM3U", kind)
	}
	return nil
}

// parseAttributes parses an HLS attribute list such as
// `METHOD=SAMPLE-AES,URI="skd://...",KEYFORMAT="com.apple.streamingkeydelivery"`.
// Quoted values may contain commas and equals signs.
func parseAttributes(s string) (map[string]string, error) {
	attrs := make(map[string]string)
	for {
		s = strings.TrimLeft(s, " \t,")
		if s == "" {
			return attrs, nil
		}
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("hls: malformed attribute list near %q", s)
		}
		key := strings.TrimSpace(s[:eq])
		s = s[eq+1:]
		var val string
		if strings.HasPrefix(s, `"`) {
			end := strings.IndexByte(s[1:], '"')
			if end < 0 {
				return nil, fmt.Errorf("hls: unterminated quoted value for %s", key)
			}
			val = s[1 : 1+end]
			s = s[2+end:]
			s = strings.TrimLeft(s, " \t")
			if s != "" {
				if s[0] != ',' {
					return nil, fmt.Errorf("hls: expected comma after attribute %s", key)
				}
				s = s[1:]
			}
		} else {
			if comma := strings.IndexByte(s, ','); comma >= 0 {
				val, s = s[:comma], s[comma+1:]
			} else {
				val, s = s, ""
			}
			val = strings.TrimSpace(val)
		}
		attrs[key] = val
	}
}

// resolveURL resolves ref against the playlist's own URL.
func resolveURL(base *url.URL, ref string) (string, error) {
	r, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", fmt.Errorf("hls: bad segment URI %q: %w", ref, err)
	}
	return base.ResolveReference(r).String(), nil
}

// ParseMasterPlaylist parses an HLS master playlist. baseURL is the URL the
// playlist was fetched from; relative variant URIs are resolved against it.
func ParseMasterPlaylist(baseURL string, data []byte) (*MasterPlaylist, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("hls: bad base URL %q: %w", baseURL, err)
	}
	lines := playlistLines(data)
	if err := checkHeader(lines, "master playlist"); err != nil {
		return nil, err
	}
	m := &MasterPlaylist{}
	var pending *MasterVariant
	for _, line := range lines {
		switch {
		case line == "":
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"):
			attrs, err := parseAttributes(strings.TrimPrefix(line, "#EXT-X-STREAM-INF:"))
			if err != nil {
				return nil, err
			}
			v := MasterVariant{Codecs: attrs["CODECS"], Audio: attrs["AUDIO"]}
			if bw, err := strconv.Atoi(attrs["BANDWIDTH"]); err == nil {
				v.Bandwidth = bw
			}
			pending = &v
		case strings.HasPrefix(line, "#"):
			// Other tags and comments.
		default:
			if pending == nil {
				continue // URI without a preceding #EXT-X-STREAM-INF
			}
			u, err := resolveURL(base, line)
			if err != nil {
				return nil, err
			}
			pending.URL = u
			m.Variants = append(m.Variants, *pending)
			pending = nil
		}
	}
	return m, nil
}

// ParseMediaPlaylist parses an HLS media playlist. baseURL is the URL the
// playlist was fetched from; relative URIs are resolved against it.
//
// Supported tags: #EXT-X-KEY, #EXT-X-MAP (with optional BYTERANGE),
// #EXT-X-BYTERANGE (with or without an explicit offset) and #EXT-X-ENDLIST.
func ParseMediaPlaylist(baseURL string, data []byte) (*MediaPlaylist, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("hls: bad base URL %q: %w", baseURL, err)
	}
	lines := playlistLines(data)
	if err := checkHeader(lines, "media playlist"); err != nil {
		return nil, err
	}

	p := &MediaPlaylist{}
	var pending *ByteRange // an #EXT-X-BYTERANGE waiting for its URI line
	var lastRangeEnd int64
	var lastRangeURL string

	for _, line := range lines {
		switch {
		case line == "":
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			attrs, err := parseAttributes(strings.TrimPrefix(line, "#EXT-X-KEY:"))
			if err != nil {
				return nil, err
			}
			p.Keys = append(p.Keys, Key{
				Method:    attrs["METHOD"],
				URI:       attrs["URI"],
				KeyFormat: attrs["KEYFORMAT"],
				IV:        attrs["IV"],
			})
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			attrs, err := parseAttributes(strings.TrimPrefix(line, "#EXT-X-MAP:"))
			if err != nil {
				return nil, err
			}
			if attrs["URI"] == "" {
				return nil, errors.New("hls: #EXT-X-MAP without URI")
			}
			u, err := resolveURL(base, attrs["URI"])
			if err != nil {
				return nil, err
			}
			seg := &Segment{URL: u}
			if br := attrs["BYTERANGE"]; br != "" {
				r, err := parseByteRangeSpec(br)
				if err != nil {
					return nil, fmt.Errorf("hls: #EXT-X-MAP BYTERANGE: %w", err)
				}
				if r.Offset < 0 {
					r.Offset = 0
				}
				seg.Range = r
			}
			if p.Init == nil {
				p.Init = seg
			}
		case strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			spec := strings.TrimSpace(strings.TrimPrefix(line, "#EXT-X-BYTERANGE:"))
			r, err := parseByteRangeSpec(spec)
			if err != nil {
				return nil, fmt.Errorf("hls: #EXT-X-BYTERANGE: %w", err)
			}
			pending = r
		case strings.HasPrefix(line, "#EXT-X-ENDLIST"):
			p.EndList = true
		case strings.HasPrefix(line, "#"):
			// Other tags: EXTINF, TARGETDURATION, MEDIA-SEQUENCE, ...
		default:
			u, err := resolveURL(base, line)
			if err != nil {
				return nil, err
			}
			seg := Segment{URL: u}
			if r := pending; r != nil {
				pending = nil
				if r.Offset < 0 {
					// "If o is not present, the sub-range begins at the
					// next byte following the sub-range of the previous
					// media segment." That only makes sense for the same
					// resource; anything else starts at zero.
					if lastRangeURL == u {
						r.Offset = lastRangeEnd
					} else {
						r.Offset = 0
					}
				}
				lastRangeURL, lastRangeEnd = u, r.Offset+r.Length
				seg.Range = r
			}
			p.Segments = append(p.Segments, seg)
		}
	}
	if len(p.Segments) == 0 {
		return nil, errors.New("hls: media playlist has no segments")
	}
	return p, nil
}

// parseByteRangeSpec parses `n[@o]`. A missing offset is returned as -1 so
// the caller can fill it in once the resource URI is known.
func parseByteRangeSpec(spec string) (*ByteRange, error) {
	lenStr, offStr, hasOff := strings.Cut(spec, "@")
	n, err := strconv.ParseInt(strings.TrimSpace(lenStr), 10, 64)
	if err != nil || n <= 0 {
		return nil, fmt.Errorf("bad byte range %q", spec)
	}
	r := &ByteRange{Length: n, Offset: -1}
	if hasOff {
		o, err := strconv.ParseInt(strings.TrimSpace(offStr), 10, 64)
		if err != nil || o < 0 {
			return nil, fmt.Errorf("bad byte range offset in %q", spec)
		}
		r.Offset = o
	}
	return r, nil
}

const widevineKeyFormat = "urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"

// placeholderKeyID is the key id of Apple's sample-key placeholder
// ("s1/e1   "), which the first #EXT-X-KEY block uses for the init segment.
var placeholderKeyID = [16]byte{
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	's', '1', '/', 'e', '1', ' ', ' ', ' ',
}

// WidevineKey describes the Widevine content key Apple lists in the media
// playlist.
type WidevineKey struct {
	PSSH  []byte   // PSSH box (or raw WidevinePsshData) as decoded from the URI
	URI   string   // HLS key URI normalised to data:;base64,<base64>
	KeyID [16]byte // content key id
	Data  []byte   // WidevinePsshData blob wrapping the key id
}

// Widevine returns the Widevine key description, or nil when the playlist
// carries no Widevine #EXT-X-KEY.
//
// Apple lists a placeholder key ("s1/e1") for the init segment and then the
// real key for the media segments, so placeholders are skipped in favour of
// the real key and only used if nothing better exists.
func (p *MediaPlaylist) Widevine() (*WidevineKey, error) {
	var placeholder *WidevineKey
	var firstErr error
	for _, k := range p.Keys {
		if !strings.EqualFold(k.KeyFormat, widevineKeyFormat) {
			continue
		}
		raw, err := decodeKeyURIData(k.URI)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("hls: #EXT-X-KEY Widevine URI: %w", err)
			}
			continue
		}
		info, err := ParsePSSH(raw)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("hls: #EXT-X-KEY Widevine PSSH: %w", err)
			}
			continue
		}
		cand := &WidevineKey{
			PSSH:  raw,
			URI:   "data:;base64," + base64.StdEncoding.EncodeToString(raw),
			KeyID: info.KeyIDs[0],
			Data:  info.Data,
		}
		if cand.KeyID != placeholderKeyID {
			return cand, nil
		}
		if placeholder == nil {
			placeholder = cand
		}
	}
	if placeholder != nil {
		return placeholder, nil
	}
	return nil, firstErr
}

// decodeKeyURIData decodes the payload of a data: URI, or returns a raw
// skd://-style URI unchanged.
func decodeKeyURIData(uri string) ([]byte, error) {
	if uri == "" {
		return nil, errors.New("empty URI")
	}
	if !strings.HasPrefix(uri, "data:") {
		return []byte(uri), nil
	}
	comma := strings.IndexByte(uri, ',')
	if comma < 0 {
		return nil, fmt.Errorf("data URI without payload: %q", uri)
	}
	payload := uri[comma+1:]
	if strings.Contains(uri[:comma], ";base64") {
		raw, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			// Tolerate missing padding and URL-safe encodings.
			raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(payload, "="))
			if err != nil {
				return nil, fmt.Errorf("decode base64 payload: %w", err)
			}
		}
		return raw, nil
	}
	return []byte(payload), nil
}
