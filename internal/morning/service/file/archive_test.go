package file

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type heldArchiveBackend struct {
	storage.Backend
	release chan struct{}
	started chan struct{}
}

func (b heldArchiveBackend) Upload(ctx context.Context, _, _ string, body io.Reader) error {
	if b.started != nil {
		close(b.started)
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return errors.ErrUnavailable
}

type failedArchiveSource struct{}

func (failedArchiveSource) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestFirstReadRejectsSourceBeforeUpload(t *testing.T) {
	for _, failure := range []string{"size", "hash", "late-source"} {
		t.Run(failure, func(t *testing.T) {
			s := &Service{cacheDir: t.TempDir()}
			data := "complete source"
			row := &model.File{Size: int64(len(data)), Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(data)))}
			var source io.Reader = strings.NewReader(data)
			switch failure {
			case "size":
				row.Size++
			case "hash":
				row.Hash = strings.Repeat("0", 64)
			case "late-source":
				source = io.MultiReader(source, failedArchiveSource{})
			}
			response := &http.Response{StatusCode: 200, ContentLength: int64(len(data)), Header: http.Header{}, Body: io.NopCloser(source)}
			release, started := make(chan struct{}), make(chan struct{})
			close(release)
			reader, writer := io.Pipe()
			done := make(chan error, 1)
			go func() {
				err := s.archive(t.Context(), row, heldArchiveBackend{release: release, started: started}, response, writer)
				writer.CloseWithError(err)
				done <- err
			}()
			_, readErr := io.ReadAll(reader)
			reader.Close()
			if err := <-done; err == nil || readErr == nil {
				t.Fatalf("invalid source accepted: archive=%v reader=%v", err, readErr)
			}
			select {
			case <-started:
				t.Error("object upload received an unverified source")
			default:
			}
			assertArchiveEmpty(t, s)
		})
	}
}
func (heldArchiveBackend) Delete(context.Context, string) error { return nil }

func TestFirstReadCompletesWhileUploadHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Service{cacheDir: t.TempDir()}
		data := bytes.Repeat([]byte("abcdefgh"), 1<<20)
		row := &model.File{Size: int64(len(data)), Hash: fmt.Sprintf("%x", sha256.Sum256(data))}
		response := &http.Response{StatusCode: 200, ContentLength: row.Size, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data))}
		release := make(chan struct{})
		started := make(chan struct{})
		reader, writer := io.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			err := s.archive(t.Context(), row, heldArchiveBackend{release: release, started: started}, response, writer)
			writer.CloseWithError(err)
		}()
		readDone := make(chan struct{})
		var got []byte
		var readErr error
		go func() { got, readErr = io.ReadAll(reader); close(readDone) }()
		synctest.Wait()
		select {
		case <-readDone:
			if readErr != nil || !bytes.Equal(got, data) {
				t.Errorf("first read differs: size=%d err=%v", len(got), readErr)
			}
		default:
			t.Error("first read is blocked by the held upload")
		}
		close(release)
		<-done
		<-readDone
		reader.Close()
		select {
		case <-started:
		default:
			t.Error("verified source never reached object upload")
		}
		if entries, err := os.ReadDir(s.cacheDir); err != nil || len(entries) != 0 {
			t.Errorf("archive left temporary copies: %v %v", entries, err)
		}
	})
}
