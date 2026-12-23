// Package probe reads the type, dimensions and duration of media files from
// their headers, without ffmpeg.
package probe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // decoders register themselves
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"

	_ "golang.org/x/image/webp"
)

// Info is what a file says about itself.
type Info struct {
	Mime          string
	Width, Height int
	Seconds       float64
}

const maxPixels = 60_000_000 // decoding takes 4 bytes per pixel

// File inspects the file at path.
func File(path string) (Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return Info{}, errors.New("it is empty")
	}
	head = head[:n]
	in := Info{Mime: http.DetectContentType(head)}
	if n >= 12 && string(head[4:8]) == "ftyp" {
		switch brand := string(head[8:12]); brand {
		case "heic", "heix", "mif1", "msf1", "hevc":
			return in, errors.New("it is a HEIC photo. Export it as JPEG first")
		case "avif", "avis":
			return in, errors.New("it is an AVIF image. Export it as JPEG first")
		case "qt  ":
			in.Mime = "video/quicktime"
		default:
			in.Mime = "video/mp4"
		}
		return in, mp4(f, &in)
	}
	if n >= 8 && (string(head[4:8]) == "moov" || string(head[4:8]) == "mdat" || string(head[4:8]) == "wide") {
		in.Mime = "video/quicktime"
		return in, mp4(f, &in)
	}
	switch in.Mime {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return in, err
		}
		c, _, err := image.DecodeConfig(f)
		if err != nil {
			return in, errors.New("the image is damaged")
		}
		in.Width, in.Height = c.Width, c.Height
		if c.Width*c.Height > maxPixels {
			return in, fmt.Errorf("the image has more than %d megapixels", maxPixels/1_000_000)
		}
		if in.Mime == "image/jpeg" && Orientation(path) >= 5 {
			in.Width, in.Height = in.Height, in.Width
		}
	}
	return in, nil
}

// mp4 walks the boxes of an MP4 or MOV file: moov/mvhd has the duration and
// moov/trak/tkhd the size and rotation of each track.
func mp4(f io.ReadSeeker, in *Info) error {
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	found := false
	err = boxes(f, 0, end, 0, func(kind string, body []byte) {
		switch kind {
		case "mvhd":
			found = true
			var scale, dur uint64
			if len(body) >= 32 && body[0] == 1 {
				scale, dur = uint64(binary.BigEndian.Uint32(body[20:])), binary.BigEndian.Uint64(body[24:])
			} else if len(body) >= 20 {
				scale, dur = uint64(binary.BigEndian.Uint32(body[12:])), uint64(binary.BigEndian.Uint32(body[16:]))
			}
			if scale > 0 {
				in.Seconds = float64(dur) / float64(scale)
			}
		case "tkhd":
			m := 40 // start of the 3x3 matrix
			if len(body) > 0 && body[0] == 1 {
				m = 52
			}
			if len(body) < m+44 {
				return
			}
			w, h := int(binary.BigEndian.Uint32(body[m+36:])>>16), int(binary.BigEndian.Uint32(body[m+40:])>>16)
			if w*h == 0 { // audio track
				return
			}
			if binary.BigEndian.Uint32(body[m:]) == 0 { // turned by 90 degrees
				w, h = h, w
			}
			in.Width, in.Height = w, h
		}
	})
	if err == nil && !found {
		err = errors.New("the video is incomplete")
	}
	return err
}

func boxes(f io.ReadSeeker, at, end int64, depth int, visit func(string, []byte)) error {
	for at+8 <= end {
		if _, err := f.Seek(at, io.SeekStart); err != nil {
			return err
		}
		var h [16]byte
		if _, err := io.ReadFull(f, h[:8]); err != nil {
			return err
		}
		size, head := int64(binary.BigEndian.Uint32(h[:4])), int64(8)
		kind := string(h[4:8])
		switch size {
		case 0:
			size = end - at
		case 1:
			if _, err := io.ReadFull(f, h[8:]); err != nil {
				return err
			}
			size, head = int64(binary.BigEndian.Uint64(h[8:])), 16
		}
		if size < head || at+size > end {
			return errors.New("the video is damaged or cut short")
		}
		switch kind {
		case "moov", "trak":
			if depth < 3 {
				if err := boxes(f, at+head, at+size, depth+1, visit); err != nil {
					return err
				}
			}
		case "mvhd", "tkhd":
			body := make([]byte, min(size-head, 256))
			if _, err := io.ReadFull(f, body); err != nil {
				return err
			}
			visit(kind, body)
		}
		at += size
	}
	return nil
}

// Orientation reads the EXIF orientation of a JPEG, 1 when it has none.
func Orientation(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 1
	}
	defer f.Close()
	b := make([]byte, 64<<10)
	n, _ := io.ReadFull(f, b)
	b = b[:n]
	if n < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 1
	}
	for i := 2; i+4 < n && b[i] == 0xFF; {
		size := int(binary.BigEndian.Uint16(b[i+2:]))
		if b[i+1] == 0xE1 && i+10+8 < n && string(b[i+4:i+8]) == "Exif" {
			t := b[i+10 : min(i+2+size, n)]
			if len(t) < 8 {
				return 1
			}
			var o binary.ByteOrder = binary.BigEndian
			if t[0] == 'I' {
				o = binary.LittleEndian
			}
			d := int(o.Uint32(t[4:]))
			if d < 8 || d+2 > len(t) {
				return 1
			}
			for k := range int(o.Uint16(t[d:])) {
				e := d + 2 + k*12
				if e+12 > len(t) {
					break
				}
				if o.Uint16(t[e:]) == 0x0112 {
					if v := int(o.Uint16(t[e+8:])); v >= 1 && v <= 8 {
						return v
					}
				}
			}
			return 1
		}
		if b[i+1] == 0xDA || size < 2 {
			break
		}
		i += 2 + size
	}
	return 1
}

// Turn applies an EXIF orientation, because re-encoding drops the tag.
func Turn(src *image.RGBA, orientation int) image.Image {
	if orientation < 2 || orientation > 8 {
		return src
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dw, dh := w, h
	if orientation >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range h {
		for x := range w {
			var X, Y int
			switch orientation {
			case 2:
				X, Y = w-1-x, y
			case 3:
				X, Y = w-1-x, h-1-y
			case 4:
				X, Y = x, h-1-y
			case 5:
				X, Y = y, x
			case 6:
				X, Y = h-1-y, x
			case 7:
				X, Y = h-1-y, w-1-x
			case 8:
				X, Y = y, w-1-x
			}
			s, d := src.PixOffset(x, y), dst.PixOffset(X, Y)
			copy(dst.Pix[d:d+4], src.Pix[s:s+4])
		}
	}
	return dst
}
