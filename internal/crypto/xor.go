// Package crypto implements CryptoPan's obfuscation layer.
//
// Threat model (D-tier, intentional):
//   - Defeat: cloud storage provider reading file content, file-type detection,
//     server-side compression, server-side dedup.
//   - Not defended: nation-state cryptanalysis, motivated attacker with the
//     algorithm in hand. The algorithm is publicly known by design.
//
// Algorithm:
//   - cipher[i] = plain[i] XOR key[i % keyLen]
//   - keyLen defaults to 16 bytes (128-bit). The key is the user-supplied
//     master key, used directly without any KDF.
//
// File on-disk format (16-byte plaintext header + raw ciphertext):
//
//	[ 0.. 4)  magic    = "CPM1"
//	[ 4.. 8)  reserved = 0x00000000
//	[ 8..16)  origSize uint64 little-endian
//	[16.. )   ciphertext (length == origSize)
package crypto

import (
	"encoding/binary"
	"errors"
	"io"
)

const (
	Magic      = "CPM1"
	HeaderSize = 16
)

var (
	ErrBadMagic  = errors.New("cryptopan: bad magic in header")
	ErrShortRead = errors.New("cryptopan: short read on header")
)

type Header struct {
	OrigSize uint64
}

// EncodeHeader returns the 16-byte plaintext header for a file of origSize.
func EncodeHeader(origSize uint64) []byte {
	h := make([]byte, HeaderSize)
	copy(h[0:4], Magic)
	// [4:8) reserved = 0
	binary.LittleEndian.PutUint64(h[8:16], origSize)
	return h
}

// DecodeHeader parses a 16-byte header. Returns ErrBadMagic / ErrShortRead
// on malformed input. Returns io.EOF if r returned 0 bytes.
func DecodeHeader(r io.Reader) (Header, error) {
	buf := make([]byte, HeaderSize)
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.EOF) {
			return Header{}, io.EOF
		}
		return Header{}, err
	}
	if string(buf[0:4]) != Magic {
		return Header{}, ErrBadMagic
	}
	return Header{OrigSize: binary.LittleEndian.Uint64(buf[8:16])}, nil
}

// XORStream applies cipher[i] = plain[i] XOR key[i % keyLen] in place.
// The dst and src slices may alias (same backing array) — XOR is its own
// inverse and aliasing is safe.
//
// The compiler will auto-vectorize the inner byte loop; we keep it as
// straight-line Go to make that easy.
func XORStream(dst, src, key []byte) {
	if len(key) == 0 {
		panic("cryptopan: empty key")
	}
	klen := len(key)
	n := len(src)
	// Fast paths for the common 16-byte key.
	if klen == 16 {
		k := key // copy interface; prevents bounds check elision from backing off
		for i := 0; i < n; i++ {
			dst[i] = src[i] ^ k[i&15]
		}
		return
	}
	// Generic path: per-byte mod. The divisor is constant per call so
	// the compiler can specialize the modulus to a multiply-and-shift.
	for i := 0; i < n; i++ {
		dst[i] = src[i] ^ key[i%klen]
	}
}

// CopyXOR reads from src, applies XOR with key, writes to dst. Returns
// the number of plain bytes processed. dst and src must not alias.
//
// Suitable for streaming use; the bufSize argument controls the copy
// granularity (default 256 KiB if zero).
func CopyXOR(dst io.Writer, src io.Reader, key []byte, bufSize int) (int64, error) {
	if len(key) == 0 {
		panic("cryptopan: empty key")
	}
	if bufSize <= 0 {
		bufSize = 256 * 1024
	}
	buf := make([]byte, bufSize)
	klen := len(key)
	var total int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			xorKeyOffset(buf[:n], key, total%int64(klen), int64(klen))
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return total, werr
			}
			total += int64(n)
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

// xorKeyOffset applies cipher[i] = buf[i] XOR key[(off+i)%klen] in place.
func xorKeyOffset(buf, key []byte, off, klen int64) {
	// Hot loop: the same shape as XORStream but with an arbitrary
	// starting offset in the key cycle.
	if klen == 16 {
		k := key
		for i := 0; i < len(buf); i++ {
			buf[i] ^= k[(off+int64(i))&15]
		}
		return
	}
	for i := 0; i < len(buf); i++ {
		buf[i] ^= key[(off+int64(i))%klen]
	}
}
