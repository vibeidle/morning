package http

import (
	"bytes"
	"encoding/binary"
	"encoding/json/v2"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/pkg/database"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: 200, G: uint8(x % 256), B: uint8(y % 256), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// makeImageBombPNG builds a tiny valid PNG header claiming 10000x10000 (100MP > 40MP limit)
// so image.DecodeConfig parses its dimensions while full decode would allocate ~400MB.
func makeImageBombPNG(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	writeChunk := func(typ string, data []byte) {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
		buf.Write(lenBuf[:])
		buf.WriteString(typ)
		buf.Write(data)
		crc := crc32.NewIEEE()
		_, _ = crc.Write([]byte(typ))
		_, _ = crc.Write(data)
		var crcBuf [4]byte
		binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
		buf.Write(crcBuf[:])
	}
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8
	ihdr[9] = 6
	writeChunk("IHDR", ihdr)
	writeChunk("IEND", nil)
	return buf.Bytes()
}

func TestWave1bAttachmentFieldAndThumbnails(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)

		cacheHome := t.TempDir()
		objects, err := storage.NewService(baseconf.StorageConfig{
			Items: []baseconf.StorageItem{{ID: "disk", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		filesSvc := file.New(store, objects, nil, nil, "")
		if err := filesSvc.Initialize(t.Context(), cacheHome); err != nil {
			t.Fatal(err)
		}
		fileHTTP := &Service{files: filesSvc}
		f.router.GET("/files/*path", fileHTTP.handlePublicFile)
		f.router.HEAD("/files/*path", fileHTTP.handlePublicFileHead)

		pngBytes := makeTestPNG(t, 400, 300)
		jpgBytes := makeTestJPEG(t, 600, 400)
		pdfBytes := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n%%EOF\n")
		bombBytes := makeImageBombPNG(10000, 10000)

		pngFile, err := filesSvc.Upload(t.Context(), &model.File{Name: "hero.png", MimeType: "image/png"}, bytes.NewReader(pngBytes))
		if err != nil {
			t.Fatal(err)
		}
		jpgFile, err := filesSvc.Upload(t.Context(), &model.File{Name: "photo.jpg", MimeType: "image/jpeg"}, bytes.NewReader(jpgBytes))
		if err != nil {
			t.Fatal(err)
		}
		pdfFile, err := filesSvc.Upload(t.Context(), &model.File{Name: "spec.pdf", MimeType: "application/pdf"}, bytes.NewReader(pdfBytes))
		if err != nil {
			t.Fatal(err)
		}
		bombFile, err := filesSvc.Upload(t.Context(), &model.File{Name: "bomb.png", MimeType: "image/png"}, bytes.NewReader(bombBytes))
		if err != nil {
			t.Fatal(err)
		}

		badCfg := portDecode[model.WorkspaceWriteResult](t, f.resource(t, "POST", "/tables", tableWire{
			"path": "/data/w1b-att-bad.data",
			"fields": []tableWire{
				{"name": "Name", "kind": "text", "primary": true},
				{"name": "Files", "kind": "attachment", "config": tableWire{"acceptKinds": []string{"image"}}},
			},
		}))
		if badCfg.Error == nil || badCfg.Error.Code != "invalid_config" {
			t.Fatalf("expected invalid_config for extra attachment config, got %+v", badCfg)
		}

		tblPath, _ := f.create(t, tableWire{
			"path": "/data/w1b-att.data",
			"fields": []tableWire{
				{"name": "Name", "kind": "text", "primary": true},
				{"name": "Files", "kind": "attachment"},
			},
		})

		ins := committed(t, f.resource(t, "POST", tblPath+"/rows", tableWire{
			"rows": []tableWire{
				{
					"Name": "Asset Row",
					"Files": []string{
						string(pngFile.ID),
						"media://" + string(jpgFile.ID) + "/photo.jpg",
						"media://" + string(pngFile.ID),
						string(pdfFile.ID),
					},
				},
				{
					"Name":  "Empty Row",
					"Files": []string{},
				},
			},
		}))
		tblID := ins.Items[0].NodeID

		tooMany := make([]string, 21)
		for i := range tooMany {
			tooMany[i] = string(pngFile.ID)
		}
		overRes := portDecode[model.WorkspaceWriteResult](t, f.resource(t, "POST", tblPath+"/rows", tableWire{
			"rows": []tableWire{{"Name": "Over", "Files": tooMany}},
		}))
		if overRes.Error == nil || overRes.Error.Code != "limit_exceeded" {
			t.Fatalf("expected limit_exceeded for >20 attachments, got %+v", overRes)
		}

		missingID := base.NewFileID()
		notFoundRes := portDecode[model.WorkspaceWriteResult](t, f.resource(t, "POST", tblPath+"/rows", tableWire{
			"rows": []tableWire{{"Name": "Ghost", "Files": []string{string(missingID)}}},
		}))
		if notFoundRes.Error == nil || notFoundRes.Error.Code != "not_found" {
			t.Fatalf("expected not_found for missing file ID, got %+v", notFoundRes)
		}

		// Verify workspace_relations has 0 rows for this table (attachment must NOT write workspace_relations!)
		var relCount int64
		if err := h.Read().Model(&model.WorkspaceRelation{}).Where("source_table_id = ?", tblID).Count(&relCount).Error; err != nil {
			t.Fatal(err)
		}
		if relCount != 0 {
			t.Fatalf("attachment wrote %d rows to workspace_relations; want 0", relCount)
		}

		qRaw := f.envelope(t, http.MethodPost, "/workspace"+tblPath+"/rows/query", tableWire{
			"filter": tableWire{"field": "Files", "op": "hasAll", "values": []string{string(pngFile.ID), "media://" + string(pdfFile.ID)}},
			"keys":   "name",
		}, "", "synthetic", http.StatusOK)
		var qEnv struct {
			Data RowsPageResp `json:"data"`
		}
		if err := json.Unmarshal(qRaw, &qEnv); err != nil {
			t.Fatal(err)
		}
		if len(qEnv.Data.Items) != 1 {
			t.Fatalf("hasAll expected 1 row, got %d", len(qEnv.Data.Items))
		}
		gotIDsRaw, _ := json.Marshal(qEnv.Data.Items[0].Values["Files"])
		wantIDsRaw, _ := json.Marshal([]string{string(pngFile.ID), string(jpgFile.ID), string(pdfFile.ID)})
		if string(gotIDsRaw) != string(wantIDsRaw) {
			t.Fatalf("stored attachment IDs = %s, want deduplicated order-preserved %s", gotIDsRaw, wantIDsRaw)
		}
		if qEnv.Data.Refs == nil || len(qEnv.Data.Refs.Files) != 0 {
			t.Fatalf("refs.files must not be polluted by attachments: %+v", qEnv.Data.Refs)
		}
		if len(qEnv.Data.Refs.Attachments) != 3 {
			t.Fatalf("refs.attachments len = %d, want 3: %+v", len(qEnv.Data.Refs.Attachments), qEnv.Data.Refs.Attachments)
		}
		pngRef := qEnv.Data.Refs.Attachments[string(pngFile.ID)]
		if pngRef.Name != "hero.png" || pngRef.Kind != "image" || pngRef.Status != "success" || pngRef.URL != "/files/"+string(pngFile.ID) || pngRef.ThumbURL != "/files/"+string(pngFile.ID)+"?w=192" {
			t.Fatalf("unexpected png attachment ref: %+v", pngRef)
		}
		pdfRef := qEnv.Data.Refs.Attachments[string(pdfFile.ID)]
		if pdfRef.Name != "spec.pdf" || pdfRef.Kind != "document" || pdfRef.Status != "success" || pdfRef.ThumbURL != "" {
			t.Fatalf("unexpected pdf attachment ref: %+v", pdfRef)
		}

		hasAnyRaw := f.envelope(t, http.MethodPost, "/workspace"+tblPath+"/rows/query", tableWire{
			"filter": tableWire{"field": "Files", "op": "hasAny", "values": []string{string(jpgFile.ID)}},
		}, "", "synthetic", http.StatusOK)
		var hasAnyEnv struct {
			Data RowsPageResp `json:"data"`
		}
		if err := json.Unmarshal(hasAnyRaw, &hasAnyEnv); err != nil || len(hasAnyEnv.Data.Items) != 1 {
			t.Fatalf("hasAny expected 1 row, got %+v err=%v", hasAnyEnv.Data.Items, err)
		}

		emptyRaw := f.envelope(t, http.MethodPost, "/workspace"+tblPath+"/rows/query", tableWire{
			"filter": tableWire{"field": "Files", "op": "isEmpty"},
		}, "", "synthetic", http.StatusOK)
		var emptyEnv struct {
			Data RowsPageResp `json:"data"`
		}
		if err := json.Unmarshal(emptyRaw, &emptyEnv); err != nil || len(emptyEnv.Data.Items) != 1 {
			t.Fatalf("isEmpty expected 1 row, got %+v err=%v", emptyEnv.Data.Items, err)
		}

		recJpgThumb := httptest.NewRecorder()
		f.router.ServeHTTP(recJpgThumb, httptest.NewRequest(http.MethodGet, "/files/"+string(jpgFile.ID)+"?w=192", nil))
		if recJpgThumb.Code != http.StatusOK {
			t.Fatalf("GET jpg thumb: status=%d body=%s", recJpgThumb.Code, recJpgThumb.Body.String())
		}
		if jpgCfg, _, err := image.DecodeConfig(bytes.NewReader(recJpgThumb.Body.Bytes())); err != nil || jpgCfg.Width != 192 || jpgCfg.Height != 128 {
			t.Fatalf("jpg thumb dims = %dx%d err=%v, want 192x128", jpgCfg.Width, jpgCfg.Height, err)
		}

		if err := filesSvc.Delete(t.Context(), jpgFile.ID); err != nil {
			t.Fatalf("deleting referenced attachment file must not be blocked: %v", err)
		}
		afterDelRaw := f.envelope(t, http.MethodPost, "/workspace"+tblPath+"/rows/window", tableWire{
			"filter": tableWire{"field": "Files", "op": "isNotEmpty"},
			"keys":   "name",
		}, "", "synthetic", http.StatusOK)
		var afterDelEnv struct {
			Data RowsWindowResp `json:"data"`
		}
		if err := json.Unmarshal(afterDelRaw, &afterDelEnv); err != nil {
			t.Fatal(err)
		}
		if afterDelEnv.Data.Refs == nil {
			t.Fatal("expected refs after delete")
		}
		missingRef, ok := afterDelEnv.Data.Refs.Attachments[string(jpgFile.ID)]
		if !ok || missingRef.Status != "missing" || missingRef.ID != string(jpgFile.ID) || missingRef.URL != "/files/"+string(jpgFile.ID) {
			t.Fatalf("expected graceful missing degradation for deleted file, got %+v (ok=%v)", missingRef, ok)
		}

		compactRaw := f.envelope(t, http.MethodPost, "/workspace"+tblPath+"/rows/query", tableWire{
			"filter":  tableWire{"field": "Files", "op": "isNotEmpty"},
			"keys":    "name",
			"compact": true,
		}, "", "synthetic", http.StatusOK)
		if !strings.Contains(string(compactRaw), "hero.png") || !strings.Contains(string(compactRaw), "media://"+string(jpgFile.ID)) {
			t.Fatalf("compact attachment projection unexpected: %s", compactRaw)
		}

		reqOrig := httptest.NewRequest(http.MethodGet, "/files/"+string(pngFile.ID), nil)
		recOrig := httptest.NewRecorder()
		f.router.ServeHTTP(recOrig, reqOrig)
		if recOrig.Code != http.StatusOK {
			t.Fatalf("GET original file: status=%d body=%s", recOrig.Code, recOrig.Body.String())
		}
		if cc := recOrig.Header().Get("Cache-Control"); cc != "private, max-age=86400, immutable" {
			t.Fatalf("GET original Cache-Control = %q, want private, max-age=86400, immutable", cc)
		}

		reqThumb1 := httptest.NewRequest(http.MethodGet, "/files/"+string(pngFile.ID)+"?w=192", nil)
		recThumb1 := httptest.NewRecorder()
		f.router.ServeHTTP(recThumb1, reqThumb1)
		if recThumb1.Code != http.StatusOK {
			t.Fatalf("GET thumb 1: status=%d body=%s", recThumb1.Code, recThumb1.Body.String())
		}
		if cc := recThumb1.Header().Get("Cache-Control"); cc != "private, max-age=86400, immutable" {
			t.Fatalf("GET thumb Cache-Control = %q", cc)
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(recThumb1.Body.Bytes()))
		if err != nil {
			t.Fatalf("decode thumb config: %v", err)
		}
		if cfg.Width > 192 || cfg.Width <= 0 || cfg.Height != 144 {
			t.Fatalf("thumb dimensions = %dx%d, want 192x144", cfg.Width, cfg.Height)
		}
		thumbMatches, _ := filepath.Glob(filepath.Join(cacheHome, "cache", "thumbs", string(pngFile.ID)+"_w192.*"))
		if len(thumbMatches) != 1 {
			t.Fatalf("expected 1 persisted thumbnail cache file, found %v", thumbMatches)
		}
		stat1, err := os.Stat(thumbMatches[0])
		if err != nil || stat1.Size() == 0 {
			t.Fatalf("thumb cache stat failed: %v", err)
		}
		reqThumb2 := httptest.NewRequest(http.MethodGet, "/files/"+string(pngFile.ID)+"?w=192", nil)
		recThumb2 := httptest.NewRecorder()
		f.router.ServeHTTP(recThumb2, reqThumb2)
		if recThumb2.Code != http.StatusOK || !bytes.Equal(recThumb1.Body.Bytes(), recThumb2.Body.Bytes()) {
			t.Fatalf("2nd thumb request mismatch: status=%d len1=%d len2=%d", recThumb2.Code, recThumb1.Body.Len(), recThumb2.Body.Len())
		}

		for _, badW := range []string{"abc", "0", "-10"} {
			recBad := httptest.NewRecorder()
			f.router.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/files/"+string(pngFile.ID)+"?w="+badW, nil))
			if recBad.Code != http.StatusBadRequest {
				t.Fatalf("GET ?w=%s: status=%d, want 400", badW, recBad.Code)
			}
		}

		recBomb := httptest.NewRecorder()
		f.router.ServeHTTP(recBomb, httptest.NewRequest(http.MethodGet, "/files/"+string(bombFile.ID)+"?w=192", nil))
		if recBomb.Code != http.StatusOK || !bytes.Equal(recBomb.Body.Bytes(), bombBytes) {
			t.Fatalf("Image Bomb fallback failed: status=%d len=%d want=%d", recBomb.Code, recBomb.Body.Len(), len(bombBytes))
		}
		recPDF := httptest.NewRecorder()
		f.router.ServeHTTP(recPDF, httptest.NewRequest(http.MethodGet, "/files/"+string(pdfFile.ID)+"?w=192", nil))
		if recPDF.Code != http.StatusOK || !bytes.Equal(recPDF.Body.Bytes(), pdfBytes) {
			t.Fatalf("PDF fallback failed: status=%d len=%d want=%d", recPDF.Code, recPDF.Body.Len(), len(pdfBytes))
		}
	})
}
