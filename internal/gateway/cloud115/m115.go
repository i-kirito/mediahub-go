package cloud115

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
)

const m115KeySize = 16

type m115Key [m115KeySize]byte

type m115RSAParams struct {
	n      *big.Int
	e      *big.Int
	keyLen int
}

var (
	errInvalidM115Ciphertext = errors.New("cloud115: invalid m115 payload")

	defaultM115RSA = mustNewM115RSAParams(
		"8686980c0f5a24c4b9d43020cd2c22703ff3f450756529058b1cf88f09b86021"+
			"36477198a6e2683149659bd122c33592fdb5ad47944ad1ea4d36c6b172aad633"+
			"8c3bb6ac6227502d010993ac967d1aef00f0c8e038de2e4d3bc2ec368af2e9f1"+
			"0a6f1eda4f7262f136420c07c331b871bf139f74f3010e3c4fe57df3afb71683",
		"10001",
	)

	m115XORKeySeed = []byte{
		0xf0, 0xe5, 0x69, 0xae, 0xbf, 0xdc, 0xbf, 0x8a,
		0x1a, 0x45, 0xe8, 0xbe, 0x7d, 0xa6, 0x73, 0xb8,
		0xde, 0x8f, 0xe7, 0xc4, 0x45, 0xda, 0x86, 0xc4,
		0x9b, 0x64, 0x8b, 0x14, 0x6a, 0xb4, 0xf1, 0xaa,
		0x38, 0x01, 0x35, 0x9e, 0x26, 0x69, 0x2c, 0x86,
		0x00, 0x6b, 0x4f, 0xa5, 0x36, 0x34, 0x62, 0xa6,
		0x2a, 0x96, 0x68, 0x18, 0xf2, 0x4a, 0xfd, 0xbd,
		0x6b, 0x97, 0x8f, 0x4d, 0x8f, 0x89, 0x13, 0xb7,
		0x6c, 0x8e, 0x93, 0xed, 0x0e, 0x0d, 0x48, 0x3e,
		0xd7, 0x2f, 0x88, 0xd8, 0xfe, 0xfe, 0x7e, 0x86,
		0x50, 0x95, 0x4f, 0xd1, 0xeb, 0x83, 0x26, 0x34,
		0xdb, 0x66, 0x7b, 0x9c, 0x7e, 0x9d, 0x7a, 0x81,
		0x32, 0xea, 0xb6, 0x33, 0xde, 0x3a, 0xa9, 0x59,
		0x34, 0x66, 0x3b, 0xaa, 0xba, 0x81, 0x60, 0x48,
		0xb9, 0xd5, 0x81, 0x9c, 0xf8, 0x6c, 0x84, 0x77,
		0xff, 0x54, 0x78, 0x26, 0x5f, 0xbe, 0xe8, 0x1e,
		0x36, 0x9f, 0x34, 0x80, 0x5c, 0x45, 0x2c, 0x9b,
		0x76, 0xd5, 0x1b, 0x8f, 0xcc, 0xc3, 0xb8, 0xf5,
	}

	m115XORClientKey = []byte{
		0x78, 0x06, 0xad, 0x4c, 0x33, 0x86, 0x5d, 0x18,
		0x4c, 0x01, 0x3f, 0x46,
	}
)

func mustNewM115RSAParams(nHex, eHex string) m115RSAParams {
	n, ok1 := new(big.Int).SetString(nHex, 16)
	e, ok2 := new(big.Int).SetString(eHex, 16)
	if !ok1 || !ok2 || n.BitLen() < 256 {
		panic("cloud115: invalid m115 rsa params")
	}
	return m115RSAParams{
		n:      n,
		e:      e,
		keyLen: (n.BitLen() + 7) / 8,
	}
}

func generateM115Key() (m115Key, error) {
	var k m115Key
	if _, err := io.ReadFull(rand.Reader, k[:]); err != nil {
		return m115Key{}, err
	}
	return k, nil
}

func m115Encode(input []byte, key m115Key) string {
	return m115EncodeWithRSA(input, key, defaultM115RSA)
}

func m115EncodeWithRSA(input []byte, key m115Key, rsaParams m115RSAParams) string {
	buf := make([]byte, m115KeySize+len(input))
	copy(buf[:m115KeySize], key[:])
	copy(buf[m115KeySize:], input)

	m115XORTransform(buf[m115KeySize:], m115XORDeriveKey(key[:], 4))
	m115ReverseBytes(buf[m115KeySize:])
	m115XORTransform(buf[m115KeySize:], m115XORClientKey)

	return base64.StdEncoding.EncodeToString(m115RSAEncrypt(buf, rsaParams))
}

func m115Decode(input string, key m115Key) ([]byte, error) {
	return m115DecodeWithRSA(input, key, defaultM115RSA)
}

func m115DecodeWithRSA(input string, key m115Key, rsaParams m115RSAParams) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(input)
	if err != nil || len(raw) == 0 {
		return nil, errInvalidM115Ciphertext
	}
	plain := m115RSADecrypt(raw, rsaParams)
	if len(plain) < m115KeySize {
		return nil, errInvalidM115Ciphertext
	}
	out := make([]byte, len(plain)-m115KeySize)
	copy(out, plain[m115KeySize:])
	m115XORTransform(out, m115XORDeriveKey(plain[:m115KeySize], 12))
	m115ReverseBytes(out)
	m115XORTransform(out, m115XORDeriveKey(key[:], 4))
	return out, nil
}

func m115XORDeriveKey(seed []byte, size int) []byte {
	key := make([]byte, size)
	for i := 0; i < size; i++ {
		v := (uint16(seed[i]) + uint16(m115XORKeySeed[size*i])) & 0xff
		key[i] = byte(v) ^ m115XORKeySeed[size*(size-i-1)]
	}
	return key
}

func m115XORTransform(data, key []byte) {
	if len(data) == 0 || len(key) == 0 {
		return
	}
	dataSize, keySize := len(data), len(key)
	mod := dataSize % 4
	for i := 0; i < mod; i++ {
		data[i] ^= key[i%keySize]
	}
	for i := mod; i < dataSize; i++ {
		data[i] ^= key[(i-mod)%keySize]
	}
}

func m115ReverseBytes(data []byte) {
	for i, j := 0, len(data)-1; i < j; i, j = i+1, j-1 {
		data[i], data[j] = data[j], data[i]
	}
}

func m115RSAEncrypt(input []byte, p m115RSAParams) []byte {
	var buf bytes.Buffer
	maxChunk := p.keyLen - 11
	if maxChunk <= 0 {
		return nil
	}
	for rem := len(input); rem > 0; {
		chunk := maxChunk
		if chunk > rem {
			chunk = rem
		}
		m115RSAPadAndExp(input[:chunk], p.e, p.n, p.keyLen, &buf)
		input = input[chunk:]
		rem -= chunk
	}
	return buf.Bytes()
}

func m115RSAPadAndExp(chunk []byte, exp, mod *big.Int, keyLen int, w io.Writer) {
	padSize := keyLen - len(chunk) - 3
	if padSize < 8 {
		return
	}
	padBytes := make([]byte, padSize)
	_, _ = rand.Read(padBytes)

	block := make([]byte, keyLen)
	block[0], block[1] = 0x00, 0x02
	for i, b := range padBytes {
		block[2+i] = (b % 0xff) + 0x01
	}
	block[2+padSize] = 0x00
	copy(block[3+padSize:], chunk)

	msg := new(big.Int).SetBytes(block)
	enc := new(big.Int).Exp(msg, exp, mod).Bytes()
	if fill := keyLen - len(enc); fill > 0 {
		_, _ = w.Write(make([]byte, fill))
	}
	_, _ = w.Write(enc)
}

func m115RSADecrypt(input []byte, p m115RSAParams) []byte {
	var buf bytes.Buffer
	if p.keyLen <= 0 {
		return nil
	}
	for rem := len(input); rem > 0; {
		chunk := p.keyLen
		if chunk > rem {
			chunk = rem
		}
		m115RSAExpAndUnpad(input[:chunk], p.e, p.n, &buf)
		input = input[chunk:]
		rem -= chunk
	}
	return buf.Bytes()
}

func m115RSAExpAndUnpad(chunk []byte, exp, mod *big.Int, w io.Writer) {
	msg := new(big.Int).SetBytes(chunk)
	dec := new(big.Int).Exp(msg, exp, mod).Bytes()
	for i, b := range dec {
		if b == 0 && i != 0 {
			_, _ = w.Write(dec[i+1:])
			break
		}
	}
}
