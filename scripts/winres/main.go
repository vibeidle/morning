// Package main generates a Windows amd64 COFF resource object (.syso) embedding icon, manifest, and version metadata.
package main

import (
	"bytes"
	"encoding/binary"
	stderrors "errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	rtIcon      uint32 = 3
	rtGroupIcon uint32 = 14
	rtVersion   uint32 = 16
	rtManifest  uint32 = 24
	langENUS    uint32 = 0x0409

	imageFileMachineAMD64   uint16 = 0x8664
	imageRelAMD64Addr32NB   uint16 = 0x0003
	imageScnInitializedData uint32 = 0x00000040
	imageScnMemRead         uint32 = 0x40000000
	imageSymClassStatic     uint8  = 3
)

type icoEntry struct {
	width      byte
	height     byte
	colorCount byte
	reserved   byte
	planes     uint16
	bitCount   uint16
	data       []byte
}

type resourceLeaf struct {
	typeID uint32
	resID  uint32
	langID uint32
	data   []byte
}

type coffReloc struct {
	virtualAddress   uint32
	symbolTableIndex uint32
	relocType        uint16
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "winres:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("winres", flag.ContinueOnError)
	iconPath := flags.String("icon", "", "path to multi-resolution .ico file")
	versionStr := flags.String("version", "0.0.0", "release version string")
	outPath := flags.String("out", "", "output .syso path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *iconPath == "" || *outPath == "" {
		return stderrors.New("usage: winres -icon <AppIcon.ico> -version <version> -out <rsrc_windows_amd64.syso>")
	}
	icoBytes, err := os.ReadFile(*iconPath)
	if err != nil {
		return err
	}
	syso, err := buildSyso(icoBytes, *versionStr)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*outPath), 0755); err != nil {
		return err
	}
	return os.WriteFile(*outPath, syso, 0644)
}

func buildSyso(icoBytes []byte, versionStr string) ([]byte, error) {
	icons, err := parseICO(icoBytes)
	if err != nil {
		return nil, err
	}
	verNums, verText := parseVersion(versionStr)
	leaves := make([]resourceLeaf, 0, len(icons)+3)
	for i, icon := range icons {
		leaves = append(leaves, resourceLeaf{
			typeID: rtIcon,
			resID:  uint32(i + 1),
			langID: langENUS,
			data:   icon.data,
		})
	}
	leaves = append(leaves,
		resourceLeaf{
			typeID: rtGroupIcon,
			resID:  1,
			langID: langENUS,
			data:   buildGroupIcon(icons),
		},
		resourceLeaf{
			typeID: rtVersion,
			resID:  1,
			langID: langENUS,
			data:   buildVersionInfo(verNums, verText),
		},
		resourceLeaf{
			typeID: rtManifest,
			resID:  1,
			langID: langENUS,
			data:   buildManifest(verNums),
		},
	)
	rsrc, relocs := buildResourceSection(leaves)
	return buildCOFFObject(rsrc, relocs), nil
}

func parseICO(raw []byte) ([]icoEntry, error) {
	if len(raw) < 6 {
		return nil, stderrors.New("icon file too small")
	}
	reserved := binary.LittleEndian.Uint16(raw[0:2])
	typ := binary.LittleEndian.Uint16(raw[2:4])
	count := int(binary.LittleEndian.Uint16(raw[4:6]))
	if reserved != 0 || typ != 1 || count == 0 {
		return nil, stderrors.New("invalid ICO header")
	}
	if len(raw) < 6+count*16 {
		return nil, stderrors.New("truncated ICO directory")
	}
	entries := make([]icoEntry, 0, count)
	for i := range count {
		off := 6 + i*16
		size := binary.LittleEndian.Uint32(raw[off+8 : off+12])
		dataOff := binary.LittleEndian.Uint32(raw[off+12 : off+16])
		if size == 0 || uint64(dataOff)+uint64(size) > uint64(len(raw)) {
			return nil, fmt.Errorf("ICO entry %d out of bounds", i)
		}
		entries = append(entries, icoEntry{
			width:      raw[off],
			height:     raw[off+1],
			colorCount: raw[off+2],
			reserved:   raw[off+3],
			planes:     binary.LittleEndian.Uint16(raw[off+4 : off+6]),
			bitCount:   binary.LittleEndian.Uint16(raw[off+6 : off+8]),
			data:       bytes.Clone(raw[dataOff : dataOff+size]),
		})
	}
	return entries, nil
}

func buildGroupIcon(icons []icoEntry) []byte {
	buf := make([]byte, 6+len(icons)*14)
	binary.LittleEndian.PutUint16(buf[0:2], 0)
	binary.LittleEndian.PutUint16(buf[2:4], 1)
	binary.LittleEndian.PutUint16(buf[4:6], uint16(len(icons)))
	for i, icon := range icons {
		off := 6 + i*14
		buf[off] = icon.width
		buf[off+1] = icon.height
		buf[off+2] = icon.colorCount
		buf[off+3] = icon.reserved
		binary.LittleEndian.PutUint16(buf[off+4:off+6], icon.planes)
		binary.LittleEndian.PutUint16(buf[off+6:off+8], icon.bitCount)
		binary.LittleEndian.PutUint32(buf[off+8:off+12], uint32(len(icon.data)))
		binary.LittleEndian.PutUint16(buf[off+12:off+14], uint16(i+1))
	}
	return buf
}

func parseVersion(raw string) ([4]uint16, string) {
	trimmed := strings.TrimSpace(raw)
	clean := strings.TrimPrefix(trimmed, "v")
	if cut, _, ok := strings.Cut(clean, "+"); ok {
		clean = cut
	}
	if cut, _, ok := strings.Cut(clean, "-"); ok {
		clean = cut
	}
	var nums [4]uint16
	parts := strings.Split(clean, ".")
	for i := 0; i < len(parts) && i < 4; i++ {
		if n, err := strconv.ParseUint(parts[i], 10, 16); err == nil {
			nums[i] = uint16(n)
		}
	}
	display := fmt.Sprintf("%d.%d.%d.%d", nums[0], nums[1], nums[2], nums[3])
	if trimmed != "" && trimmed != "0.0.0" {
		display = trimmed
	}
	return nums, display
}

func buildManifest(ver [4]uint16) []byte {
	v := fmt.Sprintf("%d.%d.%d.%d", ver[0], ver[1], ver[2], ver[3])
	xml := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity version="%s" processorArchitecture="amd64" name="com.vibeidle.morning" type="win32"/>
  <description>morning</description>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2</dpiAwareness>
    </windowsSettings>
  </application>
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
</assembly>
`, v)
	return []byte(xml)
}

func encodeUTF16Null(s string) []byte {
	units := utf16.Encode([]rune(s))
	buf := make([]byte, (len(units)+1)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[i*2:], u)
	}
	return buf
}

func pad4(buf *bytes.Buffer) {
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
}

func writeVersionBlock(key string, valueType uint16, value []byte, valueLenInWords bool, children ...[]byte) []byte {
	var buf bytes.Buffer
	buf.Write(make([]byte, 6))
	buf.Write(encodeUTF16Null(key))
	pad4(&buf)
	if len(value) > 0 {
		buf.Write(value)
	}
	for _, child := range children {
		pad4(&buf)
		buf.Write(child)
	}
	out := buf.Bytes()
	valLen := uint16(len(value))
	if valueLenInWords {
		valLen = uint16(len(value) / 2)
	}
	binary.LittleEndian.PutUint16(out[0:2], uint16(len(out)))
	binary.LittleEndian.PutUint16(out[2:4], valLen)
	binary.LittleEndian.PutUint16(out[4:6], valueType)
	return out
}

func buildVersionInfo(ver [4]uint16, verText string) []byte {
	fixed := make([]byte, 52)
	binary.LittleEndian.PutUint32(fixed[0:4], 0xFEEF04BD)
	binary.LittleEndian.PutUint32(fixed[4:8], 0x00010000)
	binary.LittleEndian.PutUint32(fixed[8:12], uint32(ver[0])<<16|uint32(ver[1]))
	binary.LittleEndian.PutUint32(fixed[12:16], uint32(ver[2])<<16|uint32(ver[3]))
	binary.LittleEndian.PutUint32(fixed[16:20], uint32(ver[0])<<16|uint32(ver[1]))
	binary.LittleEndian.PutUint32(fixed[20:24], uint32(ver[2])<<16|uint32(ver[3]))
	binary.LittleEndian.PutUint32(fixed[24:28], 0x0000003F)
	binary.LittleEndian.PutUint32(fixed[28:32], 0)
	binary.LittleEndian.PutUint32(fixed[32:36], 0x00040004)
	binary.LittleEndian.PutUint32(fixed[36:40], 0x00000001)
	binary.LittleEndian.PutUint32(fixed[40:44], 0)
	binary.LittleEndian.PutUint32(fixed[44:48], 0)
	binary.LittleEndian.PutUint32(fixed[48:52], 0)

	stringEntries := []struct{ k, v string }{
		{"FileDescription", "morning"},
		{"FileVersion", verText},
		{"OriginalFilename", "morning.exe"},
		{"ProductName", "morning"},
		{"ProductVersion", verText},
	}
	stringChildren := make([][]byte, 0, len(stringEntries))
	for _, entry := range stringEntries {
		stringChildren = append(stringChildren, writeVersionBlock(entry.k, 1, encodeUTF16Null(entry.v), true))
	}
	stringTable := writeVersionBlock("040904b0", 1, nil, false, stringChildren...)
	stringFileInfo := writeVersionBlock("StringFileInfo", 1, nil, false, stringTable)

	translationVal := make([]byte, 4)
	binary.LittleEndian.PutUint16(translationVal[0:2], uint16(langENUS))
	binary.LittleEndian.PutUint16(translationVal[2:4], 0x04B0)
	translation := writeVersionBlock("Translation", 0, translationVal, false)
	varFileInfo := writeVersionBlock("VarFileInfo", 1, nil, false, translation)

	return writeVersionBlock("VS_VERSION_INFO", 0, fixed, false, stringFileInfo, varFileInfo)
}

func buildResourceSection(leaves []resourceLeaf) ([]byte, []coffReloc) {
	type idGroup struct {
		resID  uint32
		leaves []resourceLeaf
	}
	type typeGroup struct {
		typeID uint32
		ids    []*idGroup
	}
	sorted := slices.Clone(leaves)
	slices.SortFunc(sorted, func(a, b resourceLeaf) int {
		if a.typeID != b.typeID {
			return cmpUint32(a.typeID, b.typeID)
		}
		if a.resID != b.resID {
			return cmpUint32(a.resID, b.resID)
		}
		return cmpUint32(a.langID, b.langID)
	})
	var types []*typeGroup
	for _, leaf := range sorted {
		var tg *typeGroup
		if len(types) > 0 && types[len(types)-1].typeID == leaf.typeID {
			tg = types[len(types)-1]
		} else {
			tg = &typeGroup{typeID: leaf.typeID}
			types = append(types, tg)
		}
		var ig *idGroup
		if len(tg.ids) > 0 && tg.ids[len(tg.ids)-1].resID == leaf.resID {
			ig = tg.ids[len(tg.ids)-1]
		} else {
			ig = &idGroup{resID: leaf.resID}
			tg.ids = append(tg.ids, ig)
		}
		ig.leaves = append(ig.leaves, leaf)
	}

	offset := uint32(16 + len(types)*8)
	typeDirOffsets := make([]uint32, len(types))
	for i, tg := range types {
		typeDirOffsets[i] = offset
		offset += uint32(16 + len(tg.ids)*8)
	}
	idDirOffsets := make([][]uint32, len(types))
	for i, tg := range types {
		idDirOffsets[i] = make([]uint32, len(tg.ids))
		for j, ig := range tg.ids {
			idDirOffsets[i][j] = offset
			offset += uint32(16 + len(ig.leaves)*8)
		}
	}
	dataEntryOffsets := make([][][]uint32, len(types))
	for i, tg := range types {
		dataEntryOffsets[i] = make([][]uint32, len(tg.ids))
		for j, ig := range tg.ids {
			dataEntryOffsets[i][j] = make([]uint32, len(ig.leaves))
			for k := range ig.leaves {
				dataEntryOffsets[i][j][k] = offset
				offset += 16
			}
		}
	}
	dataOffsets := make([][][]uint32, len(types))
	for i, tg := range types {
		dataOffsets[i] = make([][]uint32, len(tg.ids))
		for j, ig := range tg.ids {
			dataOffsets[i][j] = make([]uint32, len(ig.leaves))
			for k, leaf := range ig.leaves {
				offset = align4(offset)
				dataOffsets[i][j][k] = offset
				offset += uint32(len(leaf.data))
			}
		}
	}
	totalSize := align4(offset)

	buf := make([]byte, totalSize)
	writeDirHeader(buf, 0, uint16(len(types)))
	for i, tg := range types {
		writeDirEntry(buf, uint32(16+i*8), tg.typeID, typeDirOffsets[i]|0x80000000)
	}
	for i, tg := range types {
		dirOff := typeDirOffsets[i]
		writeDirHeader(buf, dirOff, uint16(len(tg.ids)))
		for j, ig := range tg.ids {
			writeDirEntry(buf, dirOff+uint32(16+j*8), ig.resID, idDirOffsets[i][j]|0x80000000)
		}
	}
	for i, tg := range types {
		for j, ig := range tg.ids {
			dirOff := idDirOffsets[i][j]
			writeDirHeader(buf, dirOff, uint16(len(ig.leaves)))
			for k, leaf := range ig.leaves {
				writeDirEntry(buf, dirOff+uint32(16+k*8), leaf.langID, dataEntryOffsets[i][j][k])
			}
		}
	}
	var relocs []coffReloc
	for i, tg := range types {
		for j, ig := range tg.ids {
			for k, leaf := range ig.leaves {
				entryOff := dataEntryOffsets[i][j][k]
				dataOff := dataOffsets[i][j][k]
				binary.LittleEndian.PutUint32(buf[entryOff:entryOff+4], dataOff)
				binary.LittleEndian.PutUint32(buf[entryOff+4:entryOff+8], uint32(len(leaf.data)))
				binary.LittleEndian.PutUint32(buf[entryOff+8:entryOff+12], 0)
				binary.LittleEndian.PutUint32(buf[entryOff+12:entryOff+16], 0)
				copy(buf[dataOff:], leaf.data)
				relocs = append(relocs, coffReloc{
					virtualAddress:   entryOff,
					symbolTableIndex: 0,
					relocType:        imageRelAMD64Addr32NB,
				})
			}
		}
	}
	return buf, relocs
}

func writeDirHeader(buf []byte, off uint32, idEntries uint16) {
	binary.LittleEndian.PutUint16(buf[off+14:off+16], idEntries)
}

func writeDirEntry(buf []byte, off, id, target uint32) {
	binary.LittleEndian.PutUint32(buf[off:off+4], id)
	binary.LittleEndian.PutUint32(buf[off+4:off+8], target)
}

func align4(n uint32) uint32 {
	return (n + 3) &^ 3
}

func cmpUint32(a, b uint32) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func buildCOFFObject(rsrc []byte, relocs []coffReloc) []byte {
	const (
		fileHeaderSize    = 20
		sectionHeaderSize = 40
		relocSize         = 10
		symbolSize        = 18
	)
	rawOff := uint32(fileHeaderSize + sectionHeaderSize)
	relocOff := rawOff + uint32(len(rsrc))
	symOff := relocOff + uint32(len(relocs)*relocSize)

	var out bytes.Buffer
	var fileHdr [fileHeaderSize]byte
	binary.LittleEndian.PutUint16(fileHdr[0:2], imageFileMachineAMD64)
	binary.LittleEndian.PutUint16(fileHdr[2:4], 1)
	binary.LittleEndian.PutUint32(fileHdr[8:12], symOff)
	binary.LittleEndian.PutUint32(fileHdr[12:16], 1)
	out.Write(fileHdr[:])

	var secHdr [sectionHeaderSize]byte
	copy(secHdr[0:8], ".rsrc")
	binary.LittleEndian.PutUint32(secHdr[16:20], uint32(len(rsrc)))
	binary.LittleEndian.PutUint32(secHdr[20:24], rawOff)
	binary.LittleEndian.PutUint32(secHdr[24:28], relocOff)
	binary.LittleEndian.PutUint16(secHdr[32:34], uint16(len(relocs)))
	binary.LittleEndian.PutUint32(secHdr[36:40], imageScnInitializedData|imageScnMemRead)
	out.Write(secHdr[:])

	out.Write(rsrc)

	for _, rel := range relocs {
		var rbuf [relocSize]byte
		binary.LittleEndian.PutUint32(rbuf[0:4], rel.virtualAddress)
		binary.LittleEndian.PutUint32(rbuf[4:8], rel.symbolTableIndex)
		binary.LittleEndian.PutUint16(rbuf[8:10], rel.relocType)
		out.Write(rbuf[:])
	}

	var sym [symbolSize]byte
	copy(sym[0:8], ".rsrc")
	binary.LittleEndian.PutUint16(sym[12:14], 1)
	sym[16] = imageSymClassStatic
	out.Write(sym[:])

	var strTabSize [4]byte
	binary.LittleEndian.PutUint32(strTabSize[:], 4)
	out.Write(strTabSize[:])

	return out.Bytes()
}
