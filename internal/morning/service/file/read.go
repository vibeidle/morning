package file

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"net/http"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// verifyResponse refuses changed complete content; partial responses cannot establish a full-file hash.
func verifyResponse(response *http.Response, f *model.File) *http.Response {
	if response.StatusCode == http.StatusOK && (f.Hash != "" || f.Size >= 0) {
		response.Body = &verifiedBody{ReadCloser: response.Body, hash: sha256.New(), expected: f.Hash, size: f.Size}
	}
	return response
}

type verifiedBody struct {
	io.ReadCloser
	hash       hash.Hash
	expected   string
	size, read int64
}

func (b *verifiedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	b.hash.Write(p[:n])
	if err == io.EOF && (b.size >= 0 && b.read != b.size || b.expected != "" && hex.EncodeToString(b.hash.Sum(nil)) != b.expected) {
		return n, errors.ErrConflict.New("File content differs from its identity.")
	}
	return n, err
}
