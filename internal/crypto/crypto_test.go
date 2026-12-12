package crypto

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"
)

func master(t *testing.T) *MasterKey {
	t.Helper()
	m, err := ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, KeySize)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEnvelopeRoundTrip(t *testing.T) {
	m := master(t)
	tk := NewKey()
	wrapped, err := m.WrapTenantKey(tk, "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.UnwrapTenantKey(wrapped, "tenant-a")
	if err != nil || !bytes.Equal(got, tk) {
		t.Fatalf("unwrap: %v", err)
	}
	s, err := SealData(tk, []byte(`{"token":"s3cret"}`), []byte("tenant-a/cred-1"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(s.Ciphertext, []byte("s3cret")) {
		t.Fatal("plaintext visible")
	}
	pt, err := OpenData(tk, s, []byte("tenant-a/cred-1"))
	if err != nil || string(pt) != `{"token":"s3cret"}` {
		t.Fatalf("open: %q %v", pt, err)
	}
}

func TestBindingAndTampering(t *testing.T) {
	m := master(t)
	tk := NewKey()
	wrapped, _ := m.WrapTenantKey(tk, "tenant-a")
	if _, err := m.UnwrapTenantKey(wrapped, "tenant-b"); !errors.Is(err, ErrDecrypt) {
		t.Errorf("tenant key opened for another tenant: %v", err)
	}
	s, _ := SealData(tk, []byte("x"), []byte("tenant-a/cred-1"))
	if _, err := OpenData(tk, s, []byte("tenant-a/cred-2")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("credential opened under another id: %v", err)
	}
	if _, err := OpenData(NewKey(), s, []byte("tenant-a/cred-1")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("opened with wrong tenant key: %v", err)
	}
	s.Ciphertext[len(s.Ciphertext)-1] ^= 1
	if _, err := OpenData(tk, s, []byte("tenant-a/cred-1")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("tampered data opened: %v", err)
	}
	if _, err := Open(tk, []byte("short"), nil); !errors.Is(err, ErrDecrypt) {
		t.Errorf("short input: %v", err)
	}
}

func TestParseMasterKey(t *testing.T) {
	for _, bad := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := ParseMasterKey(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	a, b := master(t), master(t)
	if a.ID() != b.ID() || len(a.ID()) != 15 {
		t.Errorf("unstable or odd id %q", a.ID())
	}
	other, _ := ParseMasterKey(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{8}, KeySize)))
	if other == nil || other.ID() == a.ID() {
		t.Error("different keys share an id")
	}
}
