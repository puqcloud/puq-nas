// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/bits"
	"strings"
	"unicode/utf16"
)

// ComputeNTHash computes the Samba / NT LM password hash: MD4(UTF-16LE(password)),
// returned as a 32-character uppercase hex string for smbpasswd.
func ComputeNTHash(password string) string {
	units := utf16.Encode([]rune(password))
	buf := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[i*2:], u)
	}
	digest := md4Sum(buf)
	return strings.ToUpper(hex.EncodeToString(digest[:]))
}

// RFC 1320 MD4 implementation (Go stdlib x/crypto/md4 is forbidden by zero-external-deps policy).
func md4Sum(msg []byte) [16]byte {
	origBitLen := uint64(len(msg)) * 8
	padded := make([]byte, len(msg)+1)
	copy(padded, msg)
	padded[len(msg)] = 0x80
	for len(padded)%64 != 56 {
		padded = append(padded, 0)
	}
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], origBitLen)
	padded = append(padded, lenBuf[:]...)

	a, b, c, d := uint32(0x67452301), uint32(0xefcdab89), uint32(0x98badcfe), uint32(0x10325476)
	var x [16]uint32

	f := func(x, y, z uint32) uint32 { return (x & y) | (^x & z) }
	g := func(x, y, z uint32) uint32 { return (x & y) | (x & z) | (y & z) }
	h := func(x, y, z uint32) uint32 { return x ^ y ^ z }

	for off := 0; off < len(padded); off += 64 {
		for i := range 16 {
			x[i] = binary.LittleEndian.Uint32(padded[off+i*4 : off+i*4+4])
		}
		aa, bb, cc, dd := a, b, c, d

		// Round 1
		r1 := [16]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
		s1 := [4]int{3, 7, 11, 19}
		for i := 0; i < 16; i += 4 {
			a = bits.RotateLeft32(a+f(b, c, d)+x[r1[i+0]], s1[0])
			d = bits.RotateLeft32(d+f(a, b, c)+x[r1[i+1]], s1[1])
			c = bits.RotateLeft32(c+f(d, a, b)+x[r1[i+2]], s1[2])
			b = bits.RotateLeft32(b+f(c, d, a)+x[r1[i+3]], s1[3])
		}

		// Round 2
		r2 := [16]int{0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15}
		s2 := [4]int{3, 5, 9, 13}
		const c2 = uint32(0x5a827999)
		for i := 0; i < 16; i += 4 {
			a = bits.RotateLeft32(a+g(b, c, d)+x[r2[i+0]]+c2, s2[0])
			d = bits.RotateLeft32(d+g(a, b, c)+x[r2[i+1]]+c2, s2[1])
			c = bits.RotateLeft32(c+g(d, a, b)+x[r2[i+2]]+c2, s2[2])
			b = bits.RotateLeft32(b+g(c, d, a)+x[r2[i+3]]+c2, s2[3])
		}

		// Round 3
		r3 := [16]int{0, 8, 4, 12, 2, 10, 6, 14, 1, 9, 5, 13, 3, 11, 7, 15}
		s3 := [4]int{3, 9, 11, 15}
		const c3 = uint32(0x6ed9eba1)
		for i := 0; i < 16; i += 4 {
			a = bits.RotateLeft32(a+h(b, c, d)+x[r3[i+0]]+c3, s3[0])
			d = bits.RotateLeft32(d+h(a, b, c)+x[r3[i+1]]+c3, s3[1])
			c = bits.RotateLeft32(c+h(d, a, b)+x[r3[i+2]]+c3, s3[2])
			b = bits.RotateLeft32(b+h(c, d, a)+x[r3[i+3]]+c3, s3[3])
		}

		a += aa
		b += bb
		c += cc
		d += dd
	}

	var out [16]byte
	binary.LittleEndian.PutUint32(out[0:4], a)
	binary.LittleEndian.PutUint32(out[4:8], b)
	binary.LittleEndian.PutUint32(out[8:12], c)
	binary.LittleEndian.PutUint32(out[12:16], d)
	return out
}

const cryptBase64Alphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// ComputeShadowSHA512 generates a glibc-compatible SHA512 crypt ($6$...) entry for /etc/shadow.
func ComputeShadowSHA512(password string) (string, error) {
	rawSalt := make([]byte, 16)
	if _, err := rand.Read(rawSalt); err != nil {
		return "", fmt.Errorf("generate shadow salt: %w", err)
	}
	var sb strings.Builder
	sb.Grow(16)
	for _, b := range rawSalt {
		sb.WriteByte(cryptBase64Alphabet[int(b)%len(cryptBase64Alphabet)])
	}
	return sha512Crypt(password, sb.String()), nil
}

// sha512Crypt implements SHA512 Unix crypt ($6$) specification.
func sha512Crypt(password, salt string) string {
	const rounds = 5000
	if len(salt) > 16 {
		salt = salt[:16]
	}
	key := []byte(password)
	saltBytes := []byte(salt)

	// Steps 1-8: compute digest B = SHA512(key + salt + key) and digest A.
	hB := sha512.New()
	hB.Write(key)
	hB.Write(saltBytes)
	hB.Write(key)
	digestB := hB.Sum(nil)

	hA := sha512.New()
	hA.Write(key)
	hA.Write(saltBytes)
	for rem := len(key); rem > 64; rem -= 64 {
		hA.Write(digestB)
	}
	if len(key) > 0 {
		hA.Write(digestB[:len(key)%64])
	}
	for n := len(key); n > 0; n >>= 1 {
		if n&1 != 0 {
			hA.Write(digestB)
		} else {
			hA.Write(key)
		}
	}
	digestA := hA.Sum(nil)

	// Steps 13-16: compute byte sequence P from DP = SHA512(key * len(key)).
	hDP := sha512.New()
	for range len(key) {
		hDP.Write(key)
	}
	dp := hDP.Sum(nil)
	pBytes := repeatDigest(dp, len(key))

	// Steps 17-20: compute byte sequence S from DS = SHA512(salt * (16 + digestA[0])).
	hDS := sha512.New()
	for range 16 + int(digestA[0]) {
		hDS.Write(saltBytes)
	}
	ds := hDS.Sum(nil)
	sBytes := repeatDigest(ds, len(saltBytes))

	// Step 21: 5000 stretching rounds.
	cDigest := digestA
	for r := range rounds {
		hc := sha512.New()
		if r&1 != 0 {
			hc.Write(pBytes)
		} else {
			hc.Write(cDigest)
		}
		if r%3 != 0 {
			hc.Write(sBytes)
		}
		if r%7 != 0 {
			hc.Write(pBytes)
		}
		if r&1 != 0 {
			hc.Write(cDigest)
		} else {
			hc.Write(pBytes)
		}
		cDigest = hc.Sum(cDigest[:0])
	}

	// Step 22: encode 64-byte digest with custom SHA512 crypt permutation.
	var encoded strings.Builder
	encoded.Grow(86)
	encodeTriplet(&encoded, cDigest[0], cDigest[21], cDigest[42], 4)
	encodeTriplet(&encoded, cDigest[22], cDigest[43], cDigest[1], 4)
	encodeTriplet(&encoded, cDigest[44], cDigest[2], cDigest[23], 4)
	encodeTriplet(&encoded, cDigest[3], cDigest[24], cDigest[45], 4)
	encodeTriplet(&encoded, cDigest[25], cDigest[46], cDigest[4], 4)
	encodeTriplet(&encoded, cDigest[47], cDigest[5], cDigest[26], 4)
	encodeTriplet(&encoded, cDigest[6], cDigest[27], cDigest[48], 4)
	encodeTriplet(&encoded, cDigest[28], cDigest[49], cDigest[7], 4)
	encodeTriplet(&encoded, cDigest[50], cDigest[8], cDigest[29], 4)
	encodeTriplet(&encoded, cDigest[9], cDigest[30], cDigest[51], 4)
	encodeTriplet(&encoded, cDigest[31], cDigest[52], cDigest[10], 4)
	encodeTriplet(&encoded, cDigest[53], cDigest[11], cDigest[32], 4)
	encodeTriplet(&encoded, cDigest[12], cDigest[33], cDigest[54], 4)
	encodeTriplet(&encoded, cDigest[34], cDigest[55], cDigest[13], 4)
	encodeTriplet(&encoded, cDigest[56], cDigest[14], cDigest[35], 4)
	encodeTriplet(&encoded, cDigest[15], cDigest[36], cDigest[57], 4)
	encodeTriplet(&encoded, cDigest[37], cDigest[58], cDigest[16], 4)
	encodeTriplet(&encoded, cDigest[59], cDigest[17], cDigest[38], 4)
	encodeTriplet(&encoded, cDigest[18], cDigest[39], cDigest[60], 4)
	encodeTriplet(&encoded, cDigest[40], cDigest[61], cDigest[19], 4)
	encodeTriplet(&encoded, cDigest[62], cDigest[20], cDigest[41], 4)
	encodeTriplet(&encoded, 0, 0, cDigest[63], 2)

	return "$6$" + salt + "$" + encoded.String()
}

func repeatDigest(digest []byte, targetLen int) []byte {
	out := make([]byte, 0, targetLen)
	for len(out)+len(digest) <= targetLen {
		out = append(out, digest...)
	}
	if rem := targetLen - len(out); rem > 0 {
		out = append(out, digest[:rem]...)
	}
	return out
}

func encodeTriplet(b *strings.Builder, b2, b1, b0 byte, n int) {
	w := (uint32(b2) << 16) | (uint32(b1) << 8) | uint32(b0)
	for range n {
		b.WriteByte(cryptBase64Alphabet[w&0x3f])
		w >>= 6
	}
}
