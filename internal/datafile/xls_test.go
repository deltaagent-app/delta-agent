package datafile

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

var le = binary.LittleEndian

// entry is one directory entry of a synthetic compound file.
type entry struct {
	name string
	data string
}

// makeCFB builds a compound file whose root holds the streams: the
// allocation table in the first sectors, then the directory, the mini
// allocation table, the mini stream and the large streams.
func makeCFB(shift int, streams ...entry) []byte {
	size := 1 << shift
	sectors := func(n int) int { return (n + size - 1) / size }
	var mini []byte
	var miniFAT []uint32
	starts := make([]int, len(streams))
	var large []int
	for i, s := range streams {
		if len(s.data) >= cfbMiniCutoff {
			large = append(large, i)
			continue
		}
		starts[i] = len(miniFAT)
		for at := 0; at < len(s.data); at += cfbMiniSector {
			miniFAT = append(miniFAT, uint32(len(miniFAT)+1))
		}
		miniFAT[len(miniFAT)-1] = cfbEndOfChain
		mini = append(mini, s.data...)
		mini = append(mini, make([]byte, (cfbMiniSector-len(s.data)%cfbMiniSector)%cfbMiniSector)...)
	}
	lengths := []int{sectors((len(streams) + 1) * cfbEntrySize), sectors(4 * len(miniFAT)), sectors(len(mini))}
	for _, i := range large {
		lengths = append(lengths, sectors(len(streams[i].data)))
	}
	total := 0
	for _, n := range lengths {
		total += n
	}
	nfat := 1
	for nfat*size/4 < total+nfat {
		nfat++
	}

	var fat []uint32
	for range nfat {
		fat = append(fat, 0xFFFFFFFD)
	}
	chainStart := make([]uint32, len(lengths))
	for i, n := range lengths {
		chainStart[i] = cfbEndOfChain
		if n == 0 {
			continue
		}
		chainStart[i] = uint32(len(fat))
		for range n - 1 {
			fat = append(fat, uint32(len(fat)+1))
		}
		fat = append(fat, cfbEndOfChain)
	}
	for i, at := range large {
		starts[at] = int(chainStart[3+i])
	}

	out := make([]byte, size*(1+nfat+total))
	copy(out, cfbMagic)
	le.PutUint16(out[26:], uint16(3+(shift-9)/3))
	le.PutUint16(out[28:], 0xFFFE)
	le.PutUint16(out[30:], uint16(shift))
	le.PutUint16(out[32:], 6)
	le.PutUint32(out[44:], uint32(nfat))
	le.PutUint32(out[48:], chainStart[0])
	le.PutUint32(out[56:], cfbMiniCutoff)
	le.PutUint32(out[60:], chainStart[1])
	le.PutUint32(out[68:], cfbEndOfChain)
	for i := range cfbHeaderFATs {
		id := uint32(0xFFFFFFFF)
		if i < nfat {
			id = uint32(i)
		}
		le.PutUint32(out[76+4*i:], id)
	}
	at := func(sector uint32) []byte { return out[size*(int(sector)+1):] }
	for i, v := range fat {
		le.PutUint32(at(0)[4*i:], v)
	}
	dir := at(chainStart[0])
	put := func(i int, name string, typ byte, child, right, start uint32, length int) {
		e := dir[i*cfbEntrySize:]
		units := utf16.Encode([]rune(name))
		for j, u := range units {
			le.PutUint16(e[2*j:], u)
		}
		le.PutUint16(e[64:], uint16(2*len(units)+2))
		e[66] = typ
		le.PutUint32(e[68:], cfbNoEntry)
		le.PutUint32(e[72:], right)
		le.PutUint32(e[76:], child)
		le.PutUint32(e[116:], start)
		le.PutUint64(e[120:], uint64(length))
	}
	put(0, "Root Entry", cfbRootType, 1, cfbNoEntry, chainStart[2], len(mini))
	for i, s := range streams {
		right := uint32(i + 2)
		if i == len(streams)-1 {
			right = cfbNoEntry
		}
		put(i+1, s.name, cfbStreamType, cfbNoEntry, right, uint32(starts[i]), len(s.data))
	}
	for i, v := range miniFAT {
		le.PutUint32(at(chainStart[1])[4*i:], v)
	}
	if len(mini) > 0 {
		copy(at(chainStart[2]), mini)
	}
	for _, i := range large {
		copy(at(uint32(starts[i])), streams[i].data)
	}
	return out
}

// rec is one BIFF record; its values are written little-endian: uint8,
// uint16, uint32, float64, or bytes as they are.
func rec(typ uint16, values ...any) string {
	var body []byte
	for _, v := range values {
		switch v := v.(type) {
		case int:
			body = le.AppendUint16(body, uint16(v))
		case byte:
			body = append(body, v)
		case uint32:
			body = le.AppendUint32(body, v)
		case float64:
			body = le.AppendUint64(body, math.Float64bits(v))
		case string:
			body = append(body, v...)
		}
	}
	out := le.AppendUint16(nil, typ)
	out = le.AppendUint16(out, uint16(len(body)))
	return string(append(out, body...))
}

func wide(s string) string {
	var out []byte
	for _, u := range utf16.Encode([]rune(s)) {
		out = le.AppendUint16(out, u)
	}
	return string(out)
}

// xlStr is a string with its two-byte length, uncompressed.
func xlStr(s string) string {
	return string(le.AppendUint16(nil, uint16(len(utf16.Encode([]rune(s)))))) + "\x01" + wide(s)
}

func bofRec(kind int) string { return rec(biffBOF, biff8, kind, uint32(0)) }

type xlsSheet struct {
	name  string
	state byte
	kind  byte
	body  string
}

// makeStream is a Workbook stream: the globals, then each sheet.
func makeStream(globals string, sheets ...xlsSheet) string {
	head := func(offsets []int) string {
		out := bofRec(biffGlobals) + globals
		for i, s := range sheets {
			out += rec(biffBoundSheet, uint32(offsets[i]), s.state, s.kind, byte(len(utf16.Encode([]rune(s.name)))), byte(1), wide(s.name))
		}
		return out + rec(biffEOF)
	}
	offsets := make([]int, len(sheets))
	at := len(head(offsets))
	var tail strings.Builder
	for i, s := range sheets {
		offsets[i] = at + tail.Len()
		tail.WriteString(bofRec(biffWorksheet) + s.body + rec(biffEOF))
	}
	return head(offsets) + tail.String()
}

func makeXLS(globals string, sheets ...xlsSheet) []byte {
	return makeCFB(9, entry{"Workbook", makeStream(globals, sheets...)})
}

func formats(ids ...int) string {
	var out string
	for _, id := range ids {
		out += rec(biffXF, 0, id, 0)
	}
	return out
}

func TestXLSValues(t *testing.T) {
	// Four shared strings; the second runs on into CONTINUE records,
	// changing from one byte a character to two and back, and carries
	// formatting runs and a phonetic block that are cut in two.
	sst := rec(biffSST, uint32(9), uint32(4), xlStr("name"),
		9, byte(0x0C), 1, uint32(6), "he") +
		rec(biffContinue, byte(1), wide("l€")) +
		rec(biffContinue, byte(0), "o", "ru") +
		rec(biffContinue, byte(0), "n!", "ru") +
		rec(biffContinue, "ns", "phon") +
		rec(biffContinue, "et", 2, byte(0), "\xe9\x00") +
		// A header ending a record: its characters start the next one.
		rec(biffContinue, 1, byte(0)) +
		rec(biffContinue, byte(1), wide("漢"))
	number := func(row, col, xf int, f float64) string { return rec(biffNumber, row, col, xf, f) }
	formula := func(row, col, xf int, result any) string {
		return rec(biffFormula, row, col, xf, result, 0, uint32(0), 0)
	}
	special := func(kind, v byte) string { return string([]byte{kind, 0, v, 0, 0, 0, 0xFF, 0xFF}) }
	rk := func(v int32, flags uint32) uint32 { return uint32(v)<<2 | flags }
	body := rec(biffLabelSST, 0, 0, 0, uint32(0)) +
		rec(biffLabelSST, 0, 1, 0, uint32(1)) +
		rec(biffLabelSST, 0, 2, 0, uint32(2)) +
		rec(biffLabelSST, 0, 3, 0, uint32(3)) +
		rec(biffLabelSST, 0, 4, 0, uint32(99)) +
		rec(biffLabel, 1, 0, 0, xlStr("label")) +
		rec(biffRString, 1, 1, 0, 2, byte(0), "rs", 0) +
		rec(biffRK, 1, 2, 0, rk(-7, 2)) +
		rec(biffRK, 1, 3, 0, rk(1250, 3)) +
		rec(biffRK, 1, 4, 0, uint32(math.Float64bits(2.5)>>32)) +
		rec(biffRK, 1, 5, 0, uint32(math.Float64bits(250)>>32)|1) +
		rec(biffMulRK, 2, 0, 1, rk(46082, 2), 2, rk(1, 2), 0, rk(3, 2), 2) +
		number(2, 3, 0, 1.5) + number(2, 4, 4, 0.25) + number(2, 5, 0, 0.1+0.2) +
		formula(3, 0, 0, 42.5) +
		formula(3, 1, 0, special(0, 0)) + rec(0x04BC, 0) + rec(biffString, 6, byte(1), wide("te")) + rec(biffContinue, byte(0), "xted") +
		formula(3, 2, 0, special(1, 1)) +
		formula(3, 3, 0, special(2, 0x2A)) +
		formula(3, 4, 0, special(3, 0)) +
		formula(3, 5, 0, special(0, 0)) + // no STRING record follows
		rec(biffBoolErr, 4, 0, 0, byte(0), byte(0)) +
		rec(biffBoolErr, 4, 1, 0, byte(0x99), byte(1)) +
		// A chart drawn on the sheet is a substream of its own.
		bofRec(0x0020) + number(4, 2, 0, 9) + rec(biffEOF) +
		rec(biffMergedCells, 2, 0, 1, 0, 0, 8, 9, 0, 1)
	globals := rec(biffFormat, 164, xlStr("[h]:mm")) + formats(0, 14, 164, 20, 164) + sst
	data := makeXLS(globals, xlsSheet{name: "Chart", kind: 2}, xlsSheet{name: "Dätä", body: body})

	f, err := ReadSheet("book.xls", data, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "name,hel€orun!,é,漢,,\n" +
		"label,rs,-7,12.5,2.5,2.5\n" +
		"2026-03-01,24:00:00,3,1.5,06:00:00,0.3\n" +
		"42.5,texted,TRUE,#N/A,,\n" +
		"FALSE,#UNKNOWN!,,,,\n"
	if f.Text != want || f.Profile.Workbook != WorkbookXLS || f.Profile.Sheet != "Dätä" {
		t.Fatalf("text:\n%q\nwant\n%q\nsheet %q", f.Text, want, f.Profile.Sheet)
	}
	for code, at := range map[string]string{ProblemFormulaNoValue: "F4", ProblemErrorCells: "D4", ProblemMergedCells: "A1"} {
		if p := problem(f.Profile, code); p == nil || p.Cell != at {
			t.Errorf("%s: %+v, want at %s", code, p, at)
		}
	}

	// The 1904 date system counts from 1 January 1904.
	data = makeXLS(rec(biffDateMode, 1)+formats(14), xlsSheet{name: "Mac", body: number(0, 0, 0, 0) + number(0, 1, 0, 366)})
	if f := mustSheet(t, data, ""); f.Text != "1904-01-01,1905-01-01\n" {
		t.Fatalf("1904: %q", f.Text)
	}
}

// The stream is found whether it lies in the mini stream or in sectors of
// its own, of either size, and listed past the header's table.
func TestXLSContainers(t *testing.T) {
	small := makeStream("", xlsSheet{name: "S", body: rec(biffLabel, 0, 0, 0, xlStr("small"))})
	long := strings.Repeat("x", 6000)
	large := makeStream("", xlsSheet{name: "S", body: rec(biffLabel, 0, 0, 0, xlStr(long))})
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"mini":         {makeCFB(9, entry{"\x05SummaryInformation", "abc"}, entry{"Workbook", small}), "small\n"},
		"sectors":      {makeCFB(9, entry{"other", "abc"}, entry{"WORKBOOK", large}), long + "\n"},
		"4096":         {makeCFB(12, entry{"Workbook", large}), long + "\n"},
		"4096 mini":    {makeCFB(12, entry{"Workbook", small}), "small\n"},
		"beyond DIFAT": {manyFATs(small), "small\n"},
	} {
		f, err := ReadSheet("book.xls", tc.data, "")
		if err != nil || f.Text != tc.want {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// manyFATs makes the header count more allocation table sectors than it
// can list, the rest in a DIFAT sector.
func manyFATs(stream string) []byte {
	const size, more = 512, cfbHeaderFATs + 3
	data := makeCFB(9, entry{"Workbook", stream})
	first := len(data)/size - 1
	data = append(data, make([]byte, size*(more-1+1))...)
	difat := data[size*(first+more):]
	for i := 1; i < more; i++ {
		id := uint32(first + i - 1)
		if i < cfbHeaderFATs {
			le.PutUint32(data[76+4*i:], id)
		} else {
			le.PutUint32(difat[4*(i-cfbHeaderFATs):], id)
		}
		for j := range size / 4 {
			le.PutUint32(data[size*(int(id)+1)+4*j:], cfbNoEntry)
		}
	}
	le.PutUint32(difat[size-4:], cfbEndOfChain)
	le.PutUint32(data[44:], more)
	le.PutUint32(data[68:], uint32(first+more-1))
	return data
}

func TestXLSRefusals(t *testing.T) {
	cell := rec(biffNumber, 0, 0, 0, 1.0)
	good := makeStream("", xlsSheet{name: "S", body: cell})
	// patch overwrites four bytes of a good file whose stream starts in
	// sector 2, after the allocation table and the directory.
	patch := func(at int, v uint32) []byte {
		data := makeCFB(9, entry{"Workbook", good + strings.Repeat("\x00", cfbMiniCutoff)})
		le.PutUint32(data[at:], v)
		return data
	}
	// A directory entry that is its own sibling.
	loop := makeCFB(9, entry{"other", good + strings.Repeat("\x00", cfbMiniCutoff)})
	le.PutUint32(loop[512*2+cfbEntrySize+68:], 1)
	cfbOf := func(stream string) []byte { return makeCFB(9, entry{"Workbook", stream}) }
	str := rec(biffLabelSST, 0, 0, 0, uint32(0))
	big := makeXLS(rec(biffSST, uint32(1), uint32(1), xlStr(strings.Repeat("x", 4000))),
		xlsSheet{name: "Big", body: strings.Repeat(str, 300)})
	// Every sheet may name the same records: reading them all is bounded.
	shared := makeStream("", slices.Repeat([]xlsSheet{{name: "A"}}, MaxSheets)...)
	blanks := strings.Repeat(rec(0x0201, 0, 0, 0), 60_000)
	for i := 0; i+12 < len(shared); i++ {
		if le.Uint16([]byte(shared[i:])) == biffBoundSheet {
			b := []byte(shared)
			le.PutUint32(b[i+4:], uint32(len(shared)))
			shared = string(b)
		}
	}
	shared += bofRec(biffWorksheet) + blanks + rec(biffEOF)

	for name, tc := range map[string]struct {
		data []byte
		code string
	}{
		"header only":    {[]byte(string(cfbMagic) + "rest"), RefuseSpreadsheet},
		"encrypted":      {makeXLS(rec(biffFilePass, 1, 1, 1), xlsSheet{name: "S", body: cell}), RefuseSpreadsheet},
		"encrypted xlsx": {makeCFB(9, entry{"EncryptionInfo", "x"}, entry{"EncryptedPackage", "y"}), RefuseSpreadsheet},
		"Excel 95":       {makeCFB(9, entry{"Book", good}), RefuseSpreadsheet},
		"BIFF5":          {cfbOf(rec(biffBOF, 0x0500, biffGlobals) + rec(biffEOF)), RefuseSpreadsheet},
		"no EOF":         {cfbOf(bofRec(biffGlobals)), RefuseSpreadsheet},
		"record cut":     {cfbOf(good[:len(good)-6]), RefuseSpreadsheet},
		"SST cut":        {makeXLS(rec(biffSST, uint32(1), uint32(1<<30), xlStr("a")), xlsSheet{name: "S"}), RefuseSpreadsheet},
		"string cut":     {makeXLS(rec(biffSST, uint32(1), uint32(1), 500, byte(0), "a"), xlsSheet{name: "S"}), RefuseSpreadsheet},
		"sheet offset":   {cfbOf(bofRec(biffGlobals) + rec(biffBoundSheet, uint32(1<<31), 0, byte(1), byte(0), "S") + rec(biffEOF)), RefuseSpreadsheet},
		"sheet cycle":    {cfbOf(bofRec(biffGlobals) + rec(biffBoundSheet, uint32(0), 0, byte(1), byte(0), "S") + rec(biffEOF)), RefuseSpreadsheet},
		"FAT cycle":      {patch(512+4*2, 2), RefuseSpreadsheet},
		"FAT past end":   {patch(512+4*2, 9999), RefuseSpreadsheet},
		"DIR cycle":      {patch(512+4*1, 1), RefuseSpreadsheet},
		"FAT count":      {patch(44, 1<<30), RefuseSpreadsheet},
		"FAT twice":      {patch(44, 2), RefuseSpreadsheet},
		"stream size":    {patch(512*2+cfbEntrySize+120, 1<<30), RefuseSpreadsheet},
		"tree cycle":     {loop, RefuseSpreadsheet},
		"sector size":    {patch(30, 20), RefuseSpreadsheet},
		"no values":      {makeXLS("", xlsSheet{name: "A"}, xlsSheet{name: "B"}), RefuseEmpty},
		"too large":      {big, RefuseSheetTooLarge},
		"reread":         {makeCFB(9, entry{"Workbook", shared}), RefuseSheetTooLarge},
	} {
		if len(tc.data) > MaxBytes {
			t.Fatalf("%s: the fixture is %d bytes", name, len(tc.data))
		}
		_, err := ReadSheet("book.xls", tc.data, "")
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Code != tc.code {
			t.Errorf("%s: %v, want %s", name, err, tc.code)
		}
	}
}
