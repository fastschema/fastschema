package thumbnail

import (
	"image"
	"image/draw"
	"math"
)

// placement tells which part of an image is used, and how large it becomes.
type placement struct {
	crop          image.Rectangle
	width, height int
}

func place(canvas image.Rectangle, size Size) placement {
	width, height := float64(canvas.Dx()), float64(canvas.Dy())
	scaleX, scaleY := math.Inf(1), math.Inf(1)
	if size.Width > 0 {
		scaleX = float64(size.Width) / width
	}
	if size.Height > 0 {
		scaleY = float64(size.Height) / height
	}

	if !size.Cover {
		scale := min(scaleX, scaleY, 1)
		return placement{crop: canvas, width: scaled(width, scale), height: scaled(height, scale)}
	}

	scale := min(max(scaleX, scaleY), 1)
	p := placement{width: min(scaled(width, scale), size.Width), height: min(scaled(height, scale), size.Height)}
	cropWidth := max(min(scaled(float64(p.width), 1/scale), canvas.Dx()), p.width)
	cropHeight := max(min(scaled(float64(p.height), 1/scale), canvas.Dy()), p.height)
	p.crop = image.Rect(0, 0, cropWidth, cropHeight).
		Add(image.Pt((canvas.Dx()-cropWidth)/2, (canvas.Dy()-cropHeight)/2))

	return p
}

func scaled(length, scale float64) int {
	return max(int(math.Round(length*scale)), 1)
}

// resize makes a picture from a decoded image. Each pixel is the average of all pixels
// that it replaces. Only a few rows are converted at the same time, because the scalers of
// golang.org/x/image/draw need far more memory than the image. The canvas can be larger
// than the image, for the first frame of an animation.
func resize(source image.Image, canvas image.Rectangle, size Size) *image.RGBA {
	const stripHeight = 16
	p := place(canvas, size)
	picture := image.NewRGBA(image.Rect(0, 0, p.width, p.height))
	width, height := p.crop.Dx(), p.crop.Dy()
	columns := shares(width, p.width)
	strip := image.NewRGBA(image.Rect(0, 0, width, stripHeight))
	row, sums := make([]uint64, 4*p.width), make([]uint64, 4*p.width)
	rows := shares(height, p.height)
	area := uint64(width) * uint64(height)

	for y := range height {
		if y%stripHeight == 0 {
			clear(strip.Pix)
			draw.Draw(strip, strip.Rect, source, p.crop.Min.Add(image.Pt(0, y)), draw.Src)
		}
		scaleRow(row, strip.Pix[(y%stripHeight)*strip.Stride:], columns)

		share := rows[y]
		for i, value := range row {
			sums[i] += value * share.first
		}
		if !share.last {
			continue
		}
		pixels := picture.Pix[share.index*picture.Stride:]
		for i, value := range row {
			pixels[i] = uint8((sums[i] + area/2) / area)
			sums[i] = value * share.second
		}
	}

	return picture
}

// share tells how much of a pixel goes to the new pixel with the index, and how much to
// the next one.
type share struct {
	index         int
	first, second uint64
	last          bool // the new pixel is complete
}

// shares divides from pixels between to pixels, which are not more. A pixel counts as to,
// and a new pixel is complete with from, so there are no fractions.
func shares(from, to int) []share {
	result := make([]share, from)
	for i := range result {
		start, end := i*to, (i+1)*to
		index := start / from
		limit := (index + 1) * from
		result[i] = share{index: index, first: uint64(min(end, limit) - start), last: end >= limit}
		if end > limit {
			result[i].second = uint64(end - limit)
		}
	}

	return result
}

func scaleRow(row []uint64, pixels []uint8, columns []share) {
	clear(row)
	for x, column := range columns {
		pixel, target := pixels[4*x:4*x+4:4*x+4], row[4*column.index:]
		r, g, b, a := uint64(pixel[0]), uint64(pixel[1]), uint64(pixel[2]), uint64(pixel[3])
		target[0] += r * column.first
		target[1] += g * column.first
		target[2] += b * column.first
		target[3] += a * column.first
		if column.second > 0 {
			target[4] += r * column.second
			target[5] += g * column.second
			target[6] += b * column.second
			target[7] += a * column.second
		}
	}
}
