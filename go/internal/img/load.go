package img

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// maxPixels stops a broken or enormous picture from using up the PC's memory.
const maxPixels = 100_000_000

// Load reads a picture file as red, green, blue, the right way up (phones save photos on their side with a note).
func Load(path string) (*Image, error) {
	name := filepath.Base(path)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("can't open image %s", name)
	}
	size, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || size.Width < 1 || size.Height < 1 || size.Width > maxPixels/size.Height {
		return nil, fmt.Errorf("can't open image %s", name)
	}
	pic, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("can't open image %s", name)
	}
	b := pic.Bounds()
	flat, ok := pic.(*image.NRGBA) // see-through parts keep their own colour, as OpenCV reads them
	if !ok || b.Min != (image.Point{}) {
		flat = image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(flat, flat.Bounds(), pic, b.Min, draw.Src)
	}
	out := New(b.Dx(), b.Dy(), 3)
	for y := range out.H {
		row := flat.Pix[y*flat.Stride:]
		for x := range out.W {
			copy(out.Pix[(y*out.W+x)*3:], row[x*4:x*4+3])
		}
	}
	return upright(out, orientation(data)), nil
}

// orientation is the EXIF note in a JPEG: 1 to 8, 1 = as it is.
func orientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	for at := 2; at+4 <= len(data) && data[at] == 0xFF && data[at+1] != 0xDA; {
		size := int(binary.BigEndian.Uint16(data[at+2:]))
		if size < 2 || at+2+size > len(data) {
			break
		}
		if body := data[at+4 : at+2+size]; data[at+1] == 0xE1 && bytes.HasPrefix(body, []byte("Exif\x00\x00")) {
			return exifOrientation(body[6:])
		}
		at += 2 + size
	}
	return 1
}

func exifOrientation(b []byte) int {
	var order binary.ByteOrder = binary.BigEndian
	if bytes.HasPrefix(b, []byte("II")) {
		order = binary.LittleEndian
	}
	if len(b) < 8 {
		return 1
	}
	at := uint64(order.Uint32(b[4:]))
	if at+2 > uint64(len(b)) {
		return 1
	}
	for i := range uint64(order.Uint16(b[at:])) {
		e := at + 2 + i*12
		if e+12 > uint64(len(b)) {
			break
		}
		if order.Uint16(b[e:]) == 0x0112 {
			if v := int(order.Uint16(b[e+8:])); v >= 1 && v <= 8 {
				return v
			}
		}
	}
	return 1
}

func upright(m *Image, note int) *Image {
	if note == 1 {
		return m
	}
	out := New(m.W, m.H, 3)
	if note >= 5 { // on its side
		out.W, out.H = m.H, m.W
	}
	for y := range out.H {
		for x := range out.W {
			sx, sy := x, y
			switch note {
			case 2:
				sx = m.W - 1 - x
			case 3:
				sx, sy = m.W-1-x, m.H-1-y
			case 4:
				sy = m.H - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, m.H-1-x
			case 7:
				sx, sy = m.W-1-y, m.H-1-x
			case 8:
				sx, sy = m.W-1-y, x
			}
			copy(out.Pix[(y*out.W+x)*3:][:3], m.Pix[(sy*m.W+sx)*3:])
		}
	}
	return out
}
