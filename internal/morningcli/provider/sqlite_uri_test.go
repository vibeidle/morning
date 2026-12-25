package provider

import (
	"runtime"
	"testing"
)

func TestReadOnlyURI(t *testing.T) {
	t.Parallel()
	paths := []struct{ path, want string }{
		{"/home/u/a b/x#y.sqlite", "file:///home/u/a%20b/x%23y.sqlite"},
	}
	if runtime.GOOS == "windows" {
		paths = []struct{ path, want string }{
			{`C:\data\morning.db`, "file:///C:/data/morning.db"},
			{`C:\a b\x#y.sqlite`, "file:///C:/a%20b/x%23y.sqlite"},
		}
	}
	for _, path := range paths {
		t.Run(path.path, func(t *testing.T) {
			got, err := readOnlyURI(path.path, "morning_source")
			if err != nil {
				t.Fatal(err)
			}
			want := path.want + "?_pragma=query_only%281%29&_pragma=busy_timeout%283000%29&_pragma=temp_store%28MEMORY%29&mode=ro&readonly_shm=1&vfs=morning_source"
			if got != want {
				t.Fatalf("source URI = %q, want %q", got, want)
			}
		})
	}
}
