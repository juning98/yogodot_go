//go:build ignore

// 在 cmd/yogod 下运行 go generate。macOS 打包时另传 -iconset 生成 iconutil 的输入。
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

func main() {
	set := flag.String("iconset", "", "macOS .iconset directory")
	flag.Parse()
	if *set != "" {
		must(os.MkdirAll(*set, 0755))
		for _, n := range []int{16, 32, 128, 256, 512} {
			name := filepath.Join(*set, fmt.Sprintf("icon_%dx%d", n, n))
			must(os.WriteFile(name+".png", render(n), 0644))
			must(os.WriteFile(name+"@2x.png", render(2*n), 0644))
		}
		return
	}

	// ICO 的每个目录项指向一张独立的 PNG。宽、高为 0 代表 256 像素。
	sizes := []int{16, 20, 24, 32, 36, 40, 48, 64, 128, 256}
	var header, data bytes.Buffer
	write := func(v any) { must(binary.Write(&header, binary.LittleEndian, v)) }
	write([3]uint16{0, 1, uint16(len(sizes))})
	for _, n := range sizes {
		b := render(n)
		write([4]byte{byte(n), byte(n)})
		write([2]uint16{1, 32})
		write([2]uint32{uint32(len(b)), uint32(6 + 16*len(sizes) + data.Len())})
		data.Write(b)
	}
	icon := append(header.Bytes(), data.Bytes()...)
	must(os.WriteFile("assets/yogo.ico", icon, 0644))
	must(os.WriteFile("../../docs/img/favicon.ico", icon, 0644))
}

// 控制台 .brand .mark 的 3×3 方格。深底配琥珀色中心，在小尺寸上提高外围方格的对比度。
func render(n int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	scale := float64(n) / 16
	coverage := func(x, y, half, radius float64) float64 {
		dx := math.Max(math.Abs(x)-half+radius, 0)
		dy := math.Max(math.Abs(y)-half+radius, 0)
		return min(1, max(0, 0.5+scale*(radius-math.Hypot(dx, dy))))
	}
	for y := range n {
		for x := range n {
			u := math.Abs((float64(x)+0.5)/scale - 8)
			v := math.Abs((float64(y)+0.5)/scale - 8)
			alpha := coverage(u, v, 8, 3.5)
			dx, dy := math.Min(u, math.Abs(u-4.75)), math.Min(v, math.Abs(v-4.75))
			t := coverage(dx, dy, 1.75, 0.65)
			tint := color.NRGBA{0x74, 0x6b, 0x5c, 255}
			if u < 2.375 && v < 2.375 {
				tint = color.NRGBA{0xe0, 0xa9, 0x3e, 255}
			}
			mix := func(a, b byte) byte { return byte(float64(a)*(1-t) + float64(b)*t + 0.5) }
			img.SetNRGBA(x, y, color.NRGBA{mix(0x14, tint.R), mix(0x12, tint.G), mix(0x0f, tint.B), byte(alpha*255 + 0.5)})
		}
	}
	var b bytes.Buffer
	must(png.Encode(&b, img))
	return b.Bytes()
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
