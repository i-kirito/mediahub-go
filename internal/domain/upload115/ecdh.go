package upload115

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math/big"
)

const (
	p224CoordLen = 28
	ecdhCRCSalt  = "^j>WD3Kr?J2gLFjD4W2y@"
	// maxLZ4OutputSize caps decompressed 115 initupload JSON payloads against corrupted headers.
	maxLZ4OutputSize = 1 << 20 // 1 MiB
)

// 115 upload v4.0 ECDH P-224 server public key (uncompressed X || Y, 28 + 28 = 56 bytes).
var remote115PubKey = []byte{
	0x57, 0xA2, 0x92, 0x57, 0xCD, 0x23, 0x20, 0xE5,
	0xD6, 0xD1, 0x43, 0x32, 0x2F, 0xA4, 0xBB, 0x8A,
	0x3C, 0xF9, 0xD3, 0xCC, 0x62, 0x3E, 0xF5, 0xED,
	0xAC, 0x62, 0xB7, 0x67, 0x8A, 0x89, 0xC9, 0x1A,
	0x83, 0xBA, 0x80, 0x0D, 0x61, 0x29, 0xF5, 0x22,
	0xD0, 0x34, 0xC8, 0x95, 0xDD, 0x24, 0x65, 0x24,
	0x3A, 0xDD, 0xC2, 0x50, 0x95, 0x3B, 0xEE, 0xBA,
}

// ECDHCipher implements 115 v4.0 initupload ECDH P-224 key exchange,
// AES-128-CBC transport encryption, k_ec token encoding, and LZ4 block response decryption.
type ECDHCipher struct {
	key    []byte // 16 bytes: sharedSecret[:16]
	iv     []byte // 16 bytes: sharedSecret[len-16:]
	pubKey []byte // 30 bytes: [29, 0x02|0x03, X(28 bytes)]
}

// NewECDHCipher generates an ephemeral P-224 keypair and derives the shared AES-128-CBC key/IV.
func NewECDHCipher() (*ECDHCipher, error) {
	return newECDHCipherWithServerPub(remote115PubKey)
}

func newECDHCipherWithServerPub(serverPub []byte) (*ECDHCipher, error) {
	if len(serverPub) != 2*p224CoordLen {
		return nil, fmt.Errorf("ecdh: invalid server public key length %d", len(serverPub))
	}
	curve := elliptic.P224()
	remoteX := new(big.Int).SetBytes(serverPub[:p224CoordLen])
	remoteY := new(big.Int).SetBytes(serverPub[p224CoordLen:])
	if !curve.IsOnCurve(remoteX, remoteY) {
		return nil, errors.New("ecdh: server public key is not on P-224 curve")
	}

	priv, pubX, pubY, err := elliptic.GenerateKey(curve, rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("ecdh: generate P-224 keypair: %w", err)
	}

	// Build 30-byte compressed public key: [len=29, prefix=0x02|0x03, X(28 bytes)].
	pubKey := make([]byte, 2+p224CoordLen)
	pubKey[0] = p224CoordLen + 1
	if pubY.Bit(0) == 1 {
		pubKey[1] = 0x03
	} else {
		pubKey[1] = 0x02
	}
	pubX.FillBytes(pubKey[2:])

	// Compute shared secret X coordinate (always zero-padded to 28 bytes).
	sharedX, _ := curve.ScalarMult(remoteX, remoteY, priv)
	secret := make([]byte, p224CoordLen)
	sharedX.FillBytes(secret)

	return &ECDHCipher{
		key:    append([]byte(nil), secret[:aes.BlockSize]...),
		iv:     append([]byte(nil), secret[len(secret)-aes.BlockSize:]...),
		pubKey: pubKey,
	}, nil
}

// NewECDHCipherFromShared derives an ECDHCipher directly from a 28-byte shared secret and 30-byte pubkey.
// Intended for deterministic protocol tests.
func NewECDHCipherFromShared(secret, pubKey []byte) (*ECDHCipher, error) {
	if len(secret) < aes.BlockSize {
		return nil, errors.New("ecdh: shared secret too short")
	}
	if len(pubKey) != 2+p224CoordLen {
		return nil, errors.New("ecdh: invalid compressed pubkey length")
	}
	return &ECDHCipher{
		key:    append([]byte(nil), secret[:aes.BlockSize]...),
		iv:     append([]byte(nil), secret[len(secret)-aes.BlockSize:]...),
		pubKey: append([]byte(nil), pubKey...),
	}, nil
}

// Encrypt PKCS#7-pads plaintext and encrypts it with AES-128-CBC.
func (c *ECDHCipher) Encrypt(plaintext []byte) ([]byte, error) {
	if c == nil || len(c.key) != aes.BlockSize || len(c.iv) != aes.BlockSize {
		return nil, errors.New("ecdh: cipher not initialized")
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, c.iv).CryptBlocks(ciphertext, padded)
	return ciphertext, nil
}

// DecryptRaw decrypts AES-128-CBC ciphertext and removes PKCS#7 padding (used by mock servers in tests).
func (c *ECDHCipher) DecryptRaw(ciphertext []byte) ([]byte, error) {
	if c == nil || len(c.key) != aes.BlockSize || len(c.iv) != aes.BlockSize {
		return nil, errors.New("ecdh: cipher not initialized")
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("ecdh: invalid ciphertext length %d", len(ciphertext))
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, c.iv).CryptBlocks(plain, ciphertext)
	return pkcs7Unpad(plain, aes.BlockSize)
}

// Decrypt decrypts a 115 v4 initupload response (AES-128-CBC -> [uint16 LE length][lz4 block]).
func (c *ECDHCipher) Decrypt(ciphertext []byte) ([]byte, error) {
	if c == nil || len(c.key) != aes.BlockSize || len(c.iv) != aes.BlockSize {
		return nil, errors.New("ecdh: cipher not initialized")
	}
	aligned := len(ciphertext) - (len(ciphertext) % aes.BlockSize)
	if aligned < aes.BlockSize {
		return nil, errors.New("ecdh: ciphertext too short to contain length header")
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, err
	}
	lz4Block := make([]byte, aligned)
	cipher.NewCBCDecrypter(block, c.iv).CryptBlocks(lz4Block, ciphertext[:aligned])

	compLen := int(binary.LittleEndian.Uint16(lz4Block[:2]))
	if compLen == 0 {
		return nil, errors.New("ecdh: zero-length lz4 header: response is not an ECDH payload")
	}
	if 2+compLen > len(lz4Block) {
		return nil, fmt.Errorf("ecdh: invalid lz4 length header %d (ciphertext %d bytes)", compLen, aligned)
	}
	return lz4DecompressBlock(lz4Block[2:2+compLen], maxLZ4OutputSize)
}

// EncodeToken builds the 48-byte base64 k_ec query token carrying the client's P-224 pubkey and Unix timestamp.
func (c *ECDHCipher) EncodeToken(timestamp int64) (string, error) {
	if c == nil || len(c.pubKey) != 30 {
		return "", errors.New("ecdh: invalid public key")
	}
	var rnd [2]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	return c.encodeTokenWithRand(timestamp, rnd[0], rnd[1]), nil
}

func (c *ECDHCipher) encodeTokenWithRand(timestamp int64, r1, r2 byte) string {
	var ts [4]byte
	binary.LittleEndian.PutUint32(ts[:], uint32(timestamp))

	buf := make([]byte, 0, 48)
	for i := 0; i < 15; i++ {
		buf = append(buf, c.pubKey[i]^r1)
	}
	buf = append(buf, r1, 0x73^r1, r1, r1, r1)
	for i := 0; i < 4; i++ {
		buf = append(buf, ts[i]^r1)
	}
	for i := 15; i < 30; i++ {
		buf = append(buf, c.pubKey[i]^r2)
	}
	buf = append(buf, r2, 0x01^r2, r2, r2, r2)

	crcInput := make([]byte, 0, len(ecdhCRCSalt)+len(buf))
	crcInput = append(crcInput, ecdhCRCSalt...)
	crcInput = append(crcInput, buf...)
	var crcBuf [4]byte
	binary.LittleEndian.PutUint32(crcBuf[:], crc32.ChecksumIEEE(crcInput))
	buf = append(buf, crcBuf[:]...)

	return base64.StdEncoding.EncodeToString(buf)
}

// DecodeToken verifies the CRC32 and extracts (timestamp, pubKey) from a k_ec token.
func DecodeToken(token string) (int64, []byte, error) {
	raw, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		return 0, nil, fmt.Errorf("ecdh: decode k_ec base64: %w", err)
	}
	if len(raw) != 48 {
		return 0, nil, fmt.Errorf("ecdh: invalid k_ec length %d", len(raw))
	}
	crcInput := make([]byte, 0, len(ecdhCRCSalt)+44)
	crcInput = append(crcInput, ecdhCRCSalt...)
	crcInput = append(crcInput, raw[:44]...)
	wantCRC := crc32.ChecksumIEEE(crcInput)
	gotCRC := binary.LittleEndian.Uint32(raw[44:48])
	if wantCRC != gotCRC {
		return 0, nil, errors.New("ecdh: k_ec crc32 mismatch")
	}
	r1 := raw[15]
	r2 := raw[39]
	if raw[16]^r1 != 0x73 || raw[40]^r2 != 0x01 {
		return 0, nil, errors.New("ecdh: k_ec magic marker mismatch")
	}
	var ts [4]byte
	for i := 0; i < 4; i++ {
		ts[i] = raw[20+i] ^ r1
	}
	pub := make([]byte, 30)
	for i := 0; i < 15; i++ {
		pub[i] = raw[i] ^ r1
	}
	for i := 0; i < 15; i++ {
		pub[15+i] = raw[24+i] ^ r2
	}
	return int64(binary.LittleEndian.Uint32(ts[:])), pub, nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padLen := blockSize - (len(data) % blockSize)
	out := make([]byte, len(data)+padLen)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(padLen)
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("ecdh: invalid padded plaintext length")
	}
	padLen := int(data[len(data)-1])
	if padLen == 0 || padLen > blockSize || padLen > len(data) {
		return nil, errors.New("ecdh: invalid pkcs7 padding")
	}
	for i := len(data) - padLen; i < len(data); i++ {
		if int(data[i]) != padLen {
			return nil, errors.New("ecdh: corrupt pkcs7 padding")
		}
	}
	return data[:len(data)-padLen], nil
}

// lz4DecompressBlock decodes a raw LZ4 block stream (no frame header) in pure Go.
func lz4DecompressBlock(src []byte, maxOut int) ([]byte, error) {
	if len(src) == 0 {
		return nil, errors.New("lz4: empty input")
	}
	if maxOut <= 0 {
		maxOut = maxLZ4OutputSize
	}
	dst := make([]byte, 0, minInt(len(src)*4, maxOut))
	ip := 0
	srcLen := len(src)

	for ip < srcLen {
		token := int(src[ip])
		ip++

		// Literal length
		litLen := token >> 4
		if litLen == 15 {
			for {
				if ip >= srcLen {
					return nil, errors.New("lz4: truncated literal length")
				}
				b := int(src[ip])
				ip++
				litLen += b
				if litLen > maxOut {
					return nil, errors.New("lz4: literal length exceeds limit")
				}
				if b != 255 {
					break
				}
			}
		}
		if ip+litLen > srcLen {
			return nil, errors.New("lz4: literal extends past end of input")
		}
		if len(dst)+litLen > maxOut {
			return nil, errors.New("lz4: decompressed output exceeds limit")
		}
		dst = append(dst, src[ip:ip+litLen]...)
		ip += litLen

		// End of block: last sequence has no match part.
		if ip >= srcLen {
			break
		}

		// Match offset (2-byte little-endian)
		if ip+2 > srcLen {
			return nil, errors.New("lz4: truncated match offset")
		}
		offset := int(src[ip]) | (int(src[ip+1]) << 8)
		ip += 2
		if offset == 0 || offset > len(dst) {
			return nil, fmt.Errorf("lz4: invalid match offset %d (output len %d)", offset, len(dst))
		}

		// Match length
		matchLen := (token & 0x0F) + 4
		if (token & 0x0F) == 15 {
			for {
				if ip >= srcLen {
					return nil, errors.New("lz4: truncated match length")
				}
				b := int(src[ip])
				ip++
				matchLen += b
				if matchLen > maxOut {
					return nil, errors.New("lz4: match length exceeds limit")
				}
				if b != 255 {
					break
				}
			}
		}
		if len(dst)+matchLen > maxOut {
			return nil, errors.New("lz4: match extends output past limit")
		}
		// Copy byte-by-byte to support overlapping matches (offset < matchLen).
		start := len(dst) - offset
		for i := 0; i < matchLen; i++ {
			dst = append(dst, dst[start+i])
		}
	}

	return dst, nil
}

// lz4EncodeLiteralsOnly produces a valid raw LZ4 block containing only literals
// (used by tests to construct server responses without external lz4 libraries).
func lz4EncodeLiteralsOnly(plain []byte) []byte {
	var out bytes.Buffer
	n := len(plain)
	if n < 15 {
		out.WriteByte(byte(n << 4))
	} else {
		out.WriteByte(0xF0)
		rem := n - 15
		for rem >= 255 {
			out.WriteByte(255)
			rem -= 255
		}
		out.WriteByte(byte(rem))
	}
	out.Write(plain)
	return out.Bytes()
}

// EncryptResponseForTest encodes a plaintext response the way 115's initupload endpoint does:
// [2-byte LE lz4 length][lz4 block] -> PKCS7 -> AES-128-CBC.
func (c *ECDHCipher) EncryptResponseForTest(plain []byte) ([]byte, error) {
	comp := lz4EncodeLiteralsOnly(plain)
	if len(comp) > 0xFFFF {
		return nil, errors.New("test response too large for 16-bit lz4 length header")
	}
	payload := make([]byte, 2+len(comp))
	binary.LittleEndian.PutUint16(payload[:2], uint16(len(comp)))
	copy(payload[2:], comp)
	return c.Encrypt(payload)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
