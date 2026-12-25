package pluginview

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// ViewKitAsset holds one precomputed immutable view runtime asset and its gzip representation.
type ViewKitAsset struct {
	Name        string
	ContentType string
	Raw         []byte
	Gzip        []byte
	ETag        string
	GzipETag    string
}

type viewKitBundle struct {
	hash                string
	cspHash             string
	runtimePath         string
	cssPath             string
	runtime             *ViewKitAsset
	css                 *ViewKitAsset
	escapedKitStyles    []byte
	escapedBridgeScript []byte
	escapedKitScript    []byte
}

var loadViewKit = sync.OnceValue(func() *viewKitBundle {
	runtimeRaw := []byte(Script + "\n" + KitScript)
	cssRaw := []byte(KitStyles)

	sum := sha256.New()
	sum.Write(runtimeRaw)
	sum.Write([]byte{0})
	sum.Write(cssRaw)
	hash := hex.EncodeToString(sum.Sum(nil))[:8]

	cspSum := sha256.Sum256([]byte(policyPrefix + "\x00" + policySuffix))
	cspHash := hex.EncodeToString(cspSum[:])[:8]

	runtimeAsset := &ViewKitAsset{
		Name:        "runtime.js",
		ContentType: "text/javascript; charset=utf-8",
		Raw:         runtimeRaw,
		Gzip:        compressGzipBytes(runtimeRaw, gzip.BestCompression),
		ETag:        `"` + hash + `-runtime.js"`,
		GzipETag:    `"` + hash + `-runtime.js-gz"`,
	}
	cssAsset := &ViewKitAsset{
		Name:        "kit.css",
		ContentType: "text/css; charset=utf-8",
		Raw:         cssRaw,
		Gzip:        compressGzipBytes(cssRaw, gzip.BestCompression),
		ETag:        `"` + hash + `-kit.css"`,
		GzipETag:    `"` + hash + `-kit.css-gz"`,
	}

	return &viewKitBundle{
		hash:                hash,
		cspHash:             cspHash,
		runtimePath:         "/assets/view-kit/" + hash + "/runtime.js",
		cssPath:             "/assets/view-kit/" + hash + "/kit.css",
		runtime:             runtimeAsset,
		css:                 cssAsset,
		escapedKitStyles:    []byte("\n" + escapeRawText(KitStyles)),
		escapedBridgeScript: []byte(escapeRawText(Script)),
		escapedKitScript:    []byte(escapeRawText(KitScript)),
	}
})

func compressGzipBytes(src []byte, level int) []byte {
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, level)
	if err != nil {
		gz = gzip.NewWriter(&buf)
	}
	_, _ = gz.Write(src)
	_ = gz.Close()
	return bytes.Clone(buf.Bytes())
}

// ViewKitHash returns the 8-character lowercase hex content hash for the embedded view runtime and styles.
func ViewKitHash() string {
	return loadViewKit().hash
}

// ViewKitRuntimePath returns the immutable asset path for the combined bridge + morning-kit runtime.
func ViewKitRuntimePath() string {
	return loadViewKit().runtimePath
}

// ViewKitCSSPath returns the immutable asset path for the embedded morning-kit stylesheet.
func ViewKitCSSPath() string {
	return loadViewKit().cssPath
}

// ViewKitAssetByPath resolves an immutable view-kit asset only when sha matches the current build hash
// and file is either "runtime.js" or "kit.css".
func ViewKitAssetByPath(sha, file string) (*ViewKitAsset, bool) {
	bundle := loadViewKit()
	if sha != bundle.hash {
		return nil, false
	}
	switch file {
	case "runtime.js":
		return bundle.runtime, true
	case "kit.css":
		return bundle.css, true
	default:
		return nil, false
	}
}
