package main

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestBuildSysoParsesWithDebugPE(t *testing.T) {
	t.Parallel()
	iconPath := filepath.Join("..", "..", "internal", "desktop", "assets", "AppIcon.ico")
	outPath := filepath.Join(t.TempDir(), "rsrc_windows_amd64.syso")
	if err := run([]string{"-icon", iconPath, "-version", "v1.2.3", "-out", outPath}); err != nil {
		t.Fatalf("run failed: %v", err)
	}
	f, err := pe.Open(outPath)
	if err != nil {
		t.Fatalf("pe.Open failed: %v", err)
	}
	defer f.Close()

	if f.FileHeader.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
		t.Fatalf("machine = 0x%x, want 0x%x", f.FileHeader.Machine, pe.IMAGE_FILE_MACHINE_AMD64)
	}
	sec := f.Section(".rsrc")
	if sec == nil {
		t.Fatal("missing .rsrc section")
	}
	icoBytes, err := os.ReadFile(iconPath)
	if err != nil {
		t.Fatal(err)
	}
	icons, err := parseICO(icoBytes)
	if err != nil {
		t.Fatal(err)
	}
	wantRelocs := len(icons) + 3
	if len(sec.Relocs) != wantRelocs {
		t.Fatalf("relocs = %d, want %d", len(sec.Relocs), wantRelocs)
	}
	for i, rel := range sec.Relocs {
		if rel.Type != imageRelAMD64Addr32NB || rel.SymbolTableIndex != 0 {
			t.Fatalf("reloc[%d] = %+v, want ADDR32NB symbol 0", i, rel)
		}
	}
	data, err := sec.Data()
	if err != nil {
		t.Fatal(err)
	}

	resources := collectResources(t, data)
	if len(resources[rtIcon]) != len(icons) {
		t.Fatalf("RT_ICON count = %d, want %d", len(resources[rtIcon]), len(icons))
	}
	groupIcon, ok := resources[rtGroupIcon][1]
	if !ok || len(groupIcon) != 6+len(icons)*14 {
		t.Fatalf("RT_GROUP_ICON ID 1 invalid: ok=%v len=%d", ok, len(groupIcon))
	}
	verBlob, ok := resources[rtVersion][1]
	if !ok {
		t.Fatal("missing RT_VERSION ID 1")
	}
	verText := decodeUTF16Searchable(verBlob)
	for _, want := range []string{"morning", "morning.exe", "v1.2.3"} {
		if !strings.Contains(verText, want) {
			t.Fatalf("RT_VERSION missing %q", want)
		}
	}
	if strings.Contains(verText, "MyGoIdentifier") {
		t.Fatal("RT_VERSION must not contain MyGoIdentifier")
	}
	manifest, ok := resources[rtManifest][1]
	if !ok {
		t.Fatal("missing RT_MANIFEST ID 1")
	}
	manifestText := string(manifest)
	for _, want := range []string{"asInvoker", "PerMonitorV2", "Microsoft.Windows.Common-Controls", "1.2.3.0"} {
		if !strings.Contains(manifestText, want) {
			t.Fatalf("RT_MANIFEST missing %q:\n%s", want, manifestText)
		}
	}
}

func collectResources(t *testing.T, rsrc []byte) map[uint32]map[uint32][]byte {
	t.Helper()
	result := make(map[uint32]map[uint32][]byte)
	typeCount := int(binary.LittleEndian.Uint16(rsrc[14:16]))
	for i := range typeCount {
		tOff := 16 + i*8
		typeID := binary.LittleEndian.Uint32(rsrc[tOff : tOff+4])
		tSub := binary.LittleEndian.Uint32(rsrc[tOff+4:tOff+8]) & 0x7FFFFFFF
		idCount := int(binary.LittleEndian.Uint16(rsrc[tSub+14 : tSub+16]))
		if result[typeID] == nil {
			result[typeID] = make(map[uint32][]byte)
		}
		for j := range idCount {
			iOff := int(tSub) + 16 + j*8
			resID := binary.LittleEndian.Uint32(rsrc[iOff : iOff+4])
			iSub := binary.LittleEndian.Uint32(rsrc[iOff+4:iOff+8]) & 0x7FFFFFFF
			langCount := int(binary.LittleEndian.Uint16(rsrc[iSub+14 : iSub+16]))
			if langCount != 1 {
				t.Fatalf("type %d id %d langCount = %d, want 1", typeID, resID, langCount)
			}
			lOff := int(iSub) + 16
			dataEntryOff := binary.LittleEndian.Uint32(rsrc[lOff+4 : lOff+8])
			dataOff := binary.LittleEndian.Uint32(rsrc[dataEntryOff : dataEntryOff+4])
			dataSize := binary.LittleEndian.Uint32(rsrc[dataEntryOff+4 : dataEntryOff+8])
			result[typeID][resID] = bytes.Clone(rsrc[dataOff : dataOff+dataSize])
		}
	}
	return result
}

func decodeUTF16Searchable(b []byte) string {
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(b[i*2 : i*2+2])
	}
	return string(utf16.Decode(units))
}
