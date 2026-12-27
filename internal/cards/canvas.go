package cards

import (
	"image"
	"image/color"
	"image/draw"
	"math"

	"golang.org/x/image/vector"
)

// scale — пікселів зображення на одну одиницю макета: 346 одиниць дають 1038 пікселів, як на екрані з щільністю 3x.
const scale = 3

type point struct{ x, y float64 }

type pathOp struct {
	kind byte
	args [3]point
}

// path — контури в пікселях зображення.
type path struct{ ops []pathOp }

func (p *path) moveTo(a point)       { p.ops = append(p.ops, pathOp{'M', [3]point{a}}) }
func (p *path) lineTo(a point)       { p.ops = append(p.ops, pathOp{'L', [3]point{a}}) }
func (p *path) quadTo(a, b point)    { p.ops = append(p.ops, pathOp{'Q', [3]point{a, b}}) }
func (p *path) cubeTo(a, b, c point) { p.ops = append(p.ops, pathOp{'C', [3]point{a, b, c}}) }

func (p *path) polygon(points ...point) {
	p.moveTo(points[0])
	for _, next := range points[1:] {
		p.lineTo(next)
	}
	p.lineTo(points[0])
}

// circle обходить коло в тому самому напрямку, що й відрізки stroke, щоб перекриття не вирізалися.
func (p *path) circle(center point, radius float64) {
	const steps = 24
	ring := make([]point, steps)
	for i := range ring {
		angle := -2 * math.Pi * float64(i) / steps
		ring[i] = point{center.x + radius*math.Cos(angle), center.y + radius*math.Sin(angle)}
	}
	p.polygon(ring...)
}

// stroke будує ламану з круглими кінцями та згинами. Усі частини мають один напрямок обходу, тому перекриття не вирізаються.
func (p *path) stroke(points []point, width float64) {
	half := width / 2
	for i, current := range points {
		p.circle(current, half)
		if i == 0 {
			continue
		}
		previous := points[i-1]
		length := math.Hypot(current.x-previous.x, current.y-previous.y)
		if length == 0 {
			continue
		}
		nx, ny := -(current.y-previous.y)/length*half, (current.x-previous.x)/length*half
		p.polygon(
			point{previous.x + nx, previous.y + ny}, point{current.x + nx, current.y + ny},
			point{current.x - nx, current.y - ny}, point{previous.x - nx, previous.y - ny},
		)
	}
}

func (p *path) bounds() image.Rectangle {
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, op := range p.ops {
		count := map[byte]int{'M': 1, 'L': 1, 'Q': 2, 'C': 3}[op.kind]
		for _, a := range op.args[:count] {
			minX, maxX = min(minX, a.x), max(maxX, a.x)
			minY, maxY = min(minY, a.y), max(maxY, a.y)
		}
	}
	if minX > maxX {
		return image.Rectangle{}
	}
	return image.Rect(int(math.Floor(minX)), int(math.Floor(minY)), int(math.Ceil(maxX))+1, int(math.Ceil(maxY))+1)
}

func (p *path) rasterize(area image.Rectangle) *vector.Rasterizer {
	raster := vector.NewRasterizer(area.Dx(), area.Dy())
	x := func(a point) float32 { return float32(a.x - float64(area.Min.X)) }
	y := func(a point) float32 { return float32(a.y - float64(area.Min.Y)) }
	for _, op := range p.ops {
		a, b, c := op.args[0], op.args[1], op.args[2]
		switch op.kind {
		case 'M':
			raster.MoveTo(x(a), y(a))
		case 'L':
			raster.LineTo(x(a), y(a))
		case 'Q':
			raster.QuadTo(x(a), y(a), x(b), y(b))
		case 'C':
			raster.CubeTo(x(a), y(a), x(b), y(b), x(c), y(c))
		}
	}
	return raster
}

// canvas малює в координатах макета.
type canvas struct{ pixels *image.RGBA }

func newCanvas(width, height float64, background color.NRGBA) *canvas {
	bounds := image.Rect(0, 0, int(width*scale), int(height*scale))
	pixels := image.NewRGBA(bounds)
	draw.Draw(pixels, bounds, image.NewUniform(background), image.Point{}, draw.Src)
	return &canvas{pixels: pixels}
}

func (c *canvas) fill(shape path, ink color.NRGBA) {
	area := shape.bounds()
	visible := area.Intersect(c.pixels.Rect)
	if visible.Empty() {
		return
	}
	if visible == area {
		shape.rasterize(area).Draw(c.pixels, area, image.NewUniform(ink), image.Point{})
		return
	}
	// Rasterizer сам не обрізає контур по межах зображення, тому частково видимі форми йдуть через маску.
	mask := image.NewAlpha(area)
	shape.rasterize(area).Draw(mask, area, image.Opaque, image.Point{})
	draw.DrawMask(c.pixels, visible, image.NewUniform(ink), image.Point{}, mask, visible.Min, draw.Over)
}

func scaled(points []point) []point {
	result := make([]point, len(points))
	for i, p := range points {
		result[i] = point{p.x * scale, p.y * scale}
	}
	return result
}

func strokePath(width float64, points ...point) path {
	var shape path
	shape.stroke(scaled(points), width*scale)
	return shape
}

func (c *canvas) line(ink color.NRGBA, width float64, points ...point) {
	c.fill(strokePath(width, points...), ink)
}

// roundRect — прямокутник із заокругленими кутами; кут наближено кубічною кривою.
func roundRect(x0, y0, x1, y1, radius float64) path {
	const curve = 0.5523 // частка радіуса, з якою крива Безьє повторює чверть кола
	radius = min(radius, (x1-x0)/2, (y1-y0)/2)
	k := radius * (1 - curve)
	at := func(x, y float64) point { return point{x * scale, y * scale} }
	var shape path
	shape.moveTo(at(x0+radius, y0))
	shape.lineTo(at(x1-radius, y0))
	shape.cubeTo(at(x1-k, y0), at(x1, y0+k), at(x1, y0+radius))
	shape.lineTo(at(x1, y1-radius))
	shape.cubeTo(at(x1, y1-k), at(x1-k, y1), at(x1-radius, y1))
	shape.lineTo(at(x0+radius, y1))
	shape.cubeTo(at(x0+k, y1), at(x0, y1-k), at(x0, y1-radius))
	shape.lineTo(at(x0, y0+radius))
	shape.cubeTo(at(x0, y0+k), at(x0+k, y0), at(x0+radius, y0))
	return shape
}

func (c *canvas) box(x0, y0, x1, y1, radius float64, ink color.NRGBA) {
	c.fill(roundRect(x0, y0, x1, y1, radius), ink)
}

// outlined — рамка завтовшки width усередині межі, залита кольором inner.
func (c *canvas) outlined(x0, y0, x1, y1, radius, width float64, border, inner color.NRGBA) {
	c.box(x0, y0, x1, y1, radius, border)
	c.box(x0+width, y0+width, x1-width, y1-width, radius-width, inner)
}

// mix повертає непрозорий колір: share від ink, решта від base.
func mix(ink, base color.NRGBA, share float64) color.NRGBA {
	blend := func(a, b uint8) uint8 { return uint8(float64(a)*share + float64(b)*(1-share) + 0.5) }
	return color.NRGBA{blend(ink.R, base.R), blend(ink.G, base.G), blend(ink.B, base.B), 0xff}
}
