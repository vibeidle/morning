package database

import (
	"runtime"
	"testing"
	"time"
)

func TestSQLiteDSN(t *testing.T) {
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
		for _, tc := range []struct {
			name, query string
			reader      bool
		}{
			{"writer", "_pragma=busy_timeout%285000%29&_pragma=foreign_keys%28ON%29&_pragma=journal_mode%28WAL%29&_pragma=synchronous%28FULL%29&_time_format=sqlite&_timezone=UTC&_txlock=immediate&mode=rwc", false},
			{"reader", "_pragma=busy_timeout%285000%29&_pragma=foreign_keys%28ON%29&_pragma=query_only%28ON%29&_time_format=sqlite&_timezone=UTC&_txlock=deferred&mode=ro", true},
		} {
			t.Run(path.path+"/"+tc.name, func(t *testing.T) {
				got, err := sqliteDSN(SQLiteConfig{Path: path.path, BusyTimeout: 5 * time.Second}, tc.reader)
				if err != nil {
					t.Fatal(err)
				}
				if want := path.want + "?" + tc.query; got != want {
					t.Fatalf("DSN = %q, want %q", got, want)
				}
			})
		}
	}
}
