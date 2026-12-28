package datafile

import (
	"bytes"
	"crypto/md5"
	"crypto/rc4"
	"encoding/binary"
	"unicode/utf16"
)

// Excel encrypts an .xls whose structure is protected with this fixed
// password when the person set none for opening it, and tries it before
// asking for one: to them the workbook is not password-protected. Excel
// does so with the oldest of the RC4 schemes ([MS-OFFCRYPTO] 2.3.6), 2010
// included, so that is the only one read here.
const xlsDefaultPassword = "VelvetSweatshop"

// rc4Block is how much of the stream each RC4 key covers.
const rc4Block = 1024

// decrypt replaces the records from off on by their plain text. info is
// the body of the FILEPASS record before them.
func (w *workbook) decrypt(info []byte, off int) error {
	// RC4 (1), version 1.1, then the salt, a verifier and its hash.
	if len(info) != 54 || !bytes.Equal(info[:6], []byte{1, 0, 1, 0, 1, 0}) {
		return broken("another encryption")
	}
	key := newRC4Key(xlsDefaultPassword, info[6:22])
	check := make([]byte, 32)
	if err := key.xor(check, info[22:], 0); err != nil {
		return err
	}
	if sum := md5.Sum(check[:16]); !bytes.Equal(sum[:], check[16:]) {
		return broken("password-protected")
	}

	plain := make([]byte, len(w.stream))
	for at := 0; at < len(plain); at += rc4Block {
		end := min(at+rc4Block, len(plain))
		if err := key.xor(plain[at:end], w.stream[at:end], uint32(at/rc4Block)); err != nil {
			return err
		}
	}
	// What Excel leaves readable still counts towards the key stream: the
	// record headers, BOF records and where each sheet starts.
	copy(plain, w.stream[:off])
	for off <= len(plain)-4 {
		typ := binary.LittleEndian.Uint16(w.stream[off:])
		size := int(binary.LittleEndian.Uint16(w.stream[off+2:]))
		clear := 4
		switch typ {
		case biffBOF:
			clear += size
		case biffBoundSheet:
			clear += min(size, 4)
		}
		copy(plain[off:], w.stream[off:min(off+clear, len(plain))])
		off += 4 + size
	}
	w.stream = plain
	return nil
}

// rc4Key is the 40-bit secret the key of every block is made from.
type rc4Key [5]byte

func newRC4Key(password string, salt []byte) rc4Key {
	var text []byte
	for _, u := range utf16.Encode([]rune(password)) {
		text = binary.LittleEndian.AppendUint16(text, u)
	}
	sum := md5.Sum(text)
	sum = md5.Sum(bytes.Repeat(append(sum[:5:5], salt...), 16))
	return rc4Key(sum[:5])
}

// xor en- or decrypts src, which starts the given block, into dst.
func (k rc4Key) xor(dst, src []byte, block uint32) error {
	sum := md5.Sum(binary.LittleEndian.AppendUint32(k[:], block))
	c, err := rc4.NewCipher(sum[:])
	if err != nil {
		return err
	}
	c.XORKeyStream(dst, src)
	return nil
}
