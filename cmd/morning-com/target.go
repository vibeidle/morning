// Package main provides the Windows console launcher companion for morning.
package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

const (
	targetMarkerSuffix = "\x00morning-com-target"
)

func resolveTargetFromBytes(selfPath string, tail []byte) string {
	exeName := parseTargetMarker(tail)
	if exeName == "" {
		base := filepath.Base(selfPath)
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		if stem == "" {
			stem = "morning"
		}
		exeName = stem + ".exe"
	}
	return filepath.Join(filepath.Dir(selfPath), exeName)
}

func parseTargetMarker(tail []byte) string {
	suffix := []byte(targetMarkerSuffix)
	if !bytes.HasSuffix(tail, suffix) {
		return ""
	}
	before := tail[:len(tail)-len(suffix)]
	sep := bytes.LastIndexByte(before, 0)
	if sep < 0 {
		return ""
	}
	name := string(before[sep+1:])
	if !validTargetName(name) {
		return ""
	}
	return name
}

func validTargetName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, `/\:`)
}

func extractArgsTail(cmdLine string) string {
	s := strings.TrimLeft(cmdLine, " \t")
	if s == "" {
		return ""
	}
	if s[0] == '"' {
		s = s[1:]
		if idx := strings.IndexByte(s, '"'); idx >= 0 {
			s = s[idx+1:]
		} else {
			return ""
		}
	} else {
		if idx := strings.IndexAny(s, " \t"); idx >= 0 {
			s = s[idx+1:]
		} else {
			return ""
		}
	}
	return strings.TrimLeft(s, " \t")
}

func quoteArgv0(path string) string {
	if strings.ContainsAny(path, " \t\"") {
		return `"` + strings.ReplaceAll(path, `"`, `\"`) + `"`
	}
	return path
}

func buildChildCommandLine(target, tailArgs string) string {
	cmdLine := quoteArgv0(target)
	if tailArgs != "" {
		cmdLine += " " + tailArgs
	}
	return cmdLine
}

func withMorningComEnv(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		key, _, ok := strings.Cut(kv, "=")
		if ok && strings.EqualFold(key, "MORNING_COM") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "MORNING_COM=1")
}

func createUnicodeEnvBlock(env []string) []uint16 {
	var block []uint16
	for _, entry := range env {
		if entry == "" {
			continue
		}
		block = append(block, utf16.Encode([]rune(entry))...)
		block = append(block, 0)
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	block = append(block, 0)
	return block
}
