package wecom

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
)

func TestDecodeCallbackAESKey(t *testing.T) {
	key := bytes.Repeat([]byte{0x14}, 32)
	canonical := base64.RawStdEncoding.EncodeToString(key)
	wecomKey := canonical[:42] + "R" // Q and R differ only in unused bits.
	if got, err := decodeCallbackAESKey(wecomKey); err != nil || !bytes.Equal(got, key) {
		t.Fatalf("expected the original 32-byte key, got %d bytes and %v", len(got), err)
	}
	for _, tc := range []struct{ name, key string }{
		{"invalid length", wecomKey[:42]},
		{"padding character", wecomKey + "="},
		{"invalid character", wecomKey[:42] + "-"},
		{"newline", wecomKey[:21] + "\n" + wecomKey[22:]},
		{"whitespace", wecomKey[:21] + " " + wecomKey[22:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeCallbackAESKey(tc.key); !errors.Is(err, ErrInvalidCallback) {
				t.Fatalf("expected invalid callback key, got %v", err)
			}
		})
	}
}

func TestCallbackCodec(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	encodedKey := base64.RawStdEncoding.EncodeToString(key)
	token, corp, timestamp, nonce := "unit-test-token", "unit-test-receiver", "12345678", "test-nonce"
	codec, err := NewCallbackCodec(token, encodedKey, corp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewCallbackCodec(token, encodedKey+"=", corp); !errors.Is(err, ErrInvalidCallback) {
		t.Fatalf("invalid EncodingAESKey: %v", err)
	}

	encrypt := func(message, receiver string, badPadding bool) string {
		payload := append(bytes.Repeat([]byte{1}, 16), binary.BigEndian.AppendUint32(nil, uint32(len(message)))...)
		payload = append(payload, (message + receiver)...)
		pad := callbackPaddingSize - len(payload)%callbackPaddingSize
		payload = append(payload, bytes.Repeat([]byte{byte(pad)}, pad)...)
		if badPadding {
			payload[len(payload)-1] = 0
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			t.Fatal(err)
		}
		cipher.NewCBCEncrypter(block, key[:aes.BlockSize]).CryptBlocks(payload, payload)
		return base64.StdEncoding.EncodeToString(payload)
	}
	sign := func(encrypted string) string {
		fields := []string{token, timestamp, nonce, encrypted}
		sort.Strings(fields)
		digest := sha1.Sum([]byte(strings.Join(fields, "")))
		return hex.EncodeToString(digest[:])
	}
	echo := encrypt("challenge", corp, false)
	if plain, err := codec.Open(sign(echo), timestamp, nonce, echo); err != nil || string(plain) != "challenge" {
		t.Fatalf("echo: %q, %v", plain, err)
	}
	for _, tc := range []struct {
		name, encrypted, signature string
	}{
		{"modified signature", echo, strings.Repeat("f", 40)},
		{"wrong recipient", encrypt("challenge", "wrong-recipient", false), ""},
		{"bad padding", encrypt("challenge", corp, true), ""},
		{"short ciphertext", base64.StdEncoding.EncodeToString([]byte("short")), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sig := tc.signature
			if sig == "" {
				sig = sign(tc.encrypted)
			}
			if _, err := codec.Open(sig, timestamp, nonce, tc.encrypted); !errors.Is(err, ErrInvalidCallback) {
				t.Fatalf("expected rejection: %v", err)
			}
		})
	}

	xml := `<xml><MsgType><![CDATA[text]]></MsgType><FromUserName>test-user</FromUserName><Content><![CDATA[链接与密码]]></Content><AgentID>1</AgentID><MsgId>9223372036854775809</MsgId></xml>`
	encrypted := encrypt(xml, corp, false)
	body := []byte(fmt.Sprintf("<xml><Encrypt><![CDATA[%s]]></Encrypt></xml>", encrypted))
	msg, err := codec.OpenMessage(sign(encrypted), timestamp, nonce, body)
	if err != nil || msg.ID != "9223372036854775809" || msg.AgentID != "1" || msg.Type != "text" || msg.FromUser != "test-user" || msg.Content != "链接与密码" {
		t.Fatalf("XML callback: %+v, %v", msg, err)
	}
	encrypted = encrypt("<invalid />", corp, false)
	body = []byte("<xml><Encrypt>" + encrypted + "</Encrypt></xml>")
	if _, err := codec.OpenMessage(sign(encrypted), timestamp, nonce, body); !errors.Is(err, ErrInvalidCallback) {
		t.Fatalf("accepted unexpected inner document: %v", err)
	}
}
