package wecom

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"regexp"
	"sort"
	"strings"
)

const CallbackPath = "/api/v1/wecom/callback"

const callbackPaddingSize = 32

var ErrInvalidCallback = errors.New("wecom: invalid callback")

var callbackUserID = regexp.MustCompile(`^[a-zA-Z0-9_.@-]{1,128}$`)
var callbackAESKey = regexp.MustCompile(`^[A-Za-z0-9+/]{43}$`)

// ValidCallbackUserID checks that the ID can target one callback user.
func ValidCallbackUserID(user string) bool {
	return callbackUserID.MatchString(user) && !strings.EqualFold(user, "@all")
}

// CallbackCodec authenticates and decrypts the WeCom callback wire format.
type CallbackCodec struct {
	token  string
	key    []byte
	corpID string
}

func NewCallbackCodec(token, encodingAESKey, corpID string) (*CallbackCodec, error) {
	if token == "" || corpID == "" {
		return nil, ErrInvalidCallback
	}
	key, err := decodeCallbackAESKey(encodingAESKey)
	if err != nil {
		return nil, err
	}
	return &CallbackCodec{token: token, key: key, corpID: corpID}, nil
}

// ValidCallbackAESKey reports whether the EncodingAESKey is usable by the codec.
func ValidCallbackAESKey(encodingAESKey string) bool {
	_, err := decodeCallbackAESKey(encodingAESKey)
	return err == nil
}

func decodeCallbackAESKey(encodingAESKey string) ([]byte, error) {
	if len(encodingAESKey) != 43 || !callbackAESKey.MatchString(encodingAESKey) {
		return nil, ErrInvalidCallback
	}
	// WeCom's generated keys can contain nonzero unused bits in the last character.
	key, err := base64.StdEncoding.DecodeString(encodingAESKey + "=")
	if err != nil || len(key) != 32 {
		return nil, ErrInvalidCallback
	}
	return key, nil
}

func (c *CallbackCodec) Open(signature, timestamp, nonce, encrypted string) ([]byte, error) {
	if timestamp == "" || nonce == "" || encrypted == "" {
		return nil, ErrInvalidCallback
	}
	parts := []string{c.token, timestamp, nonce, encrypted}
	sort.Strings(parts)
	digest := sha1.Sum([]byte(strings.Join(parts, ""))) // Required by the WeCom callback protocol.
	sig, err := hex.DecodeString(signature)
	if err != nil || subtle.ConstantTimeCompare(sig, digest[:]) != 1 {
		return nil, ErrInvalidCallback
	}

	body, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil || len(body) == 0 || len(body)%callbackPaddingSize != 0 {
		return nil, ErrInvalidCallback
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, ErrInvalidCallback
	}
	cipher.NewCBCDecrypter(block, c.key[:aes.BlockSize]).CryptBlocks(body, body)
	padding := int(body[len(body)-1])
	if padding < 1 || padding > callbackPaddingSize {
		return nil, ErrInvalidCallback
	}
	for _, b := range body[len(body)-padding:] {
		if int(b) != padding {
			return nil, ErrInvalidCallback
		}
	}
	body = body[:len(body)-padding]
	const headerSize = 20 // 16 random bytes followed by a big-endian message length.
	if len(body) < headerSize {
		return nil, ErrInvalidCallback
	}
	length := binary.BigEndian.Uint32(body[16:headerSize])
	if uint64(length) > uint64(len(body)-headerSize) {
		return nil, ErrInvalidCallback
	}
	end := headerSize + int(length)
	if subtle.ConstantTimeCompare(body[end:], []byte(c.corpID)) != 1 {
		return nil, ErrInvalidCallback
	}
	return body[headerSize:end], nil
}

type CallbackMessage struct {
	XMLName  xml.Name `xml:"xml"`
	FromUser string   `xml:"FromUserName"`
	AgentID  string   `xml:"AgentID"`
	Type     string   `xml:"MsgType"`
	Content  string   `xml:"Content"`
	ID       string   `xml:"MsgId"`
}

func (c *CallbackCodec) OpenMessage(signature, timestamp, nonce string, body []byte) (CallbackMessage, error) {
	var envelope struct {
		XMLName xml.Name `xml:"xml"`
		Encrypt string   `xml:"Encrypt"`
	}
	if err := xml.Unmarshal(body, &envelope); err != nil {
		return CallbackMessage{}, ErrInvalidCallback
	}
	plain, err := c.Open(signature, timestamp, nonce, envelope.Encrypt)
	if err != nil {
		return CallbackMessage{}, err
	}
	var msg CallbackMessage
	if err := xml.Unmarshal(plain, &msg); err != nil || msg.Type == "" {
		return CallbackMessage{}, ErrInvalidCallback
	}
	return msg, nil
}
