package sqlite

import (
	"net/url"
	"testing"
)

func TestFileURIPaths(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, want string
	}{
		{"Windows drive", "C:/data/morning.db", "file:///C:/data/morning.db"},
		{"Windows escaped", "C:/a b/x#y.sqlite", "file:///C:/a%20b/x%23y.sqlite"},
		{"Unix escaped", "/home/u/a b/x#y.sqlite", "file:///home/u/a%20b/x%23y.sqlite"},
		{"Unix double slash", "//home/u/x.sqlite", "file:////home/u/x.sqlite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := url.Values{"mode": {"ro"}, "_pragma": {"query_only(1)", "busy_timeout(100)"}}
			want := tc.want + "?_pragma=query_only%281%29&_pragma=busy_timeout%28100%29&mode=ro"
			if got := fileURI(tc.path, query); got != want {
				t.Fatalf("file URI = %q, want %q", got, want)
			}
		})
	}
}
