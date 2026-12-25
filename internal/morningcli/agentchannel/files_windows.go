package agentchannel

import "os"

// open opens files/fileID confined to HOME without following symlinks or reparse points at either level.
func (f fileServer) open(fileID string) (*os.File, os.FileInfo, error) {
	homeRoot, err := os.OpenRoot(f.home)
	if err != nil {
		return nil, nil, os.ErrNotExist
	}
	defer homeRoot.Close()
	filesLinfo, err := homeRoot.Lstat("files")
	if err != nil || !filesLinfo.IsDir() || filesLinfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, nil, os.ErrNotExist
	}
	filesRoot, err := homeRoot.OpenRoot("files")
	if err != nil {
		return nil, nil, os.ErrNotExist
	}
	defer filesRoot.Close()
	filesStat, err := filesRoot.Stat(".")
	if err != nil || !os.SameFile(filesLinfo, filesStat) {
		return nil, nil, os.ErrNotExist
	}
	linfo, err := filesRoot.Lstat(fileID)
	if err != nil || !linfo.Mode().IsRegular() {
		return nil, nil, os.ErrNotExist
	}
	file, err := filesRoot.Open(fileID)
	if err != nil {
		return nil, nil, os.ErrNotExist
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) {
		_ = file.Close()
		return nil, nil, os.ErrNotExist
	}
	return file, info, nil
}
