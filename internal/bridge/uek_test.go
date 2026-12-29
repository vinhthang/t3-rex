package bridge_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/vinhthang/t3-rex/internal/bridge"
)

func buildNote(name string, descSize int) []byte {
	pad4 := func(n int) int { return ((n + 3) / 4) * 4 }
	nameBytes := append([]byte(name), 0)
	total := 12 + pad4(len(nameBytes)) + pad4(descSize)
	buf := make([]byte, total)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(len(nameBytes)))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(descSize))
	copy(buf[12:], nameBytes)
	return buf
}

func buildTestELF(notes ...[]byte) []byte {
	const notesOffset = 64 + 56
	totalNotes := 0
	for _, n := range notes {
		totalNotes += len(n)
	}
	buf := make([]byte, notesOffset+totalNotes)
	copy(buf[0:6], []byte{0x7f, 'E', 'L', 'F', 2, 1})
	binary.LittleEndian.PutUint64(buf[32:40], 64)
	binary.LittleEndian.PutUint16(buf[54:56], 56)
	binary.LittleEndian.PutUint16(buf[56:58], 1)

	// PT_NOTE program header at offset 64.
	binary.LittleEndian.PutUint32(buf[64:68], 4)
	binary.LittleEndian.PutUint64(buf[64+8:64+16], notesOffset)
	binary.LittleEndian.PutUint64(buf[64+32:64+40], uint64(totalNotes))
	binary.LittleEndian.PutUint64(buf[64+40:64+48], uint64(totalNotes))
	binary.LittleEndian.PutUint64(buf[64+48:64+56], 4)

	off := notesOffset
	for _, n := range notes {
		copy(buf[off:], n)
		off += len(n)
	}
	return buf
}

func TestTrimElfNotesForUEK(t *testing.T) {
	t.Parallel()

	const mib = 1024 * 1024

	t.Run("trims p_filesz before SEA blob and preserves p_memsz", func(t *testing.T) {
		elf := buildTestELF(buildNote("GNU", 20), buildNote("GNU", 16), buildNote("NODE_SEA_BLOB", 5*mib))
		origSize := binary.LittleEndian.Uint64(elf[64+32 : 64+40])

		trimmed, err := bridge.TrimElfNotesForUEK(elf)
		if err != nil {
			t.Fatalf("TrimElfNotesForUEK: %v", err)
		}
		if len(trimmed) != 1 || trimmed[0].TrimmedFileSize != 0x44 {
			t.Fatalf("unexpected trimmed = %+v, want TrimmedFileSize=0x44", trimmed)
		}
		gotFileSz := binary.LittleEndian.Uint64(elf[64+32 : 64+40])
		gotMemSz := binary.LittleEndian.Uint64(elf[64+40 : 64+48])
		if gotFileSz != 0x44 {
			t.Fatalf("p_filesz = 0x%x, want 0x44", gotFileSz)
		}
		if gotMemSz != origSize {
			t.Fatalf("p_memsz = 0x%x, want unchanged 0x%x", gotMemSz, origSize)
		}

		// Second pass is an idempotent no-op.
		again, err := bridge.TrimElfNotesForUEK(elf)
		if err != nil || len(again) != 0 {
			t.Fatalf("second pass = (%v, %v), want empty nil", again, err)
		}
	})

	t.Run("rejects non-ELF64 input", func(t *testing.T) {
		if _, err := bridge.TrimElfNotesForUEK(make([]byte, 64)); err == nil {
			t.Fatalf("expected error for invalid ELF64 header")
		}
	})

	t.Run("rejects note starting over 4 MiB", func(t *testing.T) {
		elf := buildTestELF(buildNote("NODE_SEA_BLOB", 5*mib))
		if _, err := bridge.TrimElfNotesForUEK(elf); err == nil {
			t.Fatalf("expected error when first note exceeds 4 MiB")
		}
	})
}

func TestPatchELFForUEK_AtomicReplaceAndSymlink(t *testing.T) {
	t.Parallel()

	const mib = 1024 * 1024
	tmp := t.TempDir()
	realPath := filepath.Join(tmp, "t3-bin")
	linkPath := filepath.Join(tmp, "t3")

	origBytes := buildTestELF(buildNote("GNU", 20), buildNote("GNU", 16), buildNote("NODE_SEA_BLOB", 5*mib))
	if err := os.WriteFile(realPath, origBytes, 0o755); err != nil {
		t.Fatalf("write test ELF: %v", err)
	}
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatalf("symlink test ELF: %v", err)
	}

	origStat, err := os.Stat(realPath)
	if err != nil {
		t.Fatalf("stat before patch: %v", err)
	}
	origSys, ok := origStat.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("expected *syscall.Stat_t, got %T", origStat.Sys())
	}

	// Hold an open descriptor to simulate a live mapped executable inode.
	heldFD, err := os.Open(realPath)
	if err != nil {
		t.Fatalf("open held fd: %v", err)
	}
	defer func() {
		if closeErr := heldFD.Close(); closeErr != nil {
			t.Errorf("close held fd: %v", closeErr)
		}
	}()

	trimmed, err := bridge.PatchELFForUEK(linkPath)
	if err != nil {
		t.Fatalf("PatchELFForUEK(linkPath): %v", err)
	}
	if len(trimmed) != 1 || trimmed[0].TrimmedFileSize != 0x44 {
		t.Fatalf("unexpected trimmed result: %+v", trimmed)
	}

	// Symlink itself must remain a symlink rather than being clobbered by rename.
	lstat, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("lstat symlink: %v", err)
	}
	if lstat.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected %s to remain a symlink, mode=%v", linkPath, lstat.Mode())
	}

	// Target file must have a fresh inode (atomic rename, never O_TRUNC in-place) and 0755 perms.
	afterStat, err := os.Stat(realPath)
	if err != nil {
		t.Fatalf("stat after patch: %v", err)
	}
	if afterStat.Mode().Perm() != 0o755 {
		t.Fatalf("permissions = %o, want 0755", afterStat.Mode().Perm())
	}
	afterSys, ok := afterStat.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("expected *syscall.Stat_t, got %T", afterStat.Sys())
	}
	if afterSys.Ino == origSys.Ino {
		t.Fatalf("inode unchanged (%d): PatchELFForUEK modified binary in-place instead of atomic rename", afterSys.Ino)
	}

	// Previously-opened descriptor must still observe untrimmed original bytes.
	heldData := make([]byte, 120)
	if _, err := heldFD.ReadAt(heldData, 0); err != nil {
		t.Fatalf("read held fd: %v", err)
	}
	if !bytes.Equal(heldData, origBytes[:120]) {
		t.Fatalf("held open inode was mutated in place")
	}

	// Second call must be an idempotent no-op that does not churn the inode.
	again, err := bridge.PatchELFForUEK(linkPath)
	if err != nil || len(again) != 0 {
		t.Fatalf("idempotent re-run = (%v, %v), want (nil, nil)", again, err)
	}
	secondStat, err := os.Stat(realPath)
	if err != nil {
		t.Fatalf("stat after second pass: %v", err)
	}
	secondSys := secondStat.Sys().(*syscall.Stat_t)
	if secondSys.Ino != afterSys.Ino {
		t.Fatalf("idempotent no-op churned inode: %d -> %d", afterSys.Ino, secondSys.Ino)
	}
}
