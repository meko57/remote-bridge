// Package shot turns captured pixels into the answer of a screenshot call. It has no Windows calls:
// the real desktop and the synthetic one of the test rig share it.
package shot

import (
	"bytes"
	"fmt"
	"hash/maphash"
	"image"
	"image/jpeg"
	"image/png"
	"sync"
	"sync/atomic"

	"vdsbridge/internal/proto"
)

// A capture needs several MB of pixels; the live view takes one a few times a second. The buffers
// are reused so that this does not keep the garbage collector busy.
var (
	images  sync.Pool // *image.RGBA
	pngBufs pngPool
	sizes   [2]atomic.Int64 // size of the last encoded image: png, jpeg
	seed    = maphash.MakeSeed()
)

type pngPool struct{ p sync.Pool }

func (b *pngPool) Get() *png.EncoderBuffer {
	e, _ := b.p.Get().(*png.EncoderBuffer)
	return e
}
func (b *pngPool) Put(e *png.EncoderBuffer) { b.p.Put(e) }

// NewImage returns a w×h image whose pixels are undefined: the caller must set all of them.
func NewImage(w, h int) *image.RGBA {
	if img, _ := images.Get().(*image.RGBA); img != nil && cap(img.Pix) >= w*h*4 {
		img.Pix, img.Stride, img.Rect = img.Pix[:w*h*4], w*4, image.Rect(0, 0, w, h)
		return img
	}
	return image.NewRGBA(image.Rect(0, 0, w, h))
}

// Encode finishes a capture: it fills in meta.Hash and meta.Mime and returns the encoded image.
// When the picture is the one the caller already has (a.IfHash), nothing is encoded and
// meta.Unchanged is set instead. Encode takes over img; do not use it afterwards.
func Encode(a proto.ScreenshotArgs, meta *proto.ScreenMeta, img *image.RGBA) ([]byte, error) {
	defer images.Put(img)
	isJPEG := a.Format == "jpeg" || a.Format == "jpg"
	q := a.Quality
	if q <= 0 || q > 100 {
		q = 80
	}
	meta.Mime = "image/png"
	if isJPEG {
		meta.Mime = "image/jpeg"
	}

	// The seed is random per process, so a hash is only ever equal to one from this same run.
	var h maphash.Hash
	h.SetSeed(seed)
	h.Write(img.Pix)
	fmt.Fprintf(&h, "|%v|%v|%d|%d,%d,%d,%d", img.Rect, isJPEG, q, meta.Left, meta.Top, meta.OrigWidth, meta.OrigHeight)
	meta.Hash = fmt.Sprintf("%016x", h.Sum64())
	if a.IfHash != "" && a.IfHash == meta.Hash {
		meta.Unchanged = true
		return nil, nil
	}

	last := &sizes[0]
	if isJPEG {
		last = &sizes[1]
	}
	buf := bytes.NewBuffer(make([]byte, 0, last.Load()*9/8+4096))
	var err error
	if isJPEG {
		err = jpeg.Encode(buf, img, &jpeg.Options{Quality: q})
	} else {
		enc := png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: &pngBufs}
		err = enc.Encode(buf, img)
	}
	if err != nil {
		return nil, err
	}
	last.Store(int64(buf.Len()))
	return buf.Bytes(), nil
}
