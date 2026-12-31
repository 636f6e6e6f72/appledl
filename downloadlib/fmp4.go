package downloadlib

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// Apple's enhanced-HLS AAC streams are fragmented MP4 encrypted with
// 'cbcs' (AES-CBC on whole 16-byte blocks, a plaintext tail, constant IV).
// The init segment declares two identical 'enca' sample descriptions: the
// first fragment of every track is encrypted with a fixed public "prefetch"
// key (description 1, so playback can start before a license arrives), and
// the remaining fragments with the licensed content key (description 2).
//
// mp4decrypt takes one key per track, so before running it the samples that
// use the prefetch key are re-encrypted under the licensed key. Apple's
// prefetch key is a protocol constant, not a user credential.

// prefetchKey is Apple's fixed HLS audio prefetch key (description 1).
var prefetchKey = []byte{
	0x32, 0xb8, 0xad, 0xe1, 0x76, 0x9e, 0x26, 0xb1,
	0xff, 0xb8, 0x98, 0x63, 0x52, 0x79, 0x3f, 0xc6,
}

// mp4SampleDesc is the protection information of one stsd sample entry.
type mp4SampleDesc struct {
	Scheme      string // "cbcs", "cenc", ... (empty when unprotected)
	Protected   bool
	PerSampleIV byte
	ConstantIV  []byte
	KID         [16]byte
}

// mp4Init is the part of an fMP4 init segment needed to decrypt samples.
type mp4Init struct {
	TrackID      uint32
	DefaultDesc  uint32 // trex default_sample_description_index (1-based)
	DefaultSize  uint32 // trex default_sample_size
	Descriptions []mp4SampleDesc
}

// usesPrefetchKey reports whether the stream has Apple's two-description CBCS
// layout, where description 1 is encrypted with the fixed prefetch key.
func (m *mp4Init) usesPrefetchKey() bool {
	if len(m.Descriptions) != 2 {
		return false
	}
	for _, d := range m.Descriptions {
		if !d.Protected || d.Scheme != "cbcs" {
			return false
		}
	}
	d := m.Descriptions[0]
	return d.PerSampleIV == 0 && len(d.ConstantIV) == aes.BlockSize
}

// walkBoxes calls fn for each ISO BMFF box in b.
func walkBoxes(b []byte, fn func(typ string, body []byte) error) error {
	for len(b) >= 8 {
		size := uint64(binary.BigEndian.Uint32(b[0:4]))
		typ := string(b[4:8])
		hdr := uint64(8)
		switch size {
		case 0:
			size = uint64(len(b))
		case 1:
			if len(b) < 16 {
				return fmt.Errorf("mp4: truncated %q box header", typ)
			}
			size = binary.BigEndian.Uint64(b[8:16])
			hdr = 16
		}
		if size < hdr || size > uint64(len(b)) {
			return fmt.Errorf("mp4: box %q size %d does not fit in %d bytes", typ, size, len(b))
		}
		if err := fn(typ, b[hdr:size]); err != nil {
			return err
		}
		b = b[size:]
	}
	return nil
}

// parseInitSegment extracts track and encryption parameters from an fMP4 init
// segment (ftyp + moov). Only audio sample entries (enca) carry encryption
// information that is understood here.
func parseInitSegment(data []byte) (*mp4Init, error) {
	init := &mp4Init{}
	found := false
	err := walkBoxes(data, func(typ string, body []byte) error {
		if typ != "moov" {
			return nil
		}
		return walkBoxes(body, func(typ string, body []byte) error {
			switch typ {
			case "trak":
				if err := parseTrak(init, body); err != nil {
					return err
				}
			case "mvex":
				return walkBoxes(body, func(typ string, body []byte) error {
					if typ != "trex" || len(body) < 24 {
						return nil
					}
					if binary.BigEndian.Uint32(body[4:8]) != init.TrackID {
						return nil
					}
					init.DefaultDesc = binary.BigEndian.Uint32(body[8:12])
					init.DefaultSize = binary.BigEndian.Uint32(body[16:20])
					return nil
				})
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if init.TrackID != 0 && len(init.Descriptions) > 0 {
		found = true
	}
	if !found {
		return nil, errors.New("mp4: no audio track with a sample description found")
	}
	if init.DefaultDesc == 0 {
		init.DefaultDesc = 1
	}
	return init, nil
}

func parseTrak(init *mp4Init, trak []byte) error {
	var trackID uint32
	var descs []mp4SampleDesc
	err := walkBoxes(trak, func(typ string, body []byte) error {
		switch typ {
		case "tkhd":
			if len(body) >= 4 {
				switch body[0] {
				case 0:
					if len(body) >= 16 {
						trackID = binary.BigEndian.Uint32(body[12:16])
					}
				case 1:
					if len(body) >= 24 {
						trackID = binary.BigEndian.Uint32(body[20:24])
					}
				}
			}
		case "mdia":
			return walkBoxes(body, func(typ string, body []byte) error {
				if typ != "minf" {
					return nil
				}
				return walkBoxes(body, func(typ string, body []byte) error {
					if typ != "stbl" {
						return nil
					}
					return walkBoxes(body, func(typ string, body []byte) error {
						if typ != "stsd" {
							return nil
						}
						var err error
						descs, err = parseStsd(body)
						return err
					})
				})
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Use the first track that has an (encrypted) audio sample description.
	if trackID != 0 && len(descs) > 0 && init.TrackID == 0 {
		init.TrackID = trackID
		init.Descriptions = descs
	}
	return nil
}

// parseStsd parses an stsd box body and returns one mp4SampleDesc per sample
// entry. Entries without a sinf box are unprotected.
func parseStsd(body []byte) ([]mp4SampleDesc, error) {
	if len(body) < 8 {
		return nil, errors.New("mp4: truncated stsd box")
	}
	count := binary.BigEndian.Uint32(body[4:8])
	rest := body[8:]
	var descs []mp4SampleDesc
	var err error
	walkBoxes(rest, func(typ string, payload []byte) error {
		d := mp4SampleDesc{}
		// Only encrypted audio entries are understood: an AudioSampleEntry
		// has 28 bytes (8 SampleEntry + 20 audio fields) before its children.
		if typ == "enca" && len(payload) >= 28 {
			if e := walkBoxes(payload[28:], func(typ string, p []byte) error {
				if typ != "sinf" {
					return nil
				}
				return parseSinf(&d, p)
			}); e != nil {
				err = e
				return e
			}
		}
		descs = append(descs, d)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if uint32(len(descs)) != count {
		return nil, fmt.Errorf("mp4: stsd declares %d entries, found %d", count, len(descs))
	}
	return descs, nil
}

func parseSinf(d *mp4SampleDesc, body []byte) error {
	return walkBoxes(body, func(typ string, p []byte) error {
		switch typ {
		case "schm":
			if len(p) >= 8 {
				d.Scheme = string(p[4:8])
			}
		case "schi":
			return walkBoxes(p, func(typ string, t []byte) error {
				if typ != "tenc" {
					return nil
				}
				return parseTenc(d, t)
			})
		}
		return nil
	})
}

// parseTenc parses a TrackEncryptionBox (version 0 or 1).
func parseTenc(d *mp4SampleDesc, body []byte) error {
	if len(body) < 24 {
		return errors.New("mp4: truncated tenc box")
	}
	version := body[0]
	d.Protected = body[6] != 0
	d.PerSampleIV = body[7]
	copy(d.KID[:], body[8:24])
	if d.PerSampleIV == 0 {
		if len(body) < 25 {
			return errors.New("mp4: truncated tenc constant IV size")
		}
		n := int(body[24])
		if n > 16 || len(body) < 25+n {
			return fmt.Errorf("mp4: invalid tenc constant IV size %d (version %d)", n, version)
		}
		d.ConstantIV = append([]byte(nil), body[25:25+n]...)
	}
	return nil
}

// cbcsRekeySample re-encrypts one encrypted sample for AES-CBC with a
// constant IV (Apple's cbcs audio layout): complete 16-byte blocks are
// chained from iv, a trailing partial block is plaintext and stays as is.
func cbcsRekeySample(sample []byte, oldKey, newKey, iv []byte) error {
	n := len(sample) / aes.BlockSize * aes.BlockSize
	if n == 0 {
		return nil
	}
	oldCipher, err := aes.NewCipher(oldKey)
	if err != nil {
		return err
	}
	newCipher, err := aes.NewCipher(newKey)
	if err != nil {
		return err
	}
	plain := make([]byte, n)
	cipher.NewCBCDecrypter(oldCipher, iv).CryptBlocks(plain, sample[:n])
	cipher.NewCBCEncrypter(newCipher, iv).CryptBlocks(sample[:n], plain)
	return nil
}

// rekeyPrefetchFragments rewrites, in place, every sample of the prefetch
// description (description 1) so that it is encrypted with contentKey instead
// of Apple's fixed prefetch key. It returns the number of samples rewritten.
// Fragments already encrypted with the licensed key (description 2) are left
// untouched.
func rekeyPrefetchFragments(path string, init *mp4Init, contentKey []byte) (int, error) {
	desc := init.Descriptions[0]
	iv := desc.ConstantIV
	if len(iv) != aes.BlockSize {
		return 0, fmt.Errorf("prefetch description has a %d-byte constant IV, want 16", len(iv))
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	fileSize := fi.Size()

	rekeyed := 0
	var pos int64
	hdr := make([]byte, 16)
	for pos+8 <= fileSize {
		if _, err := f.ReadAt(hdr[:8], pos); err != nil {
			return rekeyed, err
		}
		size := int64(binary.BigEndian.Uint32(hdr[0:4]))
		typ := string(hdr[4:8])
		hdrLen := int64(8)
		switch size {
		case 0:
			size = fileSize - pos
		case 1:
			if _, err := f.ReadAt(hdr[8:16], pos+8); err != nil {
				return rekeyed, err
			}
			size = int64(binary.BigEndian.Uint64(hdr[8:16]))
			hdrLen = 16
		}
		if size < hdrLen || pos+size > fileSize {
			return rekeyed, fmt.Errorf("mp4: box %q at %d has size %d beyond end of file", typ, pos, size)
		}
		if typ == "moof" {
			if size > 64<<20 {
				return rekeyed, fmt.Errorf("mp4: moof box of %d bytes is too large", size)
			}
			moof := make([]byte, size)
			if _, err := f.ReadAt(moof, pos); err != nil {
				return rekeyed, err
			}
			n, err := rekeyPrefetchMoof(f, pos, moof, hdrLen, fileSize, init, contentKey)
			if err != nil {
				return rekeyed, err
			}
			rekeyed += n
		}
		pos += size
	}
	return rekeyed, nil
}

// rekeyPrefetchMoof re-keys the samples of one moof box.
func rekeyPrefetchMoof(f *os.File, moofPos int64, moof []byte, hdrLen int64, fileSize int64, init *mp4Init, contentKey []byte) (int, error) {
	descIndex := init.DefaultDesc
	iv := init.Descriptions[0].ConstantIV
	type run struct {
		offset int64
		hasOff bool
		sizes  []uint32
	}
	var runs []run
	err := walkBoxes(moof[hdrLen:], func(typ string, traf []byte) error {
		if typ != "traf" {
			return nil
		}
		var defaultSize uint32
		descIndex = init.DefaultDesc
		defaultSize = init.DefaultSize
		var trafRuns []run
		err := walkBoxes(traf, func(typ string, body []byte) error {
			switch typ {
			case "tfhd":
				if len(body) < 8 {
					return errors.New("mp4: truncated tfhd box")
				}
				flags := binary.BigEndian.Uint32(body[0:4]) & 0xffffff
				off := 8 // fullbox + track_ID
				if flags&0x1 != 0 {
					off += 8 // base_data_offset
				}
				if flags&0x2 != 0 {
					if len(body) < off+4 {
						return errors.New("mp4: truncated tfhd sample_description_index")
					}
					descIndex = binary.BigEndian.Uint32(body[off : off+4])
					off += 4
				}
				if flags&0x8 != 0 {
					off += 4 // default_sample_duration
				}
				if flags&0x10 != 0 {
					if len(body) < off+4 {
						return errors.New("mp4: truncated tfhd default_sample_size")
					}
					defaultSize = binary.BigEndian.Uint32(body[off : off+4])
					off += 4
				}
			case "trun":
				if len(body) < 8 {
					return errors.New("mp4: truncated trun box")
				}
				flags := binary.BigEndian.Uint32(body[0:4]) & 0xffffff
				count := binary.BigEndian.Uint32(body[4:8])
				off := 8
				r := run{}
				if flags&0x1 != 0 {
					if len(body) < off+4 {
						return errors.New("mp4: truncated trun data_offset")
					}
					r.offset = moofPos + int64(int32(binary.BigEndian.Uint32(body[off:off+4])))
					r.hasOff = true
					off += 4
				}
				if flags&0x4 != 0 {
					off += 4 // first_sample_flags
				}
				for i := uint32(0); i < count; i++ {
					if flags&0x100 != 0 {
						off += 4 // sample_duration
					}
					if flags&0x200 != 0 {
						if len(body) < off+4 {
							return errors.New("mp4: truncated trun sample_size")
						}
						r.sizes = append(r.sizes, binary.BigEndian.Uint32(body[off:off+4]))
						off += 4
					} else {
						r.sizes = append(r.sizes, defaultSize)
					}
					if flags&0x400 != 0 {
						off += 4 // sample_flags
					}
					if flags&0x800 != 0 {
						off += 4 // sample_composition_time_offset
					}
				}
				trafRuns = append(trafRuns, r)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if descIndex != 1 {
			return nil // encrypted with the licensed key already
		}
		runs = append(runs, trafRuns...)
		return nil
	})
	if err != nil {
		return 0, err
	}
	if len(runs) == 0 {
		return 0, nil
	}

	// Samples without an explicit data_offset start at the mdat payload that
	// follows the moof (or continue where the previous run ended).
	next := moofPos + int64(len(moof)) + 8
	rekeyed := 0
	for _, r := range runs {
		off := r.offset
		if !r.hasOff {
			off = next
		}
		for _, sz := range r.sizes {
			if int64(sz) > 0 {
				if off < 0 || off+int64(sz) > fileSize {
					return rekeyed, fmt.Errorf("mp4: sample at %d (+%d bytes) is outside the file", off, sz)
				}
				buf := make([]byte, sz)
				if _, err := f.ReadAt(buf, off); err != nil {
					return rekeyed, err
				}
				if err := cbcsRekeySample(buf, prefetchKey, contentKey, iv); err != nil {
					return rekeyed, err
				}
				if _, err := f.WriteAt(buf, off); err != nil {
					return rekeyed, err
				}
				rekeyed++
			}
			off += int64(sz)
		}
		next = off
	}
	return rekeyed, nil
}

// initSegmentFromFile reads the boxes at the start of an fMP4 file through
// its moov box and returns the bytes needed by parseInitSegment.
func initSegmentFromFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []byte
	hdr := make([]byte, 16)
	for {
		if _, err := io.ReadFull(f, hdr[:8]); err != nil {
			return nil, errors.New("mp4: init segment has no moov box")
		}
		size := int64(binary.BigEndian.Uint32(hdr[0:4]))
		typ := string(hdr[4:8])
		hdrLen := int64(8)
		if size == 1 {
			if _, err := io.ReadFull(f, hdr[8:16]); err != nil {
				return nil, err
			}
			size = int64(binary.BigEndian.Uint64(hdr[8:16]))
			hdrLen = 16
		}
		if size < hdrLen || size > 64<<20 {
			return nil, fmt.Errorf("mp4: bad box %q size %d in init segment", typ, size)
		}
		body := make([]byte, size-hdrLen)
		if _, err := io.ReadFull(f, body); err != nil {
			return nil, err
		}
		box := make([]byte, 8+len(body))
		binary.BigEndian.PutUint32(box[0:4], uint32(len(box)))
		copy(box[4:8], typ)
		copy(box[8:], body)
		out = append(out, box...)
		if typ == "moov" {
			return out, nil
		}
	}
}
