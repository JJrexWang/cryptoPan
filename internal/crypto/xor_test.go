package crypto

import (
	"bytes"
	"crypto/rand"
	"io"
	"testing"
)

func TestXORRoundTrip(t *testing.T) {
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	original := make([]byte, 1024*1024+37) // not a multiple of 16
	if _, err := rand.Read(original); err != nil {
		t.Fatal(err)
	}

	ct := make([]byte, len(original))
	XORStream(ct, original, key)

	pt := make([]byte, len(ct))
	XORStream(pt, ct, key)

	if !bytes.Equal(pt, original) {
		t.Fatal("round-trip failed")
	}
}

func TestXORStreamAlias(t *testing.T) {
	// Aliasing a single XOR pass produces the ciphertext (not the
	// original). Two passes with the same key restore it.
	key := []byte("0123456789abcdef")
	original := []byte("hello world this is a test")
	buf := append([]byte{}, original...)
	XORStream(buf, buf, key) // first pass: now buf == cipher
	if bytes.Equal(buf, original) {
		t.Fatal("expected buf to differ from original after one pass")
	}
	XORStream(buf, buf, key) // second pass: now buf == original again
	if !bytes.Equal(buf, original) {
		t.Fatal("alias two-pass round-trip failed")
	}
}

func TestXORKeyNot16(t *testing.T) {
	key := []byte("abc") // 3-byte key
	src := []byte("hello world")
	dst := make([]byte, len(src))
	XORStream(dst, src, key)
	pt := make([]byte, len(dst))
	XORStream(pt, dst, key)
	if !bytes.Equal(pt, src) {
		t.Fatalf("3-byte key round-trip failed: %q", pt)
	}
}

func TestHeaderRoundTrip(t *testing.T) {
	for _, sz := range []uint64{0, 1, 16, 4095, 1 << 30, 1<<63 - 1} {
		h := EncodeHeader(sz)
		if len(h) != HeaderSize {
			t.Fatalf("header size = %d", len(h))
		}
		r := bytes.NewReader(h)
		got, err := DecodeHeader(r)
		if err != nil {
			t.Fatal(err)
		}
		if got.OrigSize != sz {
			t.Fatalf("size mismatch: got %d want %d", got.OrigSize, sz)
		}
	}
}

func TestHeaderBadMagic(t *testing.T) {
	bad := make([]byte, HeaderSize)
	copy(bad, "XXXX")
	_, err := DecodeHeader(bytes.NewReader(bad))
	if err != ErrBadMagic {
		t.Fatalf("expected ErrBadMagic, got %v", err)
	}
}

func TestCopyXOR(t *testing.T) {
	key := []byte("supersecretkey!!")
	original := []byte("the quick brown fox jumps over the lazy dog 0123456789")
	ct := new(bytes.Buffer)
	if _, err := CopyXOR(ct, bytes.NewReader(original), key, 8); err != nil {
		t.Fatal(err)
	}
	pt := new(bytes.Buffer)
	if _, err := CopyXOR(pt, bytes.NewReader(ct.Bytes()), key, 8); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pt.Bytes(), original) {
		t.Fatal("CopyXOR round-trip failed")
	}
}

// Benchmarks — these are the throughput numbers we want to hit.
func BenchmarkXOR16K(b *testing.B)   { bench(b, 16*1024) }
func BenchmarkXOR1M(b *testing.B)    { bench(b, 1024*1024) }
func BenchmarkXOR16M(b *testing.B)   { bench(b, 16*1024*1024) }

func bench(b *testing.B, n int) {
	key := make([]byte, 16)
	rand.Read(key)
	buf := make([]byte, n)
	rand.Read(buf)
	out := make([]byte, n)
	b.SetBytes(int64(n))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		XORStream(out, buf, key)
	}
}

func BenchmarkCopyXOR1M(b *testing.B) {
	key := make([]byte, 16)
	rand.Read(key)
	buf := make([]byte, 1024*1024)
	rand.Read(buf)
	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < b.N; i++ {
			pw.Write(buf)
		}
		pw.Close()
	}()
	b.SetBytes(int64(len(buf)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		CopyXOR(io.Discard, pr, key, 64*1024)
	}
}
