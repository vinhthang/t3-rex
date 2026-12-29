package bridge

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// UEKMaxNoteFileSize is Oracle UEK's MAX_FILE_NOTE_SIZE (4 MiB) limit in fs/binfmt_elf.c.
const UEKMaxNoteFileSize uint64 = 4 * 1024 * 1024

const (
	elfClass64        = 2
	elfData2LSB       = 1
	elfPtNote         = 4
	elfNoteHeaderSize = 12
)

// TrimmedElfNote records one PT_NOTE program header whose p_filesz was shrunk for Oracle UEK.
type TrimmedElfNote struct {
	Index           int    `json:"index"`
	OldFileSize     uint64 `json:"old_file_size"`
	TrimmedFileSize uint64 `json:"trimmed_file_size"`
}

// TrimElfNotesForUEK shrinks each oversized PT_NOTE's p_filesz in place to the whole ELF notes
// fitting within 4 MiB while preserving p_memsz so Node SEA's postject_find_resource still works.
func TrimElfNotesForUEK(data []byte) ([]TrimmedElfNote, error) {
	if len(data) < 64 ||
		data[0] != 0x7f || data[1] != 'E' || data[2] != 'L' || data[3] != 'F' ||
		data[4] != elfClass64 || data[5] != elfData2LSB {
		return nil, errors.New("expected a little-endian ELF64 executable")
	}

	phOff := binary.LittleEndian.Uint64(data[32:40])
	phEntSize := uint64(binary.LittleEndian.Uint16(data[54:56]))
	phNum := uint64(binary.LittleEndian.Uint16(data[56:58]))
	fileLen := uint64(len(data))

	if phEntSize < 56 || phOff > fileLen || phNum > (fileLen-phOff)/phEntSize {
		return nil, errors.New("invalid ELF64 program header table")
	}

	var trimmed []TrimmedElfNote
	for i := uint64(0); i < phNum; i++ {
		hdr := phOff + i*phEntSize
		pType := binary.LittleEndian.Uint32(data[hdr : hdr+4])
		if pType != elfPtNote {
			continue
		}
		pOffset := binary.LittleEndian.Uint64(data[hdr+8 : hdr+16])
		pFileSz := binary.LittleEndian.Uint64(data[hdr+32 : hdr+40])
		if pFileSz <= UEKMaxNoteFileSize {
			continue
		}
		if pOffset > fileLen || pFileSz > fileLen-pOffset {
			return nil, fmt.Errorf("PT_NOTE %d extends past end of file", i)
		}

		pAlign := binary.LittleEndian.Uint64(data[hdr+48 : hdr+56])
		align := uint64(4)
		if pAlign == 8 {
			align = 8
		}
		alignUp := func(v uint64) uint64 {
			rem := v % align
			if rem == 0 {
				return v
			}
			return v + (align - rem)
		}

		var kept uint64
		for kept+elfNoteHeaderSize <= UEKMaxNoteFileSize {
			pos := pOffset + kept
			nameSz := uint64(binary.LittleEndian.Uint32(data[pos : pos+4]))
			descSz := uint64(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
			if nameSz > UEKMaxNoteFileSize || descSz > UEKMaxNoteFileSize {
				break
			}
			afterName := alignUp(kept + elfNoteHeaderSize + nameSz)
			end := alignUp(afterName + descSz)
			if end > UEKMaxNoteFileSize || end > pFileSz {
				break
			}
			kept = end
		}
		if kept == 0 {
			return nil, fmt.Errorf("PT_NOTE %d starts with a note larger than 4 MiB", i)
		}

		binary.LittleEndian.PutUint64(data[hdr+32:hdr+40], kept)
		trimmed = append(trimmed, TrimmedElfNote{
			Index:           int(i),
			OldFileSize:     pFileSz,
			TrimmedFileSize: kept,
		})
	}
	return trimmed, nil
}

// PatchELFForUEK resolves symlinks at path, trims oversized PT_NOTE p_filesz entries if present,
// and atomically swaps in a synced replacement inode so running binaries never fail with ETXTBSY.
func PatchELFForUEK(path string) ([]TrimmedElfNote, error) {
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("resolve path %s: %w", path, err)
	}
	info, err := os.Stat(realPath)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", realPath, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", realPath)
	}

	data, err := os.ReadFile(realPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", realPath, err)
	}
	trimmed, err := TrimElfNotesForUEK(data)
	if err != nil {
		return nil, fmt.Errorf("trim ELF notes %s: %w", realPath, err)
	}
	if len(trimmed) == 0 {
		return nil, nil
	}

	dir := filepath.Dir(realPath)
	base := filepath.Base(realPath)
	tmp, err := os.CreateTemp(dir, "."+base+".uek-*")
	if err != nil {
		return nil, fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	abortTmp := func(opErr error, closeFirst bool) ([]TrimmedElfNote, error) {
		var closeErr error
		if closeFirst {
			closeErr = tmp.Close()
		}
		removeErr := os.Remove(tmpName)
		if errors.Is(removeErr, os.ErrNotExist) {
			removeErr = nil
		}
		return nil, errors.Join(opErr, closeErr, removeErr)
	}

	if _, err := tmp.Write(data); err != nil {
		return abortTmp(fmt.Errorf("write temp file %s: %w", tmpName, err), true)
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return abortTmp(fmt.Errorf("chmod temp file %s: %w", tmpName, err), true)
	}
	if err := tmp.Sync(); err != nil {
		return abortTmp(fmt.Errorf("sync temp file %s: %w", tmpName, err), true)
	}
	if err := tmp.Close(); err != nil {
		return abortTmp(fmt.Errorf("close temp file %s: %w", tmpName, err), false)
	}
	if err := os.Rename(tmpName, realPath); err != nil {
		return abortTmp(fmt.Errorf("atomic replace %s: %w", realPath, err), false)
	}
	return trimmed, nil
}
