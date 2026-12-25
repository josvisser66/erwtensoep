// Package media inspects a file prefix. Decoders never have access to the
// archive or a way to fetch additional bytes.
package media

import (
	"bytes"
	"net/http"
	"path"
	"strings"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

type Info struct {
	Path      string         `json:"path"`
	Size      int64          `json:"size"`
	BytesRead int            `json:"bytes_read"`
	Partial   bool           `json:"partial"`
	Format    string         `json:"format"`
	MIMEType  string         `json:"mime_type"`
	Metadata  map[string]any `json:"metadata"`
}

// Inspect returns the complete fields available in the prefix, even if a
// later tag or container crosses the block boundary.
func Inspect(name string, size int64, data []byte) Info {
	info := Info{Path: name, Size: size, BytesRead: len(data), Partial: int64(len(data)) < size,
		Metadata: make(map[string]any)}
	mime, _, _ := strings.Cut(http.DetectContentType(data), ";")
	info.Format, info.MIMEType = "unknown", mime
	switch {
	case size == 0:
		info.Format, info.MIMEType = "empty", "application/octet-stream"
	case bytes.HasPrefix(data, []byte("II*\x00")) || bytes.HasPrefix(data, []byte("MM\x00*")):
		info.Format, info.MIMEType = "TIFF", "image/tiff"
		if strings.EqualFold(path.Ext(name), ".nef") {
			info.Format, info.MIMEType = "NEF", "image/x-nikon-nef"
		}
		info.image(data)
	case mime == "image/jpeg" || mime == "image/png" || mime == "image/gif" || mime == "image/webp":
		info.Format = strings.ToUpper(strings.TrimPrefix(mime, "image/"))
		info.image(data)
	case len(data) >= 12 && string(data[4:8]) == "ftyp":
		info.mp4(data)
	case bytes.HasPrefix(data, []byte("ID3")) || mp3Header(data):
		info.Format, info.MIMEType = "MP3", "audio/mpeg"
		info.mp3(data)
	}
	return info
}

func (i *Info) text(key, value string) {
	value = strings.TrimSpace(strings.Trim(value, "\x00"))
	if value != "" {
		i.Metadata[key] = strings.ToValidUTF8(value, "\uFFFD")
	}
}

func latin1(data []byte) string {
	s, _ := charmap.ISO8859_1.NewDecoder().Bytes(data)
	return string(s)
}

func utf16Text(data []byte) string {
	s, _ := unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder().Bytes(data)
	return string(s)
}
