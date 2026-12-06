// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

// Package attach decrypts attachments stored by Session Desktop.
//
// Each file is a single libsodium crypto_secretstream_xchacha20poly1305
// stream: a 24 byte header followed by one chunk carrying the FINAL tag.
//
// Session encrypts a whole attachment as one chunk, so the usual secretstream
// API needs the complete file in memory. This package implements the pull
// side of that one chunk as a stream instead: the ciphertext goes through
// Poly1305 and ChaCha20 in small blocks, and memory use does not depend on
// the size of the file.
package attach

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/crypto/chacha20"
	"golang.org/x/crypto/poly1305" //nolint:staticcheck // the only exported incremental Poly1305
)

const (
	// KeySize is the size of the attachment key in bytes.
	KeySize = 32
	// HeaderSize is the size of the secretstream header.
	HeaderSize = 24
	// Overhead is what encryption adds to a plaintext: the header, one
	// encrypted tag byte and the MAC.
	Overhead = HeaderSize + 1 + macSize

	macSize   = 16
	blockSize = 64
	tagFinal  = 3
	bufSize   = 64 * 1024
)

// ErrNotEncrypted is returned when the data cannot be an encrypted attachment.
var ErrNotEncrypted = errors.New("not an encrypted attachment")

// ErrAuth is returned when the data does not match its MAC: the key is wrong
// or the file is damaged.
var ErrAuth = errors.New("attachment failed authentication")

// chunk holds the keys of the first, and only, chunk of a stream.
type chunk struct {
	stream *chacha20.Cipher // positioned on the tag block
	mac    *poly1305.MAC
}

// newChunk derives the state of the first chunk from the key and the header,
// as crypto_secretstream_xchacha20poly1305_init_push and init_pull do.
func newChunk(key, header []byte) (*chunk, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("attachment key must be %d bytes, got %d", KeySize, len(key))
	}
	subkey, err := chacha20.HChaCha20(key, header[:16])
	if err != nil {
		return nil, err
	}
	// The nonce is a 32 bit message counter, 1 for the first chunk, followed
	// by the last 8 bytes of the header.
	nonce := make([]byte, chacha20.NonceSize)
	binary.LittleEndian.PutUint32(nonce, 1)
	copy(nonce[4:], header[16:24])
	stream, err := chacha20.NewUnauthenticatedCipher(subkey, nonce)
	if err != nil {
		return nil, err
	}
	// Block 0 of the keystream gives the one-time Poly1305 key, block 1
	// encrypts the tag and the message starts at block 2.
	var block [blockSize]byte
	stream.XORKeyStream(block[:], block[:])
	var polyKey [32]byte
	copy(polyKey[:], block[:32])
	return &chunk{stream: stream, mac: poly1305.New(&polyKey)}, nil
}

// finish feeds the padding and the lengths to the MAC and returns it. The
// padding length is the one libsodium uses, which is not the usual one.
func (c *chunk) finish(mlen int64) []byte {
	var pad [16]byte
	c.mac.Write(pad[:(16-blockSize+mlen)&15])
	var lens [16]byte // additional data length (0), then tag block and message
	binary.LittleEndian.PutUint64(lens[8:], uint64(blockSize+mlen))
	c.mac.Write(lens[:])
	return c.mac.Sum(nil)
}

// DecryptStream decrypts an encrypted attachment of size bytes read from r
// and writes the plaintext to w, using a small fixed amount of memory.
//
// The MAC can only be checked once everything was read. If DecryptStream
// returns an error, what was written to w is not authenticated and must be
// discarded.
func DecryptStream(key []byte, r io.Reader, size int64, w io.Writer) error {
	if size < Overhead {
		return ErrNotEncrypted
	}
	var header [HeaderSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return err
	}
	c, err := newChunk(key, header[:])
	if err != nil {
		return err
	}

	// The tag block: one encrypted tag byte, completed with keystream.
	var block [blockSize]byte
	if _, err := io.ReadFull(r, block[:1]); err != nil {
		return err
	}
	encTag := block[0]
	c.stream.XORKeyStream(block[:], block[:])
	tag := block[0]
	block[0] = encTag
	c.mac.Write(block[:])

	mlen := size - Overhead
	buf := make([]byte, bufSize)
	for left := mlen; left > 0; {
		n := int64(len(buf))
		if left < n {
			n = left
		}
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return err
		}
		c.mac.Write(buf[:n])
		c.stream.XORKeyStream(buf[:n], buf[:n])
		if _, err := w.Write(buf[:n]); err != nil {
			return err
		}
		left -= n
	}

	var want [macSize]byte
	if _, err := io.ReadFull(r, want[:]); err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(c.finish(mlen), want[:]) != 1 {
		return ErrAuth
	}
	if tag != tagFinal {
		return errors.New("attachment stream is not terminated")
	}
	return nil
}

// Decrypt returns the plaintext of an encrypted attachment held in memory.
func Decrypt(key, data []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := DecryptStream(key, bytes.NewReader(data), int64(len(data)), &out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// DecryptFile decrypts the attachment at path into w. See DecryptStream for
// what an error means for w.
func DecryptFile(key []byte, path string, w io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return DecryptStream(key, f, info.Size(), w)
}

// Encrypt produces an attachment in the on-disk format. It exists for the
// test fixtures; the tool itself never writes attachments.
func Encrypt(key, plain []byte) ([]byte, error) {
	out := make([]byte, HeaderSize, len(plain)+Overhead)
	if _, err := rand.Read(out); err != nil {
		return nil, err
	}
	c, err := newChunk(key, out)
	if err != nil {
		return nil, err
	}
	var block [blockSize]byte
	block[0] = tagFinal
	c.stream.XORKeyStream(block[:], block[:])
	c.mac.Write(block[:])
	out = append(out, block[0])
	out = append(out, plain...)
	body := out[HeaderSize+1:]
	c.stream.XORKeyStream(body, body)
	c.mac.Write(body)
	return append(out, c.finish(int64(len(plain)))...), nil
}
