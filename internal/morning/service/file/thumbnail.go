package file

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

const (
	maxThumbnailPixels    int64 = 40_000_000
	maxThumbnailDimension int   = 16384
	maxExifSegments       int   = 64
	maxExifPayloadBytes   int   = 65536
)

var (
	thumbnailWidthBuckets = []int{96, 192, 384, 512}
	thumbDecodeSem        = make(chan struct{}, 2)
)

func acquireThumbDecodeSlot(ctx context.Context) error {
	select {
	case thumbDecodeSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ThumbnailBucket clamps and rounds a positive requested width up to the nearest whitelisted bucket.
func ThumbnailBucket(width int) int {
	for _, b := range thumbnailWidthBuckets {
		if width <= b {
			return b
		}
	}
	return thumbnailWidthBuckets[len(thumbnailWidthBuckets)-1]
}

func thumbnailFormatForMIME(mimeType string) (ext, outMIME string, ok bool) {
	media := strings.ToLower(strings.TrimSpace(mimeType))
	if semi := strings.IndexByte(media, ';'); semi >= 0 {
		media = strings.TrimSpace(media[:semi])
	}
	switch media {
	case "image/jpeg", "image/jpg":
		return ".jpg", "image/jpeg", true
	case "image/png", "image/gif":
		return ".png", "image/png", true
	default:
		return "", "", false
	}
}

// OpenThumbnail returns a cached resized thumbnail for a completed local managed raster image.
// Returning (nil, "", zero, nil) signals the caller to gracefully fall back to the original file stream
// (for non-images, remote storage, non-managed files, or oversized image-bomb dimensions).
func (s *Service) OpenThumbnail(ctx context.Context, f *model.File, requestedWidth int) (*os.File, string, time.Time, error) {
	if f == nil || f.Role != model.FileRoleManaged || f.Status != model.FileStatusSuccess || requestedWidth <= 0 {
		return nil, "", time.Time{}, nil
	}
	ext, outMIME, supported := thumbnailFormatForMIME(f.MimeType)
	if !supported || s.cacheDir == "" {
		return nil, "", time.Time{}, nil
	}
	bucket := ThumbnailBucket(requestedWidth)
	thumbsDir := filepath.Join(s.cacheDir, "thumbs")
	thumbPath := filepath.Join(thumbsDir, fmt.Sprintf("%s_w%d%s", f.ID, bucket, ext))

	if cached, modTime, ok := openExistingThumb(thumbPath); ok {
		return cached, outMIME, modTime, nil
	}

	key := fmt.Sprintf("%s:%d", f.ID, bucket)
	val, err, _ := s.thumbFlights.Do(key, func() (any, error) {
		if info, statErr := os.Stat(thumbPath); statErr == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return true, nil
		}
		srcFile, err := s.OpenLocal(ctx, f)
		if err != nil {
			return false, err
		}
		if srcFile == nil {
			return false, nil
		}
		defer srcFile.Close()

		cfg, _, cfgErr := image.DecodeConfig(srcFile)
		if cfgErr != nil ||
			cfg.Width <= 0 || cfg.Height <= 0 ||
			cfg.Width > maxThumbnailDimension || cfg.Height > maxThumbnailDimension ||
			int64(cfg.Width)*int64(cfg.Height) > maxThumbnailPixels {
			return false, nil
		}
		if _, err := srcFile.Seek(0, io.SeekStart); err != nil {
			return false, nil
		}
		orientation := 1
		if ext == ".jpg" {
			orientation = readJPEGExifOrientation(srcFile)
			if _, err := srcFile.Seek(0, io.SeekStart); err != nil {
				return false, nil
			}
		}
		if err := acquireThumbDecodeSlot(ctx); err != nil {
			return false, err
		}
		defer func() { <-thumbDecodeSem }()

		decoded, _, decErr := image.Decode(srcFile)
		if decErr != nil {
			return false, nil
		}

		dstImg := scaleAndOrientThumbnail(decoded, cfg.Width, cfg.Height, bucket, orientation)

		if err := os.MkdirAll(thumbsDir, 0o755); err != nil {
			return false, err
		}
		tmp, err := os.OpenFile(filepath.Join(thumbsDir, ".thumb-tmp-"+rand.Text()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return false, err
		}
		tmpPath := tmp.Name()
		var encErr error
		if ext == ".jpg" {
			encErr = jpeg.Encode(tmp, dstImg, &jpeg.Options{Quality: 85})
		} else {
			encErr = png.Encode(tmp, dstImg)
		}
		closeErr := tmp.Close()
		if encErr != nil || closeErr != nil {
			_ = os.Remove(tmpPath)
			return false, nil
		}
		if err := os.Rename(tmpPath, thumbPath); err != nil {
			_ = os.Remove(tmpPath)
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return nil, "", time.Time{}, err
	}
	generated, _ := val.(bool)
	if !generated {
		return nil, "", time.Time{}, nil
	}
	if cached, modTime, ok := openExistingThumb(thumbPath); ok {
		return cached, outMIME, modTime, nil
	}
	return nil, "", time.Time{}, nil
}

func openExistingThumb(path string) (*os.File, time.Time, bool) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, false
	}
	info, err := fh.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		_ = fh.Close()
		return nil, time.Time{}, false
	}
	return fh, info.ModTime(), true
}

func (s *Service) removeThumbnails(fileID base.FileID) {
	if s.cacheDir == "" {
		return
	}
	matches, err := filepath.Glob(filepath.Join(s.cacheDir, "thumbs", string(fileID)+"_w*"))
	if err != nil {
		return
	}
	for _, p := range matches {
		_ = os.Remove(p)
	}
}

func readJPEGExifOrientation(r io.Reader) int {
	var soi [2]byte
	if _, err := io.ReadFull(r, soi[:]); err != nil || soi[0] != 0xFF || soi[1] != 0xD8 {
		return 1
	}
	for range maxExifSegments {
		var marker [2]byte
		if _, err := io.ReadFull(r, marker[:]); err != nil {
			return 1
		}
		for marker[0] != 0xFF {
			marker[0] = marker[1]
			var next [1]byte
			if _, err := io.ReadFull(r, next[:]); err != nil {
				return 1
			}
			marker[1] = next[0]
		}
		for marker[1] == 0xFF {
			var next [1]byte
			if _, err := io.ReadFull(r, next[:]); err != nil {
				return 1
			}
			marker[1] = next[0]
		}
		if marker[1] == 0xDA || marker[1] == 0xD9 {
			return 1
		}
		if marker[1] == 0x01 || (marker[1] >= 0xD0 && marker[1] <= 0xD7) {
			continue
		}
		var lenBuf [2]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(lenBuf[:])) - 2
		if segLen < 0 {
			return 1
		}
		if marker[1] == 0xE1 && segLen >= 14 && segLen <= maxExifPayloadBytes {
			payload := make([]byte, segLen)
			if _, err := io.ReadFull(r, payload); err != nil {
				return 1
			}
			if orient, ok := parseExifOrientationPayload(payload); ok {
				return orient
			}
			continue
		}
		if _, err := io.CopyN(io.Discard, r, int64(segLen)); err != nil {
			return 1
		}
	}
	return 1
}

func parseExifOrientationPayload(payload []byte) (int, bool) {
	if len(payload) < 14 || string(payload[:6]) != "Exif\x00\x00" {
		return 1, false
	}
	tiff := payload[6:]
	var bo binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1, false
	}
	if bo.Uint16(tiff[2:4]) != 0x002A {
		return 1, false
	}
	ifdOff := int(bo.Uint32(tiff[4:8]))
	if ifdOff < 8 || ifdOff+2 > len(tiff) {
		return 1, false
	}
	count := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	entryPos := ifdOff + 2
	for range count {
		if entryPos+12 > len(tiff) {
			break
		}
		tag := bo.Uint16(tiff[entryPos : entryPos+2])
		typ := bo.Uint16(tiff[entryPos+2 : entryPos+4])
		cnt := bo.Uint32(tiff[entryPos+4 : entryPos+8])
		if tag == 0x0112 && typ == 3 && cnt == 1 {
			val := int(bo.Uint16(tiff[entryPos+8 : entryPos+10]))
			if val >= 1 && val <= 8 {
				return val, true
			}
			return 1, false
		}
		entryPos += 12
	}
	return 1, false
}

func scaleAndOrientThumbnail(decoded image.Image, srcW, srcH, bucket, orientation int) image.Image {
	swapped := orientation >= 5 && orientation <= 8
	displayW := srcW
	if swapped {
		displayW = srcH
	}
	var working image.Image = decoded
	if displayW > bucket {
		if swapped {
			targetOrientedW := bucket
			targetOrientedH := max(1, (srcW*targetOrientedW+srcH/2)/srcH)
			working = resizeBilinearRGBA(decoded, targetOrientedH, targetOrientedW)
		} else {
			dstW := bucket
			dstH := max(1, (srcH*dstW+srcW/2)/srcW)
			working = resizeBilinearRGBA(decoded, dstW, dstH)
		}
	}
	if orientation == 1 {
		return working
	}
	return applyExifOrientation(toRGBA(working), orientation)
}

func toRGBA(src image.Image) *image.RGBA {
	if rgba, ok := src.(*image.RGBA); ok {
		return rgba
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

func applyExifOrientation(src *image.RGBA, orientation int) *image.RGBA {
	sb := src.Bounds()
	w, h := sb.Dx(), sb.Dy()
	if w <= 0 || h <= 0 || orientation <= 1 || orientation > 8 {
		return src
	}
	dstW, dstH := w, h
	if orientation >= 5 {
		dstW, dstH = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := range h {
		for x := range w {
			c := src.RGBAAt(sb.Min.X+x, sb.Min.Y+y)
			var dx, dy int
			switch orientation {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			dst.SetRGBA(dx, dy, c)
		}
	}
	return dst
}

func resizeBilinearRGBA(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	srcW := sb.Dx()
	srcH := sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return dst
	}
	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)
	for y := range dstH {
		sy := (float64(y)+0.5)*scaleY - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := min(y0+1, srcH-1)
		fy := sy - float64(y0)
		for x := range dstW {
			sx := (float64(x)+0.5)*scaleX - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			x1 := min(x0+1, srcW-1)
			fx := sx - float64(x0)

			c00 := color.NRGBAModel.Convert(src.At(sb.Min.X+x0, sb.Min.Y+y0)).(color.NRGBA)
			c10 := color.NRGBAModel.Convert(src.At(sb.Min.X+x1, sb.Min.Y+y0)).(color.NRGBA)
			c01 := color.NRGBAModel.Convert(src.At(sb.Min.X+x0, sb.Min.Y+y1)).(color.NRGBA)
			c11 := color.NRGBAModel.Convert(src.At(sb.Min.X+x1, sb.Min.Y+y1)).(color.NRGBA)

			interp := func(v00, v10, v01, v11 uint8) uint8 {
				top := float64(v00)*(1-fx) + float64(v10)*fx
				bot := float64(v01)*(1-fx) + float64(v11)*fx
				v := top*(1-fy) + bot*fy + 0.5
				if v < 0 {
					return 0
				}
				if v > 255 {
					return 255
				}
				return uint8(v)
			}
			n := color.NRGBA{
				R: interp(c00.R, c10.R, c01.R, c11.R),
				G: interp(c00.G, c10.G, c01.G, c11.G),
				B: interp(c00.B, c10.B, c01.B, c11.B),
				A: interp(c00.A, c10.A, c01.A, c11.A),
			}
			dst.Set(x, y, n)
		}
	}
	return dst
}
