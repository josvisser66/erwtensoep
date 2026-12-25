package media

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"testing"
)

func TestPhotoMetadata(t *testing.T) {
	// A big-endian TIFF with IFD0 followed by an Exif IFD.
	tiff := []byte("MM\x00*\x00\x00\x00\x08" +
		"\x00\x03" +
		"\x01\x0f\x00\x02\x00\x00\x00\x06\x00\x00\x00\x32" +
		"\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00" +
		"\x87\x69\x00\x04\x00\x00\x00\x01\x00\x00\x00\x38" +
		"\x00\x00\x00\x00NIKON\x00" +
		"\x00\x02" +
		"\x88\x27\x00\x03\x00\x00\x00\x01\x01\x90\x00\x00" +
		"\x90\x03\x00\x02\x00\x00\x00\x14\x00\x00\x00\x56" +
		"\x00\x00\x00\x002024:05:06 07:08:09\x00")
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 18, 12)), nil); err != nil {
		t.Fatal(err)
	}
	app1 := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xe1}, uint16(len(tiff)+8))
	app1 = append(append(app1, "Exif\x00\x00"...), tiff...)
	data := append(app1, jpg.Bytes()[2:]...)
	for _, tc := range []struct {
		name, format string
		data         []byte
	}{
		{"camera.NEF", "NEF", tiff}, {"photo.jpg", "JPEG", data}, {"renamed.bin", "JPEG", data},
	} {
		got := Inspect(tc.name, 1<<24, tc.data)
		m := got.Metadata
		if got.Format != tc.format || !got.Partial || m["make"] != "NIKON" || m["orientation"] != int64(6) ||
			m["iso"] != int64(400) || m["date_time_original"] != "2024:05:06 07:08:09" {
			t.Fatalf("%s: %+v", tc.name, got)
		}
		if tc.format == "JPEG" && (m["width"] != 18 || m["height"] != 12) {
			t.Fatalf("dimensions: %v", m)
		}
	}
}

func TestID3Metadata(t *testing.T) {
	// Both text frames fit, the declared cover art does not.
	body := "TIT2\x00\x00\x00\x06\x00\x00\x00Caf\xe9\x00" +
		"TPE1\x00\x00\x00\x07\x00\x00\x01\xff\xfeA\x00B\x00" +
		"APIC\x00\x00\x02\x00\x00\x00\x00"
	for _, v := range []byte{3, 4} {
		data := append([]byte{'I', 'D', '3', v, 0, 0, 0, 0, 5, 0}, body...)
		got := Inspect("song.mp3", 2048, data)
		if got.Format != "MP3" || got.Metadata["title"] != "Café" || got.Metadata["artist"] != "AB" {
			t.Fatalf("ID3v2.%d: %+v", v, got)
		}
	}
	// A frame header without a tag still describes the audio stream.
	got := Inspect("song.mp3", 4000, []byte{0xff, 0xfb, 0x90, 0x00})
	if got.Metadata["sample_rate_hz"] != 44100 || got.Metadata["channels"] != 2 {
		t.Fatal(got)
	}
}

func atom(kind string, payload ...[]byte) []byte {
	body := bytes.Join(payload, nil)
	header := binary.BigEndian.AppendUint32(nil, uint32(8+len(body)))
	return append(append(header, kind...), body...)
}

func TestMovieMetadata(t *testing.T) {
	ftyp := atom("ftyp", []byte("isom\x00\x00\x00\x01mp42"))
	mvhd := make([]byte, 20)
	binary.BigEndian.PutUint32(mvhd[4:], 2082844801)
	binary.BigEndian.PutUint32(mvhd[12:], 1000)
	binary.BigEndian.PutUint32(mvhd[16:], 12500)
	tkhd := make([]byte, 84)
	binary.BigEndian.PutUint16(tkhd[76:], 1920)
	binary.BigEndian.PutUint16(tkhd[80:], 1080)
	title := atom("\xa9nam", atom("data", []byte("\x00\x00\x00\x01\x00\x00\x00\x00Trip")))
	meta := atom("meta", make([]byte, 4), atom("ilst", title))
	keys := atom("keys", []byte("\x00\x00\x00\x00\x00\x00\x00\x01"), atom("mdta", []byte("com.apple.quicktime.model")))
	model := atom("\x00\x00\x00\x01", atom("data", []byte("\x00\x00\x00\x01\x00\x00\x00\x00Camera")))
	camera := atom("meta", make([]byte, 4), keys, atom("ilst", model))
	data := append(ftyp, atom("moov", atom("mvhd", mvhd), atom("trak", atom("tkhd", tkhd)), camera, atom("udta", meta))...)
	got := Inspect("trip.mp4", int64(len(data)), data)
	m := got.Metadata
	if got.Format != "MP4" || got.Partial || m["major_brand"] != "isom" || m["title"] != "Trip" ||
		m["width"] != uint16(1920) || m["height"] != uint16(1080) || m["duration_seconds"] != 12.5 ||
		m["creation_time"] != "1970-01-01T00:00:01Z" || m["model"] != "Camera" {
		t.Fatal(got)
	}
	cut := Inspect("trip.mp4", int64(len(data)), data[:len(data)-1])
	if !cut.Partial || cut.Metadata["title"] != nil || cut.Metadata["duration_seconds"] != 12.5 {
		t.Fatal(cut)
	}
	late := Inspect("late.mp4", 1<<30, append(ftyp, atom("mdat", title)...))
	if !late.Partial || late.Metadata["major_brand"] != "isom" || late.Metadata["title"] != nil {
		t.Fatal(late)
	}
}

func FuzzInspect(f *testing.F) {
	for _, seed := range []string{
		"", "\xff\xd8\xff\xe1\xff\xffExif\x00\x00", "II*\x00\x08\x00\x00\x00\xff\xff",
		"ID3\x04\x00\x00\x7f\x7f\x7f\x7fTIT2\x7f\x7f\x7f\x7f\x00\x00",
		"\x00\x00\x00\x01ftyp\xff\xff\xff\xff\xff\xff\xff\xff",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		info := Inspect("test.nef", int64(len(data))+1, data)
		if !info.Partial || info.BytesRead != len(data) {
			t.Fatal("invalid prefix length")
		}
	})
}
