package mediaref

import (
	"net/url"
	"strings"
	"testing"
)

const testChannel = "ch_0000000000000"
const testFile = "file_0000000000e008000000000000"

func TestReference(t *testing.T) {
	t.Parallel()
	for _, sample := range []struct {
		raw, key string
		want     Reference
	}{
		{"media://file_0000000000e008000000000000.jpg/cover.png?width=180&x=1&x=2", "media://file_0000000000e008000000000000", Reference{FileID: "file_0000000000e008000000000000", Ext: "jpg", Name: "cover.png", RawQuery: "width=180&x=1&x=2"}},
		{"media://file_0000000000e008000000000000.pdf/%E5%9B%BE.png?name=hello%20world", "media://file_0000000000e008000000000000", Reference{FileID: "file_0000000000e008000000000000", Ext: "pdf", Name: "图.png", RawQuery: "name=hello%20world"}},
	} {
		got, err := Parse(sample.raw)
		if err != nil || got != sample.want || got.Key() != sample.key || got.String() != sample.raw {
			t.Fatalf("reference %q = %+v, %v; want %+v with key %q", sample.raw, got, err, sample.want, sample.key)
		}
	}
	{
		base := Reference{FileID: testFile}
		longestQuery := "?" + strings.Repeat("x", 4095-len(base.Key()))
		longestName := "/" + url.PathEscape(strings.Repeat("图", 85))
		if raw := base.Key() + longestQuery; len(raw) != 4096 {
			t.Fatalf("query fixture length = %d, want 4096", len(raw))
		}
		for _, suffix := range []string{"", ".jpg", ".pdf?x=1&x=2", ".jpg/cover.png?x=1&x=2", "/standard.jpg", "/thumb.jpg?width=180&custom=hello%20world", "/%E5%9B%BE%E7%89%87.png", longestName, longestQuery} {
			ref, err := Parse(base.Key() + suffix)
			if err != nil || ref.Key() != base.Key() {
				t.Fatalf("%s: %+v %v", suffix, ref, err)
			}
			if suffix == longestName && len(ref.Name) != 255 {
				t.Fatalf("name decoded to %d bytes, want 255", len(ref.Name))
			}
			again, err := Parse(ref.String())
			if err != nil || again != ref {
				t.Fatal(again, ref, err)
			}
		}
		for _, raw := range []string{base.Key() + longestQuery + "x", base.Key() + longestName + "a"} {
			if _, err := Parse(raw); err == nil {
				t.Fatalf("accepted %d-byte reference over the limit", len(raw))
			}
		}
	}
	for _, raw := range []string{"media://" + testChannel + "/" + testFile, "media://channel/" + testFile, "media://med_x", "media://" + testFile + "/a/b", "media://" + testFile + "/a%2Fb", "media://" + testFile + "/%00", "media://" + testFile + "/..", "media://" + testFile + "?x=%00", "media://" + testFile + "?bad=%xx", "media://" + testFile + "#", "media://" + testFile + "?", "media://user@" + testFile, "media://" + testChannel, "media://" + testChannel + "/" + testFile + "/a.jpg?x=%ff", "http://" + testFile} {
		if _, err := Parse(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
}

func TestFileDescriptions(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{""} {
		for _, suffix := range []string{".jpg", ".tar.gz", ".vnd_test+zip", ".pdf?x=1&x=2", "/report.v2.pdf?name=a%20b", ".jpg/cover.png?x=1&x=2", ".jpg/name"} {
			ref, err := Parse("media://" + provider + testFile + suffix)
			if err != nil || ref.FilePath() != testFile+suffix {
				t.Fatalf("description lost: %+v %v", ref, err)
			}
			if forwarded, err := Parse("media://" + ref.FilePath()); err != nil || forwarded.FileID != testFile {
				t.Fatalf("description cannot reach /files: %+v %v", forwarded, err)
			}
		}
		for _, suffix := range []string{"junk", ".", "..", ".a:b", ".a@b", ".图片", ".a%20b", ".jpg/a/b", ".jpg/%2e%2e", ".jpg/a%2fb", "/a/b", "/%2e%2e", "/a%5Cb", "/%0a", ".jpg#fragment"} {
			if _, err := Parse("media://" + provider + testFile + suffix); err == nil {
				t.Errorf("accepted %q", suffix)
			}
		}
	}
}
