package legacycrypto

import "testing"

func TestEnc2RoundTrip(t *testing.T) {
	const sk = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	enc, err := Encrypt("UID=1_A1_2; CID=abc", sk)
	if err != nil {
		t.Fatal(err)
	}
	if !IsEncrypted(enc) {
		t.Fatalf("not prefixed: %s", enc)
	}
	got, err := Decrypt(enc, sk)
	if err != nil {
		t.Fatal(err)
	}
	if got != "UID=1_A1_2; CID=abc" {
		t.Fatalf("mismatch %q", got)
	}
	if _, err := Decrypt(enc, "wrong"); err != ErrAuthFailed {
		t.Fatalf("want auth failure, got %v", err)
	}
	if v, err := DecryptIfEncrypted("plain", sk); v != "plain" || err != nil {
		t.Fatalf("passthrough broken: %q %v", v, err)
	}
}
