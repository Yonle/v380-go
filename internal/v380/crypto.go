package v380

import (
	"crypto/aes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math/big"
)

const passwordSecret = "macrovideo+*#!^@"
const passwordAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// makePassword deliberately preserves the V380 app's two-stage AES-ECB password
// exchange: encrypt the 48-byte padded password with the fixed secret, then with
// a fresh 16-character random key. The wire result is randomKey || ciphertext.
func makePassword(password string) ([]byte, error) {
	fixed := []byte(passwordSecret)
	fixedBlock, err := aes.NewCipher(fixed)
	if err != nil {
		return nil, fmt.Errorf("password fixed AES key: %w", err)
	}

	randomKey := make([]byte, 16)
	limit := big.NewInt(int64(len(passwordAlphabet)))
	for i := range randomKey {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return nil, fmt.Errorf("generate password random key: %w", err)
		}
		randomKey[i] = passwordAlphabet[n.Int64()]
	}

	padded := make([]byte, 48)
	copy(padded, asciiBytes(password))
	cryptECB(fixedBlock, padded, true)

	randomBlock, err := aes.NewCipher(randomKey)
	if err != nil {
		return nil, fmt.Errorf("password random AES key: %w", err)
	}
	cryptECB(randomBlock, padded, true)

	out := make([]byte, 64)
	copy(out[:16], randomKey)
	copy(out[16:], padded)
	return out, nil
}

func cryptECB(block cipherBlock, data []byte, encrypt bool) {
	for off := 0; off+aes.BlockSize <= len(data); off += aes.BlockSize {
		if encrypt {
			block.Encrypt(data[off:off+aes.BlockSize], data[off:off+aes.BlockSize])
		} else {
			block.Decrypt(data[off:off+aes.BlockSize], data[off:off+aes.BlockSize])
		}
	}
}

type cipherBlock interface {
	Encrypt(dst, src []byte)
	Decrypt(dst, src []byte)
}

func asciiBytes(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r <= 0x7f {
			out = append(out, byte(r))
		} else {
			out = append(out, '?')
		}
	}
	return out
}

func mediaKey(ticket uint32) []byte {
	key := make([]byte, 16)
	binary.LittleEndian.PutUint32(key[0:4], ticket)
	binary.LittleEndian.PutUint64(key[4:12], 0x618123462c14795c)
	binary.LittleEndian.PutUint32(key[12:16], 0x82800df0)
	return key
}

// decryptVideoFrame mirrors the existing C# transform exactly: decrypt four
// 16-byte blocks, skip the next 16 bytes, and repeat in 80-byte groups.
func decryptVideoFrame(data, key []byte) error {
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	for off := 0; off+64 <= len(data); off += 80 {
		for i := 0; i < 4; i++ {
			pos := off + i*aes.BlockSize
			block.Decrypt(data[pos:pos+aes.BlockSize], data[pos:pos+aes.BlockSize])
		}
	}
	return nil
}

func decryptAudioFrame(data, key []byte) error {
	return decryptAligned(data, key, len(data))
}

// The current caller uses mode=1, which decrypts the complete 16-byte-aligned
// portion. Kept as a separate function to match the V380 protocol path.
func decryptMediaPre2k(data, key []byte, mode int) error {
	decryptLen := (len(data) / aes.BlockSize) * aes.BlockSize
	if mode == 0 && len(data) > 2048 {
		decryptLen = 2048
	}
	return decryptAligned(data, key, decryptLen)
}

func decryptAligned(data, key []byte, n int) error {
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	if n > len(data) {
		n = len(data)
	}
	n = n / aes.BlockSize * aes.BlockSize
	for off := 0; off < n; off += aes.BlockSize {
		block.Decrypt(data[off:off+aes.BlockSize], data[off:off+aes.BlockSize])
	}
	return nil
}
