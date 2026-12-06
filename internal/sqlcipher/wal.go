// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package sqlcipher

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// SQLite write-ahead log layout, see https://www.sqlite.org/fileformat2.html
// section 4. SQLCipher stores encrypted pages in the frames, and the frame
// checksums cover the encrypted bytes.
const (
	walHeaderSize   = 32
	walFrameHdrSize = 24
	walMagicLE      = 0x377f0682
	walMagicBE      = 0x377f0683
	walVersion      = 3007000
)

// walChecksum is the cumulative checksum of the WAL format. len(data) is a
// multiple of 8.
func walChecksum(order binary.ByteOrder, s0, s1 uint32, data []byte) (uint32, uint32) {
	for i := 0; i+8 <= len(data); i += 8 {
		s0 += order.Uint32(data[i:]) + s1
		s1 += order.Uint32(data[i+4:]) + s0
	}
	return s0, s1
}

// readWAL scans a write-ahead log and returns, for every page touched by a
// committed transaction, the file offset of its newest content. dbPages is the
// size of the database in pages after the last commit, or 0 when the log holds
// no committed transaction. Frames after the last valid commit are ignored,
// exactly as SQLite ignores them.
func readWAL(r io.ReaderAt) (frames map[uint32]int64, dbPages uint32, applied int, err error) {
	frames = map[uint32]int64{}
	hdr := make([]byte, walHeaderSize)
	if n, rerr := r.ReadAt(hdr, 0); rerr != nil {
		if n == 0 || errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			return frames, 0, 0, nil // empty or truncated log: nothing to apply
		}
		return nil, 0, 0, rerr
	}
	var order binary.ByteOrder
	switch binary.BigEndian.Uint32(hdr[0:4]) {
	case walMagicLE:
		order = binary.LittleEndian
	case walMagicBE:
		order = binary.BigEndian
	default:
		return frames, 0, 0, nil // not a valid log, SQLite would ignore it too
	}
	if binary.BigEndian.Uint32(hdr[4:8]) != walVersion {
		return nil, 0, 0, errors.New("unsupported write-ahead log version")
	}
	if binary.BigEndian.Uint32(hdr[8:12]) != PageSize {
		return nil, 0, 0, errors.New("unexpected page size in write-ahead log")
	}
	s0, s1 := walChecksum(order, 0, 0, hdr[:24])
	if s0 != binary.BigEndian.Uint32(hdr[24:28]) || s1 != binary.BigEndian.Uint32(hdr[28:32]) {
		return frames, 0, 0, nil
	}
	salts := hdr[16:24]

	pending := map[uint32]int64{}
	pendingCount := 0
	frame := make([]byte, walFrameHdrSize+PageSize)
	for off := int64(walHeaderSize); ; off += int64(len(frame)) {
		if _, rerr := r.ReadAt(frame, off); rerr != nil {
			break
		}
		if !bytes.Equal(frame[8:16], salts) {
			break
		}
		s0, s1 = walChecksum(order, s0, s1, frame[:8])
		s0, s1 = walChecksum(order, s0, s1, frame[walFrameHdrSize:])
		if s0 != binary.BigEndian.Uint32(frame[16:20]) || s1 != binary.BigEndian.Uint32(frame[20:24]) {
			break
		}
		pgno := binary.BigEndian.Uint32(frame[0:4])
		if pgno == 0 {
			break
		}
		pending[pgno] = off + walFrameHdrSize
		pendingCount++
		if commit := binary.BigEndian.Uint32(frame[4:8]); commit != 0 {
			for p, o := range pending {
				frames[p] = o
			}
			clear(pending)
			applied += pendingCount
			pendingCount = 0
			dbPages = commit
		}
	}
	// Pages beyond the final size were truncated away by a later commit.
	for p := range frames {
		if p > dbPages {
			delete(frames, p)
		}
	}
	return frames, dbPages, applied, nil
}

// EncryptFileWithWAL writes an encrypted database made from the plain image
// basePath, and a write-ahead log that carries every page that differs in the
// plain image newPath, as one committed transaction. Decrypting the pair gives
// newPath back. If uncommitted is true, an extra frame without a commit mark
// and with garbage content is appended, which readers must ignore. It exists
// to build test fixtures.
func EncryptFileWithWAL(basePath, newPath, outDB, outWAL string, key Key, uncommitted bool) error {
	base, err := os.ReadFile(basePath)
	if err != nil {
		return err
	}
	next, err := os.ReadFile(newPath)
	if err != nil {
		return err
	}
	if err := checkPlainImage(next); err != nil {
		return err
	}
	if len(next) < len(base) {
		return errors.New("new image is smaller than the base image")
	}
	encBase, k, err := encryptImage(base, key, nil)
	if err != nil {
		return err
	}
	salt := encBase[:SaltSize]

	var changed []uint32
	for off := 0; off < len(next); off += PageSize {
		if off >= len(base) || !bytes.Equal(base[off:off+PageSize], next[off:off+PageSize]) {
			changed = append(changed, uint32(off/PageSize)+1)
		}
	}
	if len(changed) == 0 {
		return errors.New("images are identical, nothing to put in the log")
	}

	order := binary.ByteOrder(binary.BigEndian)
	hdr := make([]byte, walHeaderSize)
	binary.BigEndian.PutUint32(hdr[0:], walMagicBE)
	binary.BigEndian.PutUint32(hdr[4:], walVersion)
	binary.BigEndian.PutUint32(hdr[8:], PageSize)
	if _, err := rand.Read(hdr[16:24]); err != nil {
		return err
	}
	s0, s1 := walChecksum(order, 0, 0, hdr[:24])
	binary.BigEndian.PutUint32(hdr[24:], s0)
	binary.BigEndian.PutUint32(hdr[28:], s1)

	var wal bytes.Buffer
	wal.Write(hdr)
	total := uint32(len(next) / PageSize)
	for i, pgno := range changed {
		frame := make([]byte, walFrameHdrSize+PageSize)
		binary.BigEndian.PutUint32(frame[0:], pgno)
		if i == len(changed)-1 {
			binary.BigEndian.PutUint32(frame[4:], total)
		}
		copy(frame[8:16], hdr[16:24])
		off := int(pgno-1) * PageSize
		if err := k.encryptPage(frame[walFrameHdrSize:], next[off:off+PageSize], pgno, salt); err != nil {
			return err
		}
		s0, s1 = walChecksum(order, s0, s1, frame[:8])
		s0, s1 = walChecksum(order, s0, s1, frame[walFrameHdrSize:])
		binary.BigEndian.PutUint32(frame[16:], s0)
		binary.BigEndian.PutUint32(frame[20:], s1)
		wal.Write(frame)
	}
	if uncommitted {
		// A valid frame of an unfinished transaction: correct salts and
		// checksum, no commit mark, content that would corrupt page 1.
		frame := make([]byte, walFrameHdrSize+PageSize)
		binary.BigEndian.PutUint32(frame[0:], 1)
		copy(frame[8:16], hdr[16:24])
		for i := walFrameHdrSize; i < len(frame); i++ {
			frame[i] = 0xee
		}
		s0, s1 = walChecksum(order, s0, s1, frame[:8])
		s0, s1 = walChecksum(order, s0, s1, frame[walFrameHdrSize:])
		binary.BigEndian.PutUint32(frame[16:], s0)
		binary.BigEndian.PutUint32(frame[20:], s1)
		wal.Write(frame)
	}

	if err := os.WriteFile(outDB, encBase, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(outWAL, wal.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write log: %w", err)
	}
	return nil
}
