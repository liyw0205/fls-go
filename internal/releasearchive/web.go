package releasearchive

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io/fs"
	"sort"
	"strings"
)

// EmbeddedWeb inspects the Go 1.26 64-bit embed.FS layout. Unknown layouts or
// missing symbols fail closed; installation never executes a candidate binary.
func EmbeddedWeb(data []byte) (map[string][]byte, string, error) {
	object, err := openBinary(data)
	if err != nil {
		return nil, "", err
	}
	address, ok := object.addresses["fls-go/web.embedded"]
	if !ok {
		return nil, "", errors.New("missing embedded Web symbol")
	}
	value, err := object.read(address, 8)
	if err != nil {
		return nil, "", err
	}
	header, err := object.read(binary.LittleEndian.Uint64(value), 24)
	if err != nil {
		return nil, "", err
	}
	base, count, capacity := binary.LittleEndian.Uint64(header), binary.LittleEndian.Uint64(header[8:]), binary.LittleEndian.Uint64(header[16:])
	if count == 0 || count > 512 || count != capacity {
		return nil, "", errors.New("invalid embedded Web table")
	}
	table, err := object.read(base, count*48)
	if err != nil {
		return nil, "", err
	}
	files := make(map[string][]byte)
	names := make([]string, 0)
	seen := make(map[string]bool)
	for i := uint64(0); i < count; i++ {
		entry := table[i*48 : (i+1)*48]
		length := binary.LittleEndian.Uint64(entry[8:])
		if length == 0 || length > 1024 {
			return nil, "", errors.New("invalid embedded Web name length")
		}
		nameBytes, err := object.read(binary.LittleEndian.Uint64(entry), length)
		if err != nil {
			return nil, "", err
		}
		name := string(nameBytes)
		if seen[name] || !fs.ValidPath(strings.TrimSuffix(name, "/")) || strings.ContainsAny(name, "\\:\x00") {
			return nil, "", errors.New("unsafe or duplicate embedded Web name")
		}
		seen[name] = true
		size := binary.LittleEndian.Uint64(entry[24:])
		if strings.HasSuffix(name, "/") {
			if size != 0 {
				return nil, "", errors.New("embedded directory has payload")
			}
			continue
		}
		if !strings.HasPrefix(name, "dist/") || size == 0 || size > 16<<20 || len(files) >= 256 {
			return nil, "", errors.New("invalid embedded Web file")
		}
		content, err := object.read(binary.LittleEndian.Uint64(entry[16:]), size)
		if err != nil {
			return nil, "", err
		}
		name = strings.TrimPrefix(name, "dist/")
		files[name] = content
		names = append(names, name)
	}
	if len(files) < 3 || files["index.html"] == nil || files["build.json"] == nil {
		return nil, "", errors.New("incomplete embedded Web")
	}
	sort.Strings(names)
	hash := sha256.New()
	for _, name := range names {
		hash.Write([]byte(name))
		hash.Write([]byte{0})
		hash.Write(files[name])
		hash.Write([]byte{0})
	}
	return files, hex.EncodeToString(hash.Sum(nil)), nil
}
