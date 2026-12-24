package releasearchive

import (
	"bytes"
	"debug/elf"
	"debug/pe"
	"encoding/binary"
	"errors"
	"fmt"
)

// -trimpath deliberately removes -ldflags from Go build settings. Inspect the
// linked string variables used by version/health instead of trusting a manifest.
type binaryObject struct {
	addresses map[string]uint64
	read      func(uint64, uint64) ([]byte, error)
}

func openBinary(data []byte) (*binaryObject, error) {
	addresses := make(map[string]uint64)
	var readAddress func(uint64, uint64) ([]byte, error)
	if object, err := elf.NewFile(bytes.NewReader(data)); err == nil {
		defer object.Close()
		if object.Class != elf.ELFCLASS64 || object.Data != elf.ELFDATA2LSB {
			return nil, errors.New("unsupported ELF word format")
		}
		symbols, err := object.Symbols()
		if err != nil {
			return nil, err
		}
		for _, symbol := range symbols {
			addresses[symbol.Name] = symbol.Value
		}
		readAddress = func(address, size uint64) ([]byte, error) {
			for _, segment := range object.Progs {
				if segment.Type == elf.PT_LOAD && address >= segment.Vaddr && address-segment.Vaddr <= segment.Filesz && size <= segment.Filesz-(address-segment.Vaddr) {
					offset := segment.Off + address - segment.Vaddr
					if offset <= uint64(len(data)) && size <= uint64(len(data))-offset {
						return data[offset : offset+size], nil
					}
				}
			}
			return nil, errors.New("ELF identity address is outside file")
		}
	} else if object, err := pe.NewFile(bytes.NewReader(data)); err == nil {
		defer object.Close()
		header, ok := object.OptionalHeader.(*pe.OptionalHeader64)
		if !ok {
			return nil, errors.New("unsupported PE word format")
		}
		for _, symbol := range object.Symbols {
			if symbol.SectionNumber > 0 && int(symbol.SectionNumber) <= len(object.Sections) {
				addresses[symbol.Name] = header.ImageBase + uint64(object.Sections[symbol.SectionNumber-1].VirtualAddress) + uint64(symbol.Value)
			}
		}
		readAddress = func(address, size uint64) ([]byte, error) {
			for _, section := range object.Sections {
				base := header.ImageBase + uint64(section.VirtualAddress)
				if address >= base && address-base <= uint64(section.Size) && size <= uint64(section.Size)-(address-base) {
					offset := uint64(section.Offset) + address - base
					if offset <= uint64(len(data)) && size <= uint64(len(data))-offset {
						return data[offset : offset+size], nil
					}
				}
			}
			return nil, errors.New("PE identity address is outside file")
		}
	} else {
		return nil, errors.New("unsupported identity binary format")
	}
	return &binaryObject{addresses: addresses, read: readAddress}, nil
}

// BinaryIdentity reads the actual linked version variables, without executing a package.
func BinaryIdentity(data []byte) (map[string]string, error) {
	object, err := openBinary(data)
	if err != nil {
		return nil, err
	}
	addresses, readAddress := object.addresses, object.read
	result := make(map[string]string)
	for key, name := range map[string]string{"version": "Version", "commit": "Commit", "build_time": "BuildTime", "schema_min": "SchemaMinVar", "schema_max": "SchemaMaxVar"} {
		address, ok := addresses["fls-go/internal/buildinfo."+name]
		if !ok {
			return nil, fmt.Errorf("missing linked identity: %s", name)
		}
		value, err := readAddress(address, 16)
		if err != nil {
			return nil, err
		}
		pointer, size := binary.LittleEndian.Uint64(value[:8]), binary.LittleEndian.Uint64(value[8:])
		if size == 0 || size > 4096 {
			return nil, errors.New("invalid linked identity length")
		}
		text, err := readAddress(pointer, size)
		if err != nil {
			return nil, err
		}
		result[key] = string(text)
	}
	return result, nil
}
