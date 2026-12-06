// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

// Package sqlcipher reads SQLCipher 4 database files in pure Go.
//
// It does not execute SQL. It turns an encrypted database file, together with
// its write-ahead log, into a plain SQLite file that any SQLite driver can
// open. Only the SQLCipher 4 default settings are supported: 4096 byte pages,
// AES-256-CBC, a per-page HMAC-SHA512 and PBKDF2-HMAC-SHA512 with 256000
// iterations for passphrases.
package sqlcipher

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

const (
	// PageSize is the page size of a SQLCipher 4 database.
	PageSize = 4096
	// SaltSize is the size of the salt stored at the start of the file.
	SaltSize = 16
	// KeySize is the size of the AES-256 key.
	KeySize = 32

	ivSize      = aes.BlockSize
	macSize     = sha512.Size
	reserveSize = ivSize + macSize // 80 bytes at the end of every page

	kdfIter     = 256000
	fastKDFIter = 2
	hmacSaltXOR = 0x3a

	sqliteMagic = "SQLite format 3\x00"
)

// ErrWrongKey means that the first page failed authentication: the key or the
// password is wrong, or the file is not a SQLCipher 4 database with default
// settings.
var ErrWrongKey = errors.New("wrong key or not a SQLCipher 4 database")

// ErrNotEncrypted means that the file is a plain SQLite database.
var ErrNotEncrypted = errors.New("database is not encrypted")

// Key describes how the encryption key is obtained.
type Key struct {
	raw        []byte // 32 byte key, used as is
	salt       []byte // optional salt supplied with a raw key
	passphrase []byte // derived with PBKDF2 and the salt of the file
}

// RawKey uses 32 bytes directly as the encryption key.
func RawKey(key []byte) (Key, error) {
	if len(key) != KeySize {
		return Key{}, fmt.Errorf("raw key must be %d bytes, got %d", KeySize, len(key))
	}
	return Key{raw: bytes.Clone(key)}, nil
}

// RawHexKey is RawKey for a key written as 64 hexadecimal characters.
func RawHexKey(s string) (Key, error) {
	b, err := hex.DecodeString(s)
	if err != nil {
		return Key{}, errors.New("raw key is not valid hexadecimal")
	}
	return RawKey(b)
}

// Passphrase derives the key from a passphrase with the SQLCipher 4 KDF.
func Passphrase(p string) Key {
	return Key{passphrase: []byte(p)}
}

// BlobLiteral interprets the contents of a `PRAGMA key = "x'...'"` literal the
// way SQLCipher does: 64 hexadecimal characters are a raw key, 96 are a raw
// key followed by a salt, and anything else is an ordinary passphrase made of
// the literal text, quotes included.
func BlobLiteral(hexDigits string) Key {
	if b, err := hex.DecodeString(hexDigits); err == nil {
		switch len(b) {
		case KeySize:
			return Key{raw: b}
		case KeySize + SaltSize:
			return Key{raw: b[:KeySize], salt: b[KeySize:]}
		}
	}
	return Passphrase("x'" + hexDigits + "'")
}

type keys struct {
	enc  cipher.Block
	hmac []byte
}

func (k Key) derive(fileSalt []byte) (*keys, error) {
	salt := fileSalt
	if k.salt != nil {
		salt = k.salt
	}
	encKey := k.raw
	if encKey == nil {
		var err error
		encKey, err = pbkdf2.Key(sha512.New, string(k.passphrase), salt, kdfIter, KeySize)
		if err != nil {
			return nil, err
		}
	}
	hmacSalt := make([]byte, len(salt))
	for i, b := range salt {
		hmacSalt[i] = b ^ hmacSaltXOR
	}
	hmacKey, err := pbkdf2.Key(sha512.New, string(encKey), hmacSalt, fastKDFIter, KeySize)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	return &keys{enc: block, hmac: hmacKey}, nil
}

// pageMAC authenticates the encrypted part of a page, its IV and its number.
func (k *keys) pageMAC(body []byte, pgno uint32) []byte {
	mac := hmac.New(sha512.New, k.hmac)
	mac.Write(body)
	var n [4]byte
	binary.LittleEndian.PutUint32(n[:], pgno)
	mac.Write(n[:])
	return mac.Sum(nil)
}

// decryptPage decrypts page pgno (1-based) from src into dst. Both are
// PageSize long.
func (k *keys) decryptPage(dst, src []byte, pgno uint32) error {
	start := 0
	if pgno == 1 {
		start = SaltSize
	}
	end := PageSize - reserveSize
	iv := src[end : end+ivSize]
	want := src[end+ivSize:]
	if !hmac.Equal(k.pageMAC(src[start:end+ivSize], pgno), want) {
		return fmt.Errorf("page %d failed authentication", pgno)
	}
	clear(dst)
	cipher.NewCBCDecrypter(k.enc, iv).CryptBlocks(dst[start:end], src[start:end])
	if pgno == 1 {
		copy(dst, sqliteMagic)
	}
	return nil
}

// encryptPage is the inverse of decryptPage. For page 1, salt replaces the
// SQLite magic string.
func (k *keys) encryptPage(dst, src []byte, pgno uint32, salt []byte) error {
	start := 0
	if pgno == 1 {
		start = SaltSize
		copy(dst, salt)
	}
	end := PageSize - reserveSize
	iv := dst[end : end+ivSize]
	if _, err := rand.Read(iv); err != nil {
		return err
	}
	cipher.NewCBCEncrypter(k.enc, iv).CryptBlocks(dst[start:end], src[start:end])
	copy(dst[end+ivSize:], k.pageMAC(dst[start:end+ivSize], pgno))
	return nil
}

// Stats describes what Decrypt read.
type Stats struct {
	Pages     uint32 // pages in the resulting database
	WALFrames int    // committed WAL frames that were applied
}

// Decrypt writes to out a plain SQLite copy of the SQLCipher database dbPath.
// If walPath is not empty and the file exists, the committed frames of that
// write-ahead log are applied on top, so the result is what a reader would
// have seen. Nothing is written anywhere but to out.
func Decrypt(dbPath, walPath, out string, key Key) (Stats, error) {
	var st Stats
	db, err := os.Open(dbPath)
	if err != nil {
		return st, err
	}
	defer db.Close()
	info, err := db.Stat()
	if err != nil {
		return st, err
	}

	var wal *os.File
	if walPath != "" {
		wal, err = os.Open(walPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return st, err
		}
		if wal != nil {
			defer wal.Close()
		}
	}

	frames := map[uint32]int64{}
	var walPages uint32
	if wal != nil {
		frames, walPages, st.WALFrames, err = readWAL(wal)
		if err != nil {
			return st, err
		}
	}

	if info.Size() == 0 && len(frames) == 0 {
		return st, errors.New("database file is empty")
	}
	if info.Size()%PageSize != 0 {
		return st, errors.New("database size is not a multiple of the page size")
	}
	pages := uint32(info.Size() / PageSize)
	if walPages != 0 {
		pages = walPages
	}

	// readPage returns the newest version of a page: the WAL one if any.
	readPage := func(buf []byte, pgno uint32) error {
		if off, ok := frames[pgno]; ok {
			_, err := wal.ReadAt(buf, off)
			return err
		}
		_, err := db.ReadAt(buf, int64(pgno-1)*PageSize)
		return err
	}

	enc := make([]byte, PageSize)
	if err := readPage(enc, 1); err != nil {
		return st, fmt.Errorf("read first page: %w", err)
	}
	if bytes.HasPrefix(enc, []byte(sqliteMagic)) {
		return st, ErrNotEncrypted
	}
	k, err := key.derive(enc[:SaltSize])
	if err != nil {
		return st, err
	}
	plain := make([]byte, PageSize)
	if err := k.decryptPage(plain, enc, 1); err != nil {
		return st, ErrWrongKey
	}
	if binary.BigEndian.Uint16(plain[16:18]) != PageSize || plain[20] != reserveSize {
		return st, errors.New("unsupported SQLCipher settings")
	}
	// The copy is self-contained: mark it as a rollback-journal database so
	// that opening it never looks for a write-ahead log.
	plain[18], plain[19] = 1, 1
	binary.BigEndian.PutUint32(plain[28:32], pages)

	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return st, err
	}
	w := &errWriter{w: f}
	w.write(plain)
	for pgno := uint32(2); pgno <= pages && w.err == nil; pgno++ {
		if err := readPage(enc, pgno); err != nil {
			w.err = fmt.Errorf("read page %d: %w", pgno, err)
			break
		}
		if err := k.decryptPage(plain, enc, pgno); err != nil {
			w.err = err
			break
		}
		w.write(plain)
	}
	if cerr := f.Close(); w.err == nil {
		w.err = cerr
	}
	if w.err != nil {
		os.Remove(out)
		return st, w.err
	}
	st.Pages = pages
	return st, nil
}

type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) write(p []byte) {
	if e.err == nil {
		_, e.err = e.w.Write(p)
	}
}

// EncryptFile turns the plain SQLite database at plainPath into a SQLCipher 4
// database at out. The plain database must use 4096 byte pages with 80
// reserved bytes per page. It exists to build test fixtures.
func EncryptFile(plainPath, out string, key Key) error {
	src, err := os.ReadFile(plainPath)
	if err != nil {
		return err
	}
	enc, _, err := encryptImage(src, key, nil)
	if err != nil {
		return err
	}
	return os.WriteFile(out, enc, 0o600)
}

func checkPlainImage(img []byte) error {
	if len(img) == 0 || len(img)%PageSize != 0 || !bytes.HasPrefix(img, []byte(sqliteMagic)) {
		return errors.New("not a plain SQLite database with 4096 byte pages")
	}
	if binary.BigEndian.Uint16(img[16:18]) != PageSize || img[20] != reserveSize {
		return fmt.Errorf("plain database must have %d reserved bytes per page", reserveSize)
	}
	return nil
}

// encryptImage encrypts a whole plain database image. A nil salt means a
// random one.
func encryptImage(img []byte, key Key, salt []byte) ([]byte, *keys, error) {
	if err := checkPlainImage(img); err != nil {
		return nil, nil, err
	}
	if salt == nil {
		salt = make([]byte, SaltSize)
		if _, err := rand.Read(salt); err != nil {
			return nil, nil, err
		}
	}
	k, err := key.derive(salt)
	if err != nil {
		return nil, nil, err
	}
	out := make([]byte, len(img))
	for off := 0; off < len(img); off += PageSize {
		pgno := uint32(off/PageSize) + 1
		if err := k.encryptPage(out[off:off+PageSize], img[off:off+PageSize], pgno, salt); err != nil {
			return nil, nil, err
		}
	}
	return out, k, nil
}
