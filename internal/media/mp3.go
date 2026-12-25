package media

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

var id3Text = map[string]string{
	"TIT2": "title", "TPE1": "artist", "TALB": "album", "TPE2": "album_artist",
	"TRCK": "track", "TPOS": "disc", "TCON": "genre", "TYER": "year", "TDRC": "date",
	"TCOM": "composer", "TCOP": "copyright", "TENC": "encoded_by", "TSSE": "encoder",
	"TLEN": "length_ms", "TBPM": "bpm", "TIT1": "grouping", "TIT3": "subtitle",
	"TT2": "title", "TP1": "artist", "TAL": "album", "TP2": "album_artist",
	"TRK": "track", "TPA": "disc", "TCO": "genre", "TYE": "year", "TCM": "composer",
}

func (i *Info) mp3(data []byte) {
	// Only a complete file has a meaningful last 128 bytes.
	if !i.Partial && len(data) >= 128 {
		end := data[len(data)-128:]
		if string(end[:3]) == "TAG" {
			i.Metadata["id3_version"] = "1"
			i.text("title", latin1(end[3:33]))
			i.text("artist", latin1(end[33:63]))
			i.text("album", latin1(end[63:93]))
			i.text("year", latin1(end[93:97]))
		}
	}
	if len(data) >= 10 && string(data[:3]) == "ID3" {
		version, flags := data[3], data[5]
		size, ok := synchsafe(data[6:10])
		if !ok || version < 2 || version > 4 {
			return
		}
		i.Metadata["id3_version"] = fmt.Sprintf("2.%d.%d", version, data[4])
		end := 10 + size
		i.id3Frames(data[10:min(end, len(data))], version, flags)
		if version == 4 && flags&0x10 != 0 {
			end += 10 // footer
		}
		data = data[min(end, len(data)):]
	}
	if mp3Header(data) {
		// MPEG version bits 00, 10 and 11 mean 2.5, 2 and 1 respectively.
		version := data[1] >> 3 & 3
		rates := [...]int{44100, 48000, 32000}
		i.Metadata["sample_rate_hz"] = rates[data[2]>>2&3] / [4]int{4, 0, 2, 1}[version]
		i.Metadata["channels"] = 2
		if data[3]>>6 == 3 {
			i.Metadata["channels"] = 1
		}
	}
}

func mp3Header(b []byte) bool {
	return len(b) >= 4 && b[0] == 0xff && b[1]&0xe6 == 0xe2 && b[1]&0x18 != 0x08 &&
		b[2]&0x0c != 0x0c && b[2]>>4 != 15
}

// ID3 uses seven bits per byte for tag sizes and for v2.4 frame sizes.
func synchsafe(b []byte) (int, bool) {
	var n int
	for _, v := range b {
		if v >= 128 {
			return 0, false
		}
		n = n<<7 | int(v)
	}
	return n, true
}

func (i *Info) id3Frames(b []byte, version, flags byte) {
	if version < 4 && flags&0x80 != 0 {
		b = bytes.ReplaceAll(b, []byte{0xff, 0}, []byte{0xff})
	}
	if flags&0x40 != 0 {
		if len(b) < 4 || version == 2 {
			return
		}
		size := int64(binary.BigEndian.Uint32(b)) + 4
		if version == 4 {
			n, ok := synchsafe(b[:4])
			if !ok || n < 6 {
				return
			}
			size = int64(n)
		}
		if size > int64(len(b)) {
			return
		}
		b = b[size:]
	}
	for len(b) >= 6 && b[0] != 0 {
		var id string
		var size int64
		var frameFlags byte
		if version == 2 {
			id = string(b[:3])
			size = int64(binary.BigEndian.Uint32(b[2:6]) & 0xffffff)
			b = b[6:]
		} else {
			if len(b) < 10 {
				return
			}
			id, frameFlags = string(b[:4]), b[9]
			size = int64(binary.BigEndian.Uint32(b[4:8]))
			if version == 4 {
				n, ok := synchsafe(b[4:8])
				if !ok {
					return
				}
				size = int64(n)
			}
			b = b[10:]
		}
		if size < 1 || size > int64(len(b)) {
			return
		}
		frame := b[:size]
		b = b[size:]
		key := id3Text[id]
		if key == "" || (version == 3 && frameFlags != 0) || (version == 4 && frameFlags&^2 != 0) {
			continue
		}
		if version == 4 && (flags&0x80 != 0 || frameFlags&2 != 0) {
			frame = bytes.ReplaceAll(frame, []byte{0xff, 0}, []byte{0xff})
		}
		switch frame[0] {
		case 0:
			i.text(key, latin1(frame[1:]))
		case 1, 2:
			i.text(key, utf16Text(frame[1:]))
		case 3:
			i.text(key, string(frame[1:]))
		}
	}
}
