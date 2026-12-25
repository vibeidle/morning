package file

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func buildJPEGWithExifOrientation(t *testing.T, img image.Image, orientation uint16) []byte {
	t.Helper()
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	jpegBytes := raw.Bytes()
	if len(jpegBytes) < 2 || jpegBytes[0] != 0xFF || jpegBytes[1] != 0xD8 {
		t.Fatalf("unexpected jpeg header")
	}

	var tiff bytes.Buffer
	tiff.WriteString("MM")
	_ = binary.Write(&tiff, binary.BigEndian, uint16(42))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(8))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(1))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(3))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(1))
	_ = binary.Write(&tiff, binary.BigEndian, orientation)
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(0))

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	out.Write(jpegBytes[:2])
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(jpegBytes[2:])
	return out.Bytes()
}

func TestThumbnailExifOrientationAndSemaphore(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := range 200 {
		for x := range 400 {
			if y >= 100 {
				img.Set(x, y, color.RGBA{R: 240, G: 20, B: 20, A: 255})
			} else {
				img.Set(x, y, color.RGBA{R: 20, G: 20, B: 240, A: 255})
			}
		}
	}
	jpegWithExif := buildJPEGWithExifOrientation(t, img, 6)

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := testFiles(t, store)
		if err := svc.Initialize(ctx, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		f, err := svc.Upload(ctx, &model.File{Name: "portrait_exif6.jpg", MimeType: "image/jpeg"}, bytes.NewReader(jpegWithExif))
		if err != nil {
			t.Fatal(err)
		}

		fh, mime, _, err := svc.OpenThumbnail(ctx, f, 192)
		if err != nil {
			t.Fatal(err)
		}
		if fh == nil {
			t.Fatalf("expected thumbnail file, got nil")
		}
		defer fh.Close()
		if mime != "image/jpeg" {
			t.Fatalf("mime = %q, want image/jpeg", mime)
		}
		decoded, err := jpeg.Decode(fh)
		if err != nil {
			t.Fatal(err)
		}
		b := decoded.Bounds()
		if b.Dx() != 192 || b.Dy() != 384 {
			t.Fatalf("oriented thumbnail dimensions = %dx%d, want 192x384 (portrait after Orientation=6)", b.Dx(), b.Dy())
		}
		topLeft := color.NRGBAModel.Convert(decoded.At(10, 10)).(color.NRGBA)
		if topLeft.R < 150 || topLeft.B > 100 {
			t.Fatalf("expected rotated bottom-red strip on left edge (x=10,y=10), got %+v", topLeft)
		}
	})

	if cap(thumbDecodeSem) != 2 {
		t.Fatalf("thumbDecodeSem cap = %d, want 2", cap(thumbDecodeSem))
	}
	thumbDecodeSem <- struct{}{}
	thumbDecodeSem <- struct{}{}
	defer func() {
		<-thumbDecodeSem
		<-thumbDecodeSem
	}()
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := acquireThumbDecodeSlot(canceledCtx); err != context.Canceled {
		t.Fatalf("acquireThumbDecodeSlot with full sem and canceled ctx = %v, want context.Canceled", err)
	}
}
