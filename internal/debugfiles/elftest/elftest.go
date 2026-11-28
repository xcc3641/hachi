// Package elftest builds minimal ELF64 shared objects for tests: a dynamic
// and a static symbol table, an optional DT_SONAME and a .debug_info section
// whose declared size costs no bytes (SHT_NOBITS), so "has Dart snapshot
// symbols" and "DWARF over the cap" can be tested without real binaries.
package elftest

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
)

// Spec describes the object.
type Spec struct {
	SONAME       string
	Dynsym       []string // .dynsym names
	Symtab       []string // .symtab names
	ExtraStrings []string // in .dynstr, referenced by no symbol
	DebugBytes   uint64   // declared .debug_info size; 0 = no section
}

type section struct {
	name       string
	typ        elf.SectionType
	data       []byte
	size       uint64 // for NOBITS
	link       uint32
	entsize    uint64
	nameOffset uint32
}

func strtab(names ...string) ([]byte, map[string]uint32) {
	b := []byte{0}
	offs := map[string]uint32{}
	for _, n := range names {
		if _, ok := offs[n]; ok || n == "" {
			continue
		}
		offs[n] = uint32(len(b))
		b = append(b, n...)
		b = append(b, 0)
	}
	return b, offs
}

func symbols(names []string, offs map[string]uint32) []byte {
	var b bytes.Buffer
	b.Write(make([]byte, 24)) // null symbol
	for _, n := range names {
		var e [24]byte
		binary.LittleEndian.PutUint32(e[0:], offs[n])
		e[4] = byte(elf.STB_GLOBAL)<<4 | byte(elf.STT_OBJECT)
		binary.LittleEndian.PutUint16(e[6:], 1)
		binary.LittleEndian.PutUint64(e[8:], 0x1000)
		binary.LittleEndian.PutUint64(e[16:], 8)
		b.Write(e[:])
	}
	return b.Bytes()
}

// Build returns the ELF bytes.
func Build(s Spec) []byte {
	dynstr, doffs := strtab(append(append([]string{s.SONAME}, s.Dynsym...), s.ExtraStrings...)...)
	var dyn bytes.Buffer
	if s.SONAME != "" {
		_ = binary.Write(&dyn, binary.LittleEndian, [2]uint64{uint64(elf.DT_SONAME), uint64(doffs[s.SONAME])})
	}
	_ = binary.Write(&dyn, binary.LittleEndian, [2]uint64{uint64(elf.DT_NULL), 0})
	str, soffs := strtab(s.Symtab...)
	secs := []*section{
		{},
		{name: ".dynstr", typ: elf.SHT_STRTAB, data: dynstr},
		{name: ".dynsym", typ: elf.SHT_DYNSYM, data: symbols(s.Dynsym, doffs), link: 1, entsize: 24},
		{name: ".dynamic", typ: elf.SHT_DYNAMIC, data: dyn.Bytes(), link: 1, entsize: 16},
		{name: ".strtab", typ: elf.SHT_STRTAB, data: str},
		{name: ".symtab", typ: elf.SHT_SYMTAB, data: symbols(s.Symtab, soffs), link: 4, entsize: 24},
	}
	if s.DebugBytes > 0 {
		secs = append(secs, &section{name: ".debug_info", typ: elf.SHT_NOBITS, size: s.DebugBytes})
	}
	shstr := []byte{0}
	for _, sec := range secs[1:] {
		sec.nameOffset = uint32(len(shstr))
		shstr = append(shstr, sec.name...)
		shstr = append(shstr, 0)
	}
	shstrSec := &section{name: ".shstrtab", typ: elf.SHT_STRTAB, nameOffset: uint32(len(shstr))}
	shstr = append(shstr, ".shstrtab\x00"...)
	shstrSec.data = shstr
	secs = append(secs, shstrSec)

	out := make([]byte, 64)
	offsets := make([]uint64, len(secs))
	for i, sec := range secs {
		for len(out)%8 != 0 {
			out = append(out, 0)
		}
		offsets[i] = uint64(len(out))
		out = append(out, sec.data...)
	}
	for len(out)%8 != 0 {
		out = append(out, 0)
	}
	shoff := uint64(len(out))
	for i, sec := range secs {
		var h [64]byte
		if i > 0 {
			size := uint64(len(sec.data))
			if sec.typ == elf.SHT_NOBITS {
				size = sec.size
			}
			binary.LittleEndian.PutUint32(h[0:], sec.nameOffset)
			binary.LittleEndian.PutUint32(h[4:], uint32(sec.typ))
			binary.LittleEndian.PutUint64(h[24:], offsets[i])
			binary.LittleEndian.PutUint64(h[32:], size)
			binary.LittleEndian.PutUint32(h[40:], sec.link)
			binary.LittleEndian.PutUint64(h[48:], 1)
			binary.LittleEndian.PutUint64(h[56:], sec.entsize)
		}
		out = append(out, h[:]...)
	}
	copy(out, []byte{0x7f, 'E', 'L', 'F', byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)})
	binary.LittleEndian.PutUint16(out[16:], uint16(elf.ET_DYN))
	binary.LittleEndian.PutUint16(out[18:], uint16(elf.EM_AARCH64))
	binary.LittleEndian.PutUint32(out[20:], uint32(elf.EV_CURRENT))
	binary.LittleEndian.PutUint64(out[40:], shoff)
	binary.LittleEndian.PutUint16(out[52:], 64) // e_ehsize
	binary.LittleEndian.PutUint16(out[54:], 56) // e_phentsize
	binary.LittleEndian.PutUint16(out[58:], 64) // e_shentsize
	binary.LittleEndian.PutUint16(out[60:], uint16(len(secs)))
	binary.LittleEndian.PutUint16(out[62:], uint16(len(secs)-1))
	return out
}
