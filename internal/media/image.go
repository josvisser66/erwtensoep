package media

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	"github.com/jotadrilo/exif"
)

func (i *Info) image(data []byte) {
	// DecodeConfig reads image dimensions without allocating a pixel buffer.
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		i.Metadata["width"], i.Metadata["height"] = cfg.Width, cfg.Height
	}
	x, err := exif.Parse(data)
	if err != nil {
		return
	}
	if w, h, ok := x.Dimensions(); ok && i.Metadata["width"] == nil {
		i.Metadata["width"], i.Metadata["height"] = w, h
	}
	if gps, ok := x.GPS(); ok {
		i.Metadata["gps_latitude"], i.Metadata["gps_longitude"] = gps.Latitude, gps.Longitude
		if gps.HasAltitude {
			i.Metadata["gps_altitude_m"] = gps.Altitude
		}
	}
	for tag := range x.Tags() {
		if tag.IFD != exif.IFD0 && tag.IFD != exif.ExifIFD {
			continue
		}
		key := photoTags[tag.ID]
		if key == "" || !tag.Valid() || i.Metadata[key] != nil {
			continue
		}
		switch tag.Type {
		case exif.ASCII:
			if value, err := tag.Text(); err == nil {
				i.text(key, value)
			}
		case exif.Rational, exif.SRational:
			n, d, err := tag.Rat(0)
			if err != nil || d == 0 {
				continue
			}
			if tag.ID == exif.TagExposureTime {
				i.Metadata[key] = fmt.Sprintf("%d/%d", n, d)
			} else {
				i.Metadata[key] = float64(n) / float64(d)
			}
		default:
			if value, err := tag.Int(0); err == nil {
				i.Metadata[key] = value
			}
		}
	}
}

// Keep scalar photo tags. Skip binary previews, raw sensor data and
// vendor-specific maker notes, which can be large even in a small prefix.
var photoTags = map[uint16]string{
	exif.TagImageDescription: "description", exif.TagMake: "make", exif.TagModel: "model",
	exif.TagOrientation: "orientation", exif.TagSoftware: "software", exif.TagDateTime: "date_time",
	exif.TagArtist: "artist", exif.TagCopyright: "copyright", exif.TagExposureTime: "exposure_time",
	exif.TagFNumber: "f_number", exif.TagISOSpeedRatings: "iso", exif.TagDateTimeOriginal: "date_time_original",
	exif.TagDateTimeDigitized: "date_time_digitized", exif.TagOffsetTimeOriginal: "offset_time_original",
	exif.TagSubSecTimeOriginal: "sub_sec_time_original", exif.TagFocalLength: "focal_length_mm",
	exif.TagLensMake: "lens_make", exif.TagLensModel: "lens_model",
	exif.TagBodySerialNumber: "body_serial_number", exif.TagCameraOwnerName: "camera_owner",
	0x8822: "exposure_program", 0x9204: "exposure_bias", 0x9207: "metering_mode",
	0x9208: "light_source", 0x9209: "flash", 0xa403: "white_balance", 0xa405: "focal_length_35mm",
}
