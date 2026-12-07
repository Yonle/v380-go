package v380

import (
	"bytes"
	"crypto/aes"
	"testing"
)

func TestDecryptVideoFrameMatchesFourOfFiveBlockPattern(t *testing.T) {
	key := mediaKey(0x12345678)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	plain := make([]byte, 160)
	for i := range plain {
		plain[i] = byte(i*31 + 7)
	}
	ciphertext := append([]byte(nil), plain...)
	for off := 0; off+64 <= len(ciphertext); off += 80 {
		for i := 0; i < 4; i++ {
			pos := off + i*aes.BlockSize
			block.Encrypt(ciphertext[pos:pos+aes.BlockSize], plaintextBlock(plain[pos:pos+aes.BlockSize]))
		}
	}
	if err := decryptVideoFrame(ciphertext, key); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ciphertext, plain) {
		t.Fatal("video decrypt did not restore plaintext and skipped 16-byte blocks")
	}
}

func TestDecryptPre2KModeOneDecryptsAlignedPrefix(t *testing.T) {
	key := mediaKey(77)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	plain := make([]byte, 51)
	for i := range plain {
		plain[i] = byte(i + 9)
	}
	ciphertext := append([]byte(nil), plain...)
	for off := 0; off+aes.BlockSize <= len(ciphertext); off += aes.BlockSize {
		block.Encrypt(ciphertext[off:off+aes.BlockSize], plain[off:off+aes.BlockSize])
	}
	if err := decryptMediaPre2k(ciphertext, key, 1); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ciphertext[:48], plain[:48]) {
		t.Fatal("aligned bytes were not decrypted")
	}
	if ciphertext[48] != plain[48] {
		t.Fatal("unaligned tail was modified")
	}
}

func plaintextBlock(src []byte) []byte { return append([]byte(nil), src...) }
