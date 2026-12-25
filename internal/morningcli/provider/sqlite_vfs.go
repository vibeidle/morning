package provider

import (
	"fmt"
	"sync"
	"unsafe"

	"modernc.org/libc"
	sqlite "modernc.org/sqlite/lib"
)

// Keep SQLite's native locking and WAL reader; restrict only its file operations.
// mode=ro alone still lets the native VFS create a missing WAL file.
var sourceVFS = sync.OnceValues(func() (string, error) {
	tls := libc.NewTLS()
	defer tls.Close()
	if rc := sqlite.Xsqlite3_initialize(tls); rc != sqlite.SQLITE_OK {
		return "", fmt.Errorf("initialize source SQLite: %d", rc)
	}
	native := sqlite.Xsqlite3_vfs_find(tls, 0)
	if native == 0 {
		return "", fmt.Errorf("source SQLite has no native VFS")
	}
	name, err := libc.CString("morning_source_readonly")
	if err != nil {
		return "", err
	}
	vfs := sqlite.Xsqlite3_malloc64(tls, uint64(unsafe.Sizeof(sqlite.Tsqlite3_vfs{})))
	if vfs == 0 {
		libc.Xfree(tls, name)
		return "", fmt.Errorf("allocate source SQLite VFS")
	}
	sourceNativeVFS = native
	sourceFileSize = sourceMemory[sqlite.Tsqlite3_vfs](native).FszOsFile
	value := sourceMemory[sqlite.Tsqlite3_vfs](vfs)
	*value = *sourceMemory[sqlite.Tsqlite3_vfs](native)
	value.FzName, value.FpNext = name, 0
	value.FszOsFile += int32(unsafe.Sizeof(uintptr(0)))
	value.FxOpen = sourceFunc(sourceOpen)
	value.FxDelete = sourceFunc(sourceDelete)
	if rc := sqlite.Xsqlite3_vfs_register(tls, vfs, 0); rc != sqlite.SQLITE_OK {
		sqlite.Xsqlite3_free(tls, vfs)
		libc.Xfree(tls, name)
		return "", fmt.Errorf("register source SQLite VFS: %d", rc)
	}
	return "morning_source_readonly", nil
})

var sourceNativeVFS uintptr
var sourceFileSize int32
var sourceMethods sync.Map

// This is the callback representation used by the pinned modernc SQLite API.
func sourceFunc[T any](fn T) uintptr { return *(*uintptr)(unsafe.Pointer(&fn)) }

func sourceOpen(tls *libc.TLS, _ uintptr, name, file uintptr, flags int32, output uintptr) int32 {
	if name == 0 || flags&(sqlite.SQLITE_OPEN_MAIN_DB|sqlite.SQLITE_OPEN_WAL) == 0 {
		return sqlite.SQLITE_READONLY
	}
	flags = flags&^(sqlite.SQLITE_OPEN_READWRITE|sqlite.SQLITE_OPEN_CREATE|sqlite.SQLITE_OPEN_DELETEONCLOSE) | sqlite.SQLITE_OPEN_READONLY
	fn := sourceMemory[sqlite.Tsqlite3_vfs](sourceNativeVFS).FxOpen
	rc := (*(*func(*libc.TLS, uintptr, uintptr, uintptr, int32, uintptr) int32)(unsafe.Pointer(&fn)))(tls, sourceNativeVFS, name, file, flags, output)
	if rc != sqlite.SQLITE_OK {
		return rc
	}
	original := sourceMemory[sqlite.Tsqlite3_file](file).FpMethods
	*sourceMemory[uintptr](file + uintptr(sourceFileSize)) = original
	methods, ok := sourceMethods.Load(original)
	if !ok {
		copy := *sourceMemory[sqlite.Tsqlite3_io_methods](original)
		copy.FxClose = sourceFunc(sourceClose)
		copy.FxWrite = sourceFunc(sourceWrite)
		copy.FxTruncate = sourceFunc(sourceTruncate)
		copy.FxFileControl = sourceFunc(sourceFileControl)
		if copy.FxShmMap != 0 {
			copy.FxShmMap = sourceFunc(sourceShmMap)
			copy.FxShmUnmap = sourceFunc(sourceShmUnmap)
		}
		allocated := sqlite.Xsqlite3_malloc64(tls, uint64(unsafe.Sizeof(copy)))
		if allocated == 0 {
			close := sourceMemory[sqlite.Tsqlite3_io_methods](original).FxClose
			(*(*func(*libc.TLS, uintptr) int32)(unsafe.Pointer(&close)))(tls, file)
			return sqlite.SQLITE_NOMEM
		}
		*sourceMemory[sqlite.Tsqlite3_io_methods](allocated) = copy
		var loaded bool
		methods, loaded = sourceMethods.LoadOrStore(original, allocated)
		if loaded {
			sqlite.Xsqlite3_free(tls, allocated)
		}
	}
	sourceMemory[sqlite.Tsqlite3_file](file).FpMethods = methods.(uintptr)
	return rc
}

func sourceOriginal(file uintptr) *sqlite.Tsqlite3_io_methods {
	return sourceMemory[sqlite.Tsqlite3_io_methods](*sourceMemory[uintptr](file + uintptr(sourceFileSize)))
}
func sourceClose(tls *libc.TLS, file uintptr) int32 {
	methods := sourceOriginal(file)
	sourceMemory[sqlite.Tsqlite3_file](file).FpMethods = uintptr(unsafe.Pointer(methods))
	fn := methods.FxClose
	return (*(*func(*libc.TLS, uintptr) int32)(unsafe.Pointer(&fn)))(tls, file)
}
func sourceDelete(_ *libc.TLS, _, _ uintptr, _ int32) int32         { return sqlite.SQLITE_READONLY }
func sourceWrite(_ *libc.TLS, _, _ uintptr, _ int32, _ int64) int32 { return sqlite.SQLITE_READONLY }
func sourceTruncate(_ *libc.TLS, _ uintptr, _ int64) int32          { return sqlite.SQLITE_READONLY }

// sourceShmMap reports even an existing mapping as read-only: another connection in this process may have mapped it writable.
func sourceShmMap(tls *libc.TLS, file uintptr, page, size, extend int32, out uintptr) int32 {
	fn := sourceOriginal(file).FxShmMap
	rc := (*(*func(*libc.TLS, uintptr, int32, int32, int32, uintptr) int32)(unsafe.Pointer(&fn)))(tls, file, page, size, 0, out)
	if rc == sqlite.SQLITE_OK {
		return sqlite.SQLITE_READONLY
	}
	return rc
}
func sourceShmUnmap(tls *libc.TLS, file uintptr, _ int32) int32 {
	fn := sourceOriginal(file).FxShmUnmap
	return (*(*func(*libc.TLS, uintptr, int32) int32)(unsafe.Pointer(&fn)))(tls, file, 0)
}

// SQLite owns these addresses and their lifetime; none points into the Go heap.
func sourceMemory[T any](address uintptr) *T {
	var value T
	return (*T)(unsafe.Pointer(unsafe.SliceData(libc.GoBytes(address, int(unsafe.Sizeof(value))))))
}

func sourceFileControl(tls *libc.TLS, file uintptr, op int32, arg uintptr) int32 {
	switch op {
	case sqlite.SQLITE_FCNTL_SIZE_HINT, sqlite.SQLITE_FCNTL_SET_LOCKPROXYFILE, sqlite.SQLITE_FCNTL_GET_LOCKPROXYFILE:
		return sqlite.SQLITE_READONLY
	}
	fn := sourceOriginal(file).FxFileControl
	return (*(*func(*libc.TLS, uintptr, int32, uintptr) int32)(unsafe.Pointer(&fn)))(tls, file, op, arg)
}
