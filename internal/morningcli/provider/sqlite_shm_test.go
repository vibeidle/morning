package provider

import (
	"runtime"
	"testing"
	"unsafe"

	"modernc.org/libc"
	sqlite "modernc.org/sqlite/lib"
)

func TestSourceShmUsesReadOnlyNativeMapping(t *testing.T) {
	t.Parallel()
	if _, err := sourceVFS(); err != nil {
		t.Fatal(err)
	}
	for name, code := range map[string]int32{
		"writable_mapping":      sqlite.SQLITE_OK,
		"read_only_mapping":     sqlite.SQLITE_READONLY,
		"uninitialized_mapping": sqlite.SQLITE_READONLY_CANTINIT,
		"mapping_error":         sqlite.SQLITE_IOERR_SHMMAP,
	} {
		t.Run(name, func(t *testing.T) {
			tls := libc.NewTLS()
			t.Cleanup(tls.Close)
			allocate := func(size uintptr) uintptr {
				p := sqlite.Xsqlite3_malloc64(tls, uint64(size))
				if p == 0 {
					t.Fatal("allocate native VFS fixture")
				}
				t.Cleanup(func() { sqlite.Xsqlite3_free(tls, p) })
				return p
			}
			file := allocate(uintptr(sourceFileSize) + unsafe.Sizeof(uintptr(0)))
			methods := allocate(unsafe.Sizeof(sqlite.Tsqlite3_io_methods{}))
			out := allocate(unsafe.Sizeof(uintptr(0)))
			*sourceMemory[uintptr](file + uintptr(sourceFileSize)) = methods
			called := false
			mapping := func(_ *libc.TLS, got uintptr, page, size, extend int32, output uintptr) int32 {
				called = true
				if got != file || page != 2 || size != 32768 || extend != 0 || output != out {
					t.Errorf("native mapping: file=%d page=%d size=%d extend=%d output=%d", got, page, size, extend, output)
				}
				return code
			}
			unmapping := func(_ *libc.TLS, got uintptr, deleteFile int32) int32 {
				if got != file || deleteFile != 0 {
					t.Errorf("native unmapping: file=%d delete=%d", got, deleteFile)
				}
				return sqlite.SQLITE_OK
			}
			sourceMemory[sqlite.Tsqlite3_io_methods](methods).FxShmMap = sourceFunc(mapping)
			sourceMemory[sqlite.Tsqlite3_io_methods](methods).FxShmUnmap = sourceFunc(unmapping)
			want := code
			if want == sqlite.SQLITE_OK {
				want = sqlite.SQLITE_READONLY
			}
			if got := sourceShmMap(tls, file, 2, 32768, 1, out); !called || got != want {
				t.Fatalf("native mapping: called=%v code=%d want=%d", called, got, want)
			}
			if got := sourceShmUnmap(tls, file, 1); got != sqlite.SQLITE_OK {
				t.Fatalf("native unmapping: code=%d", got)
			}
			runtime.KeepAlive(mapping)
			runtime.KeepAlive(unmapping)
		})
	}
}
