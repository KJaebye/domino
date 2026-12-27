// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/macho"
	"embed"
	"encoding/binary"
	"errors"
	"io"
	"os"
)

//go:embed launcherdata/*
var launchers embed.FS

const uuidCommand = 0x1b
const uuidSize = 24

func launcherUUID(f *macho.File) ([]byte, error) {
	var uuid []byte
	for _, cmd := range f.Loads {
		raw := cmd.Raw()
		if len(raw) < 8 {
			return nil, errors.New("truncated Mach-O command")
		}
		if f.ByteOrder.Uint32(raw) != uuidCommand {
			continue
		}
		if uuid != nil || len(raw) != uuidSize {
			return nil, errors.New("invalid launcher UUID command")
		}
		uuid = raw[8:]
	}
	return uuid, nil
}

// Generate an identifier from our launcher and application ID before signing.
// Go 1.19 omits LC_UUID. Only use zero-filled header padding in our embedded
// 64-bit Mach-O. Never shift sections or edit an installed app or core.
func identifyLauncher(data []byte, identity string) error {
	f, e := macho.NewFile(bytes.NewReader(data))
	if e != nil {
		return e
	}
	defer f.Close()
	if f.Magic != macho.Magic64 || f.Type != macho.TypeExec || f.ByteOrder != binary.LittleEndian || identity == "" {
		return errors.New("invalid launcher format")
	}
	hash := sha256.New()
	hash.Write([]byte(identity + "\x00"))
	hash.Write(data)
	id := hash.Sum(nil)[:16]
	id[6] = id[6]&0xf | 0x80
	id[8] = id[8]&0x3f | 0x80
	order := f.ByteOrder
	if _, e = launcherUUID(f); e != nil {
		return e
	}
	offset := 32
	for _, cmd := range f.Loads {
		if order.Uint32(cmd.Raw()) == uuidCommand {
			copy(data[offset+8:offset+uuidSize], id)
			return nil
		}
		offset += len(cmd.Raw())
	}
	end := offset + uuidSize
	if offset != 32+int(f.Cmdsz) || end > len(data) || len(f.Sections) == 0 || !bytes.Equal(data[offset:end], make([]byte, uuidSize)) {
		return errors.New("no launcher UUID padding")
	}
	for _, section := range f.Sections {
		if section.Offset > 0 && int(section.Offset) < end {
			return errors.New("launcher UUID overlaps section")
		}
	}
	order.PutUint32(data[16:], f.Ncmd+1)
	order.PutUint32(data[20:], f.Cmdsz+uuidSize)
	order.PutUint32(data[offset:], uuidCommand)
	order.PutUint32(data[offset+4:], uuidSize)
	copy(data[offset+8:end], id)
	return nil
}
func writeLauncher(path, arch, identity string) error {
	compressed, e := launchers.ReadFile("launcherdata/" + arch + ".gz")
	if e != nil {
		return errors.New("native launcher missing; rebuild Domino with make build")
	}
	reader, e := gzip.NewReader(bytes.NewReader(compressed))
	if e != nil {
		return e
	}
	defer reader.Close()
	const limit = 16 << 20
	data, e := io.ReadAll(io.LimitReader(reader, limit+1))
	if e != nil || len(data) > limit {
		return errors.New("invalid embedded launcher")
	}
	if e = identifyLauncher(data, identity); e != nil {
		return e
	}
	if e = save(path, data); e != nil {
		return e
	}
	return os.Chmod(path, 0700)
}
func verifyLauncherUUID(path string) error {
	f, e := macho.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	uuid, e := launcherUUID(f)
	if e != nil || len(uuid) != 16 || bytes.Equal(uuid, make([]byte, 16)) {
		return errors.New("missing or invalid native launcher UUID")
	}
	return nil
}
