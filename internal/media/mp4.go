package media

import (
	"encoding/binary"
	"iter"
	"strings"
	"time"
)

type box struct {
	kind string
	body []byte
	cut  bool
}

// A container may cross the boundary while some of its children fit.
// Walk only known container levels, never search inside media payloads.
func boxes(data []byte) iter.Seq[box] {
	return func(yield func(box) bool) {
		for len(data) >= 8 {
			header, size := uint64(8), uint64(binary.BigEndian.Uint32(data))
			switch size {
			case 0:
				size = uint64(len(data))
			case 1:
				if len(data) < 16 {
					return
				}
				header, size = 16, binary.BigEndian.Uint64(data[8:])
			}
			if size < header {
				return
			}
			end := min(size, uint64(len(data)))
			if !yield(box{string(data[4:8]), data[header:end], end != size}) {
				return
			}
			data = data[end:]
		}
	}
}

func (b box) child(kind string) box {
	for c := range boxes(b.body) {
		if c.kind == kind {
			return c
		}
	}
	return box{}
}

func (i *Info) mp4(data []byte) {
	for b := range boxes(data) {
		switch b.kind {
		case "ftyp":
			if len(b.body) < 8 {
				return
			}
			brand := string(b.body[:4])
			switch brand {
			case "M4A ", "M4B ":
				i.Format, i.MIMEType = "M4A", "audio/mp4"
			case "qt  ":
				i.Format, i.MIMEType = "MOV", "video/quicktime"
			case "heic", "heix", "mif1", "msf1", "avif", "avis":
				return
			default:
				i.Format, i.MIMEType = "MP4", "video/mp4"
			}
			i.text("major_brand", brand)
			i.Metadata["minor_version"] = binary.BigEndian.Uint32(b.body[4:])
			var brands []string
			for p := b.body[8:]; len(p) >= 4 && len(brands) < 64; p = p[4:] {
				brands = append(brands, strings.TrimSpace(string(p[:4])))
			}
			if len(brands) > 0 {
				i.Metadata["compatible_brands"] = brands
			}
		case "moov":
			for child := range boxes(b.body) {
				switch child.kind {
				case "mvhd":
					i.movieHeader(child.body)
				case "trak":
					i.track(child)
				case "udta":
					i.movieTags(child.child("meta"))
				case "meta":
					i.movieTags(child)
				}
			}
			return
		}
	}
}

func (i *Info) movieHeader(b []byte) {
	var created, duration uint64
	var scale uint32
	switch {
	case len(b) >= 20 && b[0] == 0:
		created = uint64(binary.BigEndian.Uint32(b[4:]))
		scale = binary.BigEndian.Uint32(b[12:])
		duration = uint64(binary.BigEndian.Uint32(b[16:]))
		if duration == 0xffffffff {
			duration = 0
		}
	case len(b) >= 32 && b[0] == 1:
		created = binary.BigEndian.Uint64(b[4:])
		scale = binary.BigEndian.Uint32(b[20:])
		duration = binary.BigEndian.Uint64(b[24:])
	default:
		return
	}
	// Movie timestamps count seconds from 1904. Zero is commonly unset.
	const epoch = 2082844800
	if created > 0 && created <= 253402300799+epoch {
		i.Metadata["creation_time"] = time.Unix(int64(created)-epoch, 0).UTC().Format(time.RFC3339)
	}
	if scale > 0 && duration > 0 && duration != ^uint64(0) {
		i.Metadata["duration_seconds"] = float64(duration) / float64(scale)
	}
}

func (i *Info) track(track box) {
	b := track.child("tkhd").body
	if len(b) > 0 && b[0] <= 1 {
		// Width and height are 16.16 fixed point. Version 1 widens three time fields.
		pos := 76 + 12*int(b[0])
		if len(b) >= pos+8 {
			w, h := binary.BigEndian.Uint16(b[pos:]), binary.BigEndian.Uint16(b[pos+4:])
			if w > 0 && h > 0 && i.Metadata["width"] == nil {
				i.Metadata["width"], i.Metadata["height"] = w, h
			}
		}
	}
	mdia := track.child("mdia")
	handler := mdia.child("hdlr").body
	desc := mdia.child("minf").child("stbl").child("stsd").body
	if len(handler) >= 12 && len(desc) >= 16 && binary.BigEndian.Uint32(desc[4:]) > 0 {
		switch string(handler[8:12]) {
		case "vide":
			i.text("video_codec", string(desc[12:16]))
		case "soun":
			i.text("audio_codec", string(desc[12:16]))
		}
	}
}

var movieTagNames = map[string]string{
	"\xa9nam": "title", "\xa9ART": "artist", "\xa9alb": "album", "aART": "album_artist",
	"\xa9day": "date", "\xa9gen": "genre", "\xa9cmt": "comment", "\xa9too": "encoder",
	"\xa9wrt": "composer", "cprt": "copyright", "desc": "description", "\xa9xyz": "location",
	"com.apple.quicktime.make": "make", "com.apple.quicktime.model": "model",
	"com.apple.quicktime.software": "software", "com.apple.quicktime.creationdate": "date",
	"com.apple.quicktime.location.ISO6709": "location", "com.apple.quicktime.title": "title",
	"com.apple.quicktime.artist": "artist", "com.apple.quicktime.description": "description",
}

func (i *Info) movieTags(meta box) {
	if len(meta.body) < 4 {
		return
	}
	meta.body = meta.body[4:] // FullBox version and flags
	// QuickTime uses one-based indices into the keys table in place of
	// iTunes four-character names. Never allocate from a declared count.
	var names []string
	if keys := meta.child("keys").body; len(keys) >= 8 {
		count := binary.BigEndian.Uint32(keys[4:])
		for key := range boxes(keys[8:]) {
			if key.cut || uint32(len(names)) >= count {
				break
			}
			names = append(names, movieTagNames[string(key.body)])
		}
	}
	for item := range boxes(meta.child("ilst").body) {
		key := movieTagNames[item.kind]
		if n := binary.BigEndian.Uint32([]byte(item.kind)); n > 0 && n <= uint32(len(names)) {
			key = names[n-1]
		}
		if key == "" {
			continue
		}
		value := item.child("data")
		if value.cut || len(value.body) < 8 {
			continue
		}
		switch binary.BigEndian.Uint32(value.body) {
		case 1:
			i.text(key, string(value.body[8:]))
		case 2:
			i.text(key, utf16Text(value.body[8:]))
		}
	}
}
