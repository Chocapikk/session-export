// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package attach

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"runtime"
	"testing"
)

// Vector produced with libsodium 1.0.22 (C API): init_push with the key below,
// then a single push of the plaintext with TAG_FINAL and no additional data.
const (
	vecKey    = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	vecHeader = "ceae22ceabb6371dc9456cc20bd5c80c9dffbebaefd61152"
	vecCipher = "2b3225cc308dc7e9433fb77816d4df78347fa80878bd01ed90a0839ea18e2cec12fc3bd987e84d0b73ca438befa4727242be5db7102c28c9abeb37924e4f64dab32a59237b7ab37b2c"
	vecPlain  = "73657373696f6e2d6578706f72742073656372657473747265616d207465737420766563746f723a20f09f938e2030313233343536373839"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDecryptLibsodiumVector(t *testing.T) {
	key := unhex(t, vecKey)
	data := append(unhex(t, vecHeader), unhex(t, vecCipher)...)
	got, err := Decrypt(key, data)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if !bytes.Equal(got, unhex(t, vecPlain)) {
		t.Fatalf("plaintext mismatch: %x", got)
	}
}

func TestDecryptRejectsTampering(t *testing.T) {
	key := unhex(t, vecKey)
	data := append(unhex(t, vecHeader), unhex(t, vecCipher)...)

	flipped := bytes.Clone(data)
	flipped[len(flipped)-1] ^= 1
	if _, err := Decrypt(key, flipped); err == nil {
		t.Error("tampered ciphertext was accepted")
	}

	wrongKey := bytes.Clone(key)
	wrongKey[0] ^= 1
	if _, err := Decrypt(wrongKey, data); err == nil {
		t.Error("wrong key was accepted")
	}

	if _, err := Decrypt(key, flipped); !errors.Is(err, ErrAuth) {
		t.Errorf("tampered ciphertext: got %v, want ErrAuth", err)
	}
	if _, err := Decrypt(key, data[:len(data)-1]); err == nil {
		t.Error("truncated ciphertext was accepted")
	}

	if _, err := Decrypt(key, data[:10]); err != ErrNotEncrypted {
		t.Errorf("short input: got %v, want ErrNotEncrypted", err)
	}
}

func TestRoundTrip(t *testing.T) {
	key := unhex(t, vecKey)
	for _, size := range []int{0, 1, 63, 64, 65, 4096, 100_000} {
		plain := bytes.Repeat([]byte{0xa5}, size)
		enc, err := Encrypt(key, plain)
		if err != nil {
			t.Fatal(err)
		}
		if len(enc) != size+Overhead {
			t.Errorf("size %d: encrypted length %d, want %d", size, len(enc), size+Overhead)
		}
		got, err := Decrypt(key, enc)
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if !bytes.Equal(got, plain) {
			t.Errorf("size %d: round trip mismatch", size)
		}
	}
}

// Vectors produced with libsodium 1.0.22 for the key 80 81 ... 9f and the
// plaintext byte i = i*7+3. The sizes around 16 and 64 pin down the padding
// rule of the MAC. Each entry is the header followed by the ciphertext.
var sizeVectors = []struct {
	size int
	data string
}{
	{0, "dd3369ae8ce80a40b072d9081508789d1be65157a3c45049db2e2914597c4028f7f1ab0cca8de4c6bb"},
	{1, "f7c5abdda1f2f59be21397955c977f47c8c109996a77b2acfd73e3757774587da80c09c67a24e42ac187"},
	{15, "cc3e80d7b5e898d9485681be8ee3d9492b6e6625cb3b6797f7f690a9208ec9654e5d2bb9ed98e4e2664f94cbd9ac3f2f259035ad1f16933b"},
	{16, "f3c36b37a4976fe0a0ae4c6637152766f8320008fbbef9da4ab1119fb07c63cf55da926a7cc4dda706207bfe27462238164b3b949abe4f48ae"},
	{17, "3a8f0c16fcf6d7d65d56d1350ab329fa77cf389ddf62a954b8dd5091c54e01eb03eb5b0b8d88e9fb98325c1929cd475b67bc6e5abceacdba9963"},
	{63, "29d482e20e930a9b913487ccd8bb85601d2087db02a6414e18bae2dfac2c5042a7c5071e8cfbfcf32bf2f3b590cb448bbda1e8a7e8cace7c4981bf836f0ba289495491a3ff1c5cabc0b6194ee0ef02cd9d75cb9017547632eb3fa0ab14848859dccf3a27085790e8"},
	{64, "94ea549b1654354d3edeebb0fff31eb3310317c1f56ddd9d866866afe92debe3a81a1b5036cd7ab7af81d4ad7884b0f6ed121c4acac028ee9e8daad4ba844f48f110a05f96d153ea9194dd021ff42ff041fe2efc15035c09ae7ac522fd0f9420dc5820f20d04c6b524"},
	{65, "3125214f2d05f6a678c1dca64e1c211434744afd89b02a38fc30855cefb50a221ccdfe00e18cba9788cac94de13818708eda91ca292bb5835919be51cea6070d1fcce5fb65cf8f108e3348730268dec006e698759164e8766aca5cf56e3cd61c06b494b7179382cdf490"},
	{100, "b0117ddbca8aa6b61e86759e3536b1a4cbbf514a86f5438eb0db7dcacbd6a5054774a283a8a2b47afb1bee44fb02e73b1aefcd3c46795625bf99f13febdc7b37f11134727516e02bc4e88596c75d0c444fe5023b2b2c5c953fe93eaee9bffd82c002309a92e81b01860cd569522bf8b96c0f48fe4f2770c3d36a5c6162d8c2f70e69204105fd98249eea01e1ed"},
}

func TestDecryptLibsodiumSizes(t *testing.T) {
	key := make([]byte, KeySize)
	for i := range key {
		key[i] = byte(0x80 + i)
	}
	for _, v := range sizeVectors {
		want := make([]byte, v.size)
		for i := range want {
			want[i] = byte(i*7 + 3)
		}
		got, err := Decrypt(key, unhex(t, v.data))
		if err != nil {
			t.Errorf("size %d: %v", v.size, err)
		} else if !bytes.Equal(got, want) {
			t.Errorf("size %d: plaintext mismatch", v.size)
		}
	}
}

// Decrypting a large attachment must not need memory in proportion to it.
func TestDecryptStreamUsesConstantMemory(t *testing.T) {
	const size = 48 << 20
	key := unhex(t, vecKey)
	enc, err := Encrypt(key, make([]byte, size))
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if err := DecryptStream(key, bytes.NewReader(enc), int64(len(enc)), io.Discard); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > 1<<20 {
		t.Errorf("decrypting %d MiB allocated %d KiB, want less than 1 MiB", size>>20, used>>10)
	}
}
