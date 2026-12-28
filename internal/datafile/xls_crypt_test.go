package datafile

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// encryptXLS is makeXLS as Excel saves it under a password: globals and
// sheets behind a FILEPASS record, encrypted byte by byte.
func encryptXLS(t *testing.T, password, before, globals string, sheets ...xlsSheet) []byte {
	t.Helper()
	salt := []byte("0123456789abcdef")
	key := newRC4Key(password, salt)
	verifier := []byte("fedcba9876543210")
	sum := md5.Sum(verifier)
	check := append(verifier, sum[:]...)
	if err := key.xor(check, check, 0); err != nil {
		t.Fatal(err)
	}
	pass := rec(biffFilePass, 1, 1, 1, string(salt), string(check))
	stream := []byte(makeStream(before+pass+globals, sheets...))

	pad := make([]byte, (len(stream)/rc4Block+1)*rc4Block)
	for i := 0; i < len(pad); i += rc4Block {
		if err := key.xor(pad[i:i+rc4Block], pad[i:i+rc4Block], uint32(i/rc4Block)); err != nil {
			t.Fatal(err)
		}
	}
	for off := len(bofRec(biffGlobals) + before + pass); off < len(stream); {
		typ, size := le.Uint16(stream[off:]), int(le.Uint16(stream[off+2:]))
		from := 0
		if typ == biffBOF {
			from = size
		} else if typ == biffBoundSheet {
			from = 4
		}
		for i := off + 4 + from; i < off+4+size; i++ {
			stream[i] ^= pad[i]
		}
		off += 4 + size
	}
	return makeCFB(9, entry{"Workbook", string(stream)})
}

func TestXLSDefaultPassword(t *testing.T) {
	// Text long enough to need several keys, on into a CONTINUE record.
	long := strings.Repeat("long text ", 300)
	globals := formats(0, 14) + rec(biffSST, uint32(2), uint32(2), xlStr("name"), 3000, byte(0), long[:2000]) +
		rec(biffContinue, byte(0), long[2000:])
	sheets := []xlsSheet{
		{name: "First", body: rec(biffLabelSST, 0, 0, 0, uint32(0)) + rec(biffNumber, 1, 0, 1, 46082.0)},
		{name: "Second", body: rec(biffLabelSST, 0, 0, 0, uint32(1)) + rec(biffNumber, 0, 1, 0, 1.5)},
	}
	const writeProtect = 0x0086
	for _, before := range []string{"", rec(writeProtect)} {
		data := encryptXLS(t, xlsDefaultPassword, before, globals, sheets...)
		plain := makeXLS(globals, sheets...)
		for _, s := range sheets {
			want, err := ReadSheet("book.xls", plain, s.name)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ReadSheet("book.xls", data, s.name)
			if err != nil {
				t.Fatalf("%s: %v", s.name, err)
			}
			if got.Text != want.Text {
				t.Errorf("%s: %q, want %q", s.name, got.Text, want.Text)
			}
		}
	}
}

func TestXLSOtherPasswordsRefused(t *testing.T) {
	sheet := xlsSheet{name: "S", body: rec(biffNumber, 0, 0, 0, 1.0)}
	twice := rec(biffFilePass, 1, 1, 1, strings.Repeat("x", 48))
	for name, data := range map[string][]byte{
		"own password": encryptXLS(t, "secret", "", "", sheet),
		"XOR":          makeXLS(rec(biffFilePass, 0, 0x1234, 0x5678), sheet),
		"CryptoAPI":    makeXLS(rec(biffFilePass, 1, 4, 2, strings.Repeat("x", 194)), sheet),
		"cut short":    makeXLS(rec(biffFilePass, 1, 1, 1, "salt"), sheet),
		"empty":        makeXLS(rec(biffFilePass), sheet),
		"twice":        encryptXLS(t, xlsDefaultPassword, "", twice, sheet),
	} {
		_, err := ReadSheet("book.xls", data, "")
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Code != RefuseSpreadsheet {
			t.Errorf("%s: %v, want %s", name, err, RefuseSpreadsheet)
		}
	}
}

// The FILEPASS record of a workbook saved by Excel 2010 with its structure
// protected and no password to open it (Apache POI's test file 50833.xls).
func TestXLSDefaultPasswordOfExcel(t *testing.T) {
	info, err := hex.DecodeString("0100010001002c8556096f59ef0180278bfcf2b8f918f7bb5c8cc636a2f10bfc896cfe0c7cc4ebefa6b9d5f6d1efac02985a4ced79a2")
	if err != nil {
		t.Fatal(err)
	}
	w := &workbook{}
	if err := w.decrypt(info, 0); err != nil {
		t.Error(err)
	}
	info[53] ^= 1
	if err := w.decrypt(info, 0); err == nil {
		t.Error("a wrong verifier was accepted")
	}
}
