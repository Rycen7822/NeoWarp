// Command gen_winres builds Windows COFF (.syso) icon resource objects from an .ico file.
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	icoPath := flag.String("ico", "assets/icons/icon.ico", "path to source .ico file")
	dirs := flag.String("dirs", "cmd/neowarp,cmd/neowarp-shim", "comma-separated target package directories")
	flag.Parse()

	icoData, err := os.ReadFile(*icoPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen_winres: read %s: %v\n", *icoPath, err)
		os.Exit(1)
	}
	res, err := parseICO(icoData)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen_winres: parse %s: %v\n", *icoPath, err)
		os.Exit(1)
	}

	arches := []struct {
		name       string
		machine    uint16
		relocation uint16
	}{
		{"amd64", 0x8664, 0x0003},
		{"arm64", 0xAA64, 0x0002},
	}
	for _, rawDir := range strings.Split(*dirs, ",") {
		dir := strings.TrimSpace(rawDir)
		if dir == "" {
			continue
		}
		for _, a := range arches {
			syso := buildCOFF(res, a.machine, a.relocation)
			out := filepath.Join(dir, "rsrc_windows_"+a.name+".syso")
			if err := os.WriteFile(out, syso, 0o644); err != nil {
				fmt.Fprintf(os.Stderr, "gen_winres: write %s: %v\n", out, err)
				os.Exit(1)
			}
			fmt.Printf("wrote %s (%d bytes)\n", out, len(syso))
		}
	}
}

func parseICO(data []byte) (map[uint16]map[uint16][]byte, error) {
	if len(data) < 6 {
		return nil, fmt.Errorf("file too small (%d bytes)", len(data))
	}
	le := binary.LittleEndian
	reserved := le.Uint16(data[0:2])
	resType := le.Uint16(data[2:4])
	count := int(le.Uint16(data[4:6]))
	if reserved != 0 || resType != 1 || count <= 0 {
		return nil, fmt.Errorf("invalid ICO header (reserved=%d type=%d count=%d)", reserved, resType, count)
	}
	if len(data) < 6+count*16 {
		return nil, fmt.Errorf("truncated ICO directory")
	}

	const (
		rtIcon      = 3
		rtGroupIcon = 14
	)
	icons := make(map[uint16][]byte, count)
	var group bytes.Buffer
	_ = binary.Write(&group, le, [3]uint16{0, 1, uint16(count)})
	for i := range count {
		off := 6 + i*16
		entry := data[off : off+16]
		size := int(le.Uint32(entry[8:12]))
		imgOff := int(le.Uint32(entry[12:16]))
		if size <= 0 || imgOff < 0 || imgOff+size > len(data) {
			return nil, fmt.Errorf("entry %d out of bounds (off=%d size=%d)", i, imgOff, size)
		}
		id := uint16(i + 1)
		icons[id] = append([]byte(nil), data[imgOff:imgOff+size]...)
		group.Write(entry[:12])
		_ = binary.Write(&group, le, id)
	}
	return map[uint16]map[uint16][]byte{
		rtIcon:      icons,
		rtGroupIcon: {1: group.Bytes()},
	}, nil
}

func buildCOFF(res map[uint16]map[uint16][]byte, machine, relocation uint16) []byte {
	const langEnUS = 0x0409
	types := sortedKeys(res)
	dirSize := func(n int) int { return 16 + 8*n }
	size := dirSize(len(types))
	count := 0
	for _, t := range types {
		size += dirSize(len(res[t])) + len(res[t])*dirSize(1)
		count += len(res[t])
	}
	entriesAt := size
	dataAt := entriesAt + 16*count

	raw := make([]byte, dataAt)
	le := binary.LittleEndian
	setDirCount := func(at, n int) {
		le.PutUint16(raw[at+14:], uint16(n))
	}
	var relocs []uint32
	var data bytes.Buffer
	setDirCount(0, len(types))
	next := dirSize(len(types))
	entry := entriesAt
	for i, t := range types {
		le.PutUint32(raw[16+8*i:], uint32(t))
		le.PutUint32(raw[16+8*i+4:], uint32(next)|0x80000000)
		ids := sortedKeys(res[t])
		idDir := next
		setDirCount(idDir, len(ids))
		next += dirSize(len(ids))
		for j, id := range ids {
			le.PutUint32(raw[idDir+16+8*j:], uint32(id))
			le.PutUint32(raw[idDir+16+8*j+4:], uint32(next)|0x80000000)
			setDirCount(next, 1)
			le.PutUint32(raw[next+16:], langEnUS)
			le.PutUint32(raw[next+20:], uint32(entry))
			next += dirSize(1)

			for data.Len()%8 != 0 {
				data.WriteByte(0)
			}
			le.PutUint32(raw[entry:], uint32(dataAt+data.Len()))
			le.PutUint32(raw[entry+4:], uint32(len(res[t][id])))
			relocs = append(relocs, uint32(entry))
			entry += 16
			data.Write(res[t][id])
		}
	}
	raw = append(raw, data.Bytes()...)
	for len(raw)%4 != 0 {
		raw = append(raw, 0)
	}

	var out bytes.Buffer
	const headerSize, sectionHeaderSize = 20, 40
	rawAt := headerSize + sectionHeaderSize
	relocAt := rawAt + len(raw)
	symbolsAt := relocAt + 10*len(relocs)
	_ = binary.Write(&out, le, struct {
		Machine, Sections                   uint16
		Time, Symbols, SymbolCount          uint32
		OptionalHeaderSize, Characteristics uint16
	}{machine, 1, 0, uint32(symbolsAt), 1, 0, 0})
	_ = binary.Write(&out, le, struct {
		Name                                        [8]byte
		VirtualSize, VirtualAddress, RawSize, RawAt uint32
		RelocAt, LineNumbersAt                      uint32
		Relocs, LineNumbers                         uint16
		Characteristics                             uint32
	}{[8]byte{'.', 'r', 's', 'r', 'c'}, 0, 0, uint32(len(raw)), uint32(rawAt), uint32(relocAt), 0, uint16(len(relocs)), 0, 0x40000040})
	out.Write(raw)
	for _, r := range relocs {
		_ = binary.Write(&out, le, r)
		_ = binary.Write(&out, le, uint32(0))
		_ = binary.Write(&out, le, relocation)
	}
	out.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	_ = binary.Write(&out, le, uint32(0))
	_ = binary.Write(&out, le, uint16(1))
	_ = binary.Write(&out, le, uint16(0))
	out.Write([]byte{3, 0})
	_ = binary.Write(&out, le, uint32(4))
	return out.Bytes()
}

func sortedKeys[V any](m map[uint16]V) []uint16 {
	keys := make([]uint16, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
