package scalar

import (
	"io/fs"
	"testing"
)

func TestEmbeddedDistribution(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"scalar.js", "scalar.LICENSE", "scalar-reference.js"} {
		data, err := fs.ReadFile(Assets(), name)
		if err != nil || len(data) == 0 {
			t.Fatalf("embedded %s: bytes=%d error=%v", name, len(data), err)
		}
	}
}
