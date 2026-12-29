package thumbnail

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image"
	"image/color"
	"math/bits"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// The files here are complete and can be decoded, so only a limit of this package can be
// the reason if one is refused.

// jpegScan is a scan without any detail, for the components with these indexes.
type jpegScan struct {
	components         []int
	start, end         byte // of the coefficients
	highBits, lowBits  byte
	bitsPerBlock, runs int // runs is how many blocks 15 bits are for, instead of bitsPerBlock
}

func dcScan(high, low byte, components ...int) jpegScan {
	return jpegScan{components: components, highBits: high, lowBits: low, bitsPerBlock: 1}
}

func acScan(component int, start, end, high, low byte) jpegScan {
	return jpegScan{components: []int{component}, start: start, end: end, highBits: high, lowBits: low, runs: 1 << 14}
}

func sequentialScan(components ...int) jpegScan {
	return jpegScan{components: components, end: 63, bitsPerBlock: 2}
}

// grayJPEG returns an image with one color. All codes are zeros: no difference to the block
// before, and no other coefficients.
func grayJPEG(marker byte, width, height int, samplings []byte, scans ...jpegScan) []byte {
	segment := func(marker byte, data ...byte) []byte {
		return append([]byte{0xff, marker, byte((len(data) + 2) >> 8), byte(len(data) + 2)}, data...)
	}
	start := frameHeader(marker, width, height, samplings...)
	file := bytes.Clone(start[:2])
	if len(samplings) == 4 {
		file = append(file, segment(0xee, append([]byte("Adobe"), 0, 100, 0, 0, 0, 0, 0)...)...)
	}
	file = append(file, segment(0xdb, append([]byte{0}, bytes.Repeat([]byte{1}, 64)...)...)...)
	file = append(file, start[2:]...)
	table := func(class, symbol byte) []byte {
		return segment(0xc4, append(append([]byte{class, 1}, make([]byte, 15)...), symbol)...)
	}
	endOfBlock := byte(0)
	if marker == markerSOF2 {
		endOfBlock = 0xe0 // for 16384 blocks, if the next 14 bits are zeros
	}
	file = append(append(file, table(0x00, 0)...), table(0x10, endOfBlock)...)

	maxH, maxV := 1, 1
	for _, sampling := range samplings {
		maxH, maxV = max(maxH, int(sampling>>4)), max(maxV, int(sampling&15))
	}
	units := ((width + 8*maxH - 1) / (8 * maxH)) * ((height + 8*maxV - 1) / (8 * maxV))
	for _, scan := range scans {
		blocks, header := 0, []byte{byte(len(scan.components))}
		for _, i := range scan.components {
			blocks += units * int(samplings[i]>>4) * int(samplings[i]&15)
			header = append(header, byte(i+1), 0)
		}
		file = append(file, segment(markerSOS, append(header, scan.start, scan.end, scan.highBits<<4|scan.lowBits)...)...)
		bits := blocks * scan.bitsPerBlock
		if scan.runs > 0 {
			bits = (blocks/scan.runs + 1) * 15
		}
		file = append(file, make([]byte, bits/8+2)...)
	}
	return append(file, 0xff, markerEOI)
}

// usualScans are the scans that the common encoders write for a progressive image.
func usualScans(components int) []jpegScan {
	if components == 3 {
		return []jpegScan{
			dcScan(0, 1, 0, 1, 2), acScan(0, 1, 5, 0, 2), acScan(2, 1, 63, 0, 1), acScan(1, 1, 63, 0, 1),
			acScan(0, 6, 63, 0, 2), acScan(0, 1, 63, 2, 1), dcScan(1, 0, 0, 1, 2), acScan(2, 1, 63, 1, 0),
			acScan(1, 1, 63, 1, 0), acScan(0, 1, 63, 1, 0),
		}
	}
	all := []int{0, 1, 2, 3}[:components]
	scans := []jpegScan{dcScan(0, 1, all...)}
	for _, bounds := range [][4]byte{{1, 5, 0, 2}, {6, 63, 0, 2}, {1, 63, 2, 1}} {
		for _, i := range all {
			scans = append(scans, acScan(i, bounds[0], bounds[1], bounds[2], bounds[3]))
		}
	}
	scans = append(scans, dcScan(1, 0, all...))
	for _, i := range all {
		scans = append(scans, acScan(i, 1, 63, 1, 0))
	}
	return scans
}

func progressiveFile(width, height int, samplings ...byte) []byte {
	return grayJPEG(markerSOF2, width, height, samplings, usualScans(len(samplings))...)
}

// rgbFile returns an image whose colors are not converted from YCbCr, which an Adobe segment
// tells. The segment is before the frame header, or after it.
func rgbFile(marker byte, width, height int, isLate bool, samplings ...byte) []byte {
	scans := []jpegScan{sequentialScan(0), sequentialScan(1), sequentialScan(2)}
	if marker == markerSOF2 {
		scans = usualScans(3)
		if samplings[1] != 0x11 { // A scan can have at most 10 blocks for a unit.
			scans = slices.Concat([]jpegScan{dcScan(0, 0, 0), dcScan(0, 0, 1), dcScan(0, 0, 2)}, scans[1:6], scans[7:])
		}
	}
	file := grayJPEG(marker, width, height, samplings, scans...)
	at := 2
	if isLate {
		at = bytes.Index(file, []byte{0xff, markerSOS})
	}
	return slices.Insert(file, at, adobeSegment(0)...)
}

func adobeSegment(transform byte) []byte {
	return append([]byte("\xff\xee\x00\x0eAdobe\x00\x64\x00\x00\x00\x00"), transform)
}

// frameWithSides returns an animation whose frame has transparency and claims these sides.
func frameWithSides(width, height int) []byte {
	lossy := bytes.Clone(plainVP8(16, 16))
	binary.LittleEndian.PutUint16(lossy[6:], uint16(width))
	binary.LittleEndian.PutUint16(lossy[8:], uint16(height))
	chunks := append(webpChunk("ALPH", make([]byte, 50)), webpChunk("VP8 ", lossy)...)
	return riff(vp8x(1<<1|1<<4, 200, 200), animationFrame(0, 0, 48, 32, chunks))
}

// blackPNG returns an interlaced image.
func blackPNG(t testing.TB, width, height int, depth, colorType byte) []byte {
	t.Helper()
	channels := map[byte]int{0: 1, 2: 3, 6: 4}[colorType]
	rows := new(bytes.Buffer)
	writer := zlib.NewWriter(rows)
	for _, pass := range [][4]int{{0, 0, 8, 8}, {4, 0, 8, 8}, {0, 4, 4, 8}, {2, 0, 4, 4}, {0, 2, 2, 4}, {1, 0, 2, 2}, {0, 1, 1, 2}} {
		passWidth, passHeight := (width-pass[0]+pass[2]-1)/pass[2], (height-pass[1]+pass[3]-1)/pass[3]
		_, err := writer.Write(make([]byte, passHeight*(1+passWidth*channels*int(depth)/8)))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return bytes.Join([][]byte{
		pngStart(uint32(width), uint32(height), depth, colorType, 1), pngChunk("IDAT", rows.Bytes()), pngChunk("IEND", nil),
	}, nil)
}

func interlacedGIF(t testing.TB, picture *image.Paletted) []byte {
	t.Helper()
	size := picture.Rect.Size()
	file := encodeGIF(t, size, picture)
	frame := binary.LittleEndian.AppendUint16([]byte{0x2c, 0, 0, 0, 0}, uint16(size.X))
	at := bytes.Index(file, binary.LittleEndian.AppendUint16(frame, uint16(size.Y)))
	require.Positive(t, at)
	file[at+9] |= 0x40
	return file
}

// plainVP8 returns the data of a lossy WebP. A partition with zeros is valid for every size.
func plainVP8(width, height int) []byte {
	partition := ((width + 15) / 16) * ((height + 15) / 16) * 8
	first := min(partition+100, 1<<19-1)
	tag := first<<5 | 1<<4
	data := []byte{byte(tag), byte(tag >> 8), byte(tag >> 16), 0x9d, 0x01, 0x2a}
	data = binary.LittleEndian.AppendUint16(data, uint16(width))
	data = binary.LittleEndian.AppendUint16(data, uint16(height))
	return append(data, make([]byte, first+partition*8+100)...)
}

type bitWriter struct {
	data        []byte
	bits, count uint64
}

func (w *bitWriter) write(value, n uint64) {
	w.bits |= value << w.count
	for w.count += n; w.count >= 8; w.count -= 8 {
		w.data = append(w.data, byte(w.bits))
		w.bits >>= 8
	}
}

func (w *bitWriter) end() []byte {
	w.write(0, 7)
	return append(w.data, 0, 0, 0)
}

func newVP8L(width, height int) *bitWriter {
	w := &bitWriter{data: []byte{0x2f}}
	w.write(uint64(width-1), 14)
	w.write(uint64(height-1), 14)
	w.write(0, 1+3)
	return w
}

// codes writes five code tables with one symbol each.
func (w *bitWriter) codes(c color.NRGBA) {
	for _, symbol := range []uint8{c.G, c.R, c.B, c.A, 0} {
		w.write(1, 1)
		w.write(0, 1)
		w.write(1, 1)
		w.write(uint64(symbol), 8)
	}
}

// packedVP8L returns a lossless image with a palette of 16 colors. The decoder reads two
// pixels as one, and unpacks them into another image.
func packedVP8L(width, height int, c color.NRGBA) []byte {
	w := newVP8L(width, height)
	w.write(1, 1)
	w.write(3, 2) // a palette
	w.write(15, 8)
	w.write(0, 1)
	w.codes(c)
	w.write(0, 1)   // no other transformation
	w.write(0, 1+1) // no color cache and one group of tables
	w.codes(color.NRGBA{})
	return w.end()
}

// table writes a table with codes for all symbols. The first ones can be a bit shorter.
func (w *bitWriter) table(symbols int) {
	length := bits.Len(uint(symbols - 1))
	short := 1<<length - symbols
	w.write(0, 1)
	w.write(15, 4) // all 19 lengths of codes
	for _, symbol := range []int{17, 18, 0, 1, 2, 3, 4, 5, 16, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15} {
		switch symbol {
		case length, length - 1:
			w.write(2, 3)
		case 16:
			w.write(1, 3)
		default:
			w.write(0, 3)
		}
	}
	w.write(0, 1)
	for i, left := range []int{short, symbols - short} {
		for isFirst := true; left > 0; isFirst = false {
			if isFirst || left < 3 {
				w.reversed(uint64(2+i), 2)
				left--
				continue
			}
			repeat := min(left, 6)
			w.write(0, 1) // the last length again
			w.write(uint64(repeat-3), 2)
			left -= repeat
		}
	}
}

// tablesVP8L returns a small lossless image in which each tile has its own large tables.
func tablesVP8L(groups int) (data []byte, width, height int) {
	const columns = 52
	width, height = 4*columns, 4*((groups+columns-1)/columns)
	w := newVP8L(width, height)
	w.write(0, 1)
	w.write(1, 1)
	w.write(11, 4) // the largest color cache
	w.write(1, 1)
	w.write(0, 3) // tiles of 4 pixels

	w.write(0, 1)
	w.table(280) // green, the low byte of the group
	w.table(256) // red, the high byte
	for range 3 {
		w.write(1, 1)
		w.write(0, 1+1+1)
	}
	for tile := range columns * height / 4 {
		group := min(tile, groups-1)
		if low := uint64(group & 255); low < 232 {
			w.reversed(low, 8)
		} else {
			w.reversed(232+low, 9)
		}
		w.reversed(uint64(group>>8), 8)
	}

	for range groups {
		w.table(256 + 24 + 1<<11)
		for range 3 {
			w.table(256)
		}
		w.table(40)
	}
	return append(w.end(), make([]byte, width*height*5)...), width, height
}

func (w *bitWriter) reversed(code, length uint64) {
	for i := length; i > 0; i-- {
		w.write(code>>(i-1)&1, 1)
	}
}
