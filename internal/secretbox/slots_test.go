package secretbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const testPassword = "correct horse battery"

// lockedForTest makes a locked key file and returns its path and box.
func lockedForTest(t *testing.T) (string, *Box) {
	t.Helper()
	t.Cleanup(SetTestKDFIterations(1000))
	path := filepath.Join(t.TempDir(), KeyFile)
	box, err := Load(path, testToken)
	if err != nil {
		t.Fatal(err)
	}
	return path, box
}

func readLocked(t *testing.T, path string) lockedKey {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lk, err := parseLocked(raw)
	if err != nil {
		t.Fatal(err)
	}
	return lk
}

// An admin's slot opens the same key as the operator token, and only with
// that admin's password.
func TestSlotOpensTheKey(t *testing.T) {
	path, box := lockedForTest(t)
	sealed := sealWith(t, box, "sk_live_value")
	if err := PutSlot(path, box, Slot{ID: "usr_ada", Kind: SlotPassword, Tag: "t1"}, testPassword); err != nil {
		t.Fatal(err)
	}
	slots, err := ListSlots(path)
	if err != nil || len(slots) != 1 || slots[0] != (Slot{ID: "usr_ada", Kind: SlotPassword, Tag: "t1"}) {
		t.Fatalf("ListSlots = %+v, %v", slots, err)
	}
	opened, err := OpenSlot(path, "usr_ada", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	mustOpen(t, opened, sealed, "sk_live_value")

	if _, err := OpenSlot(path, "usr_ada", "another password"); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("wrong password: err = %v, want ErrWrongToken", err)
	}
	if _, err := OpenSlot(path, "usr_bob", testPassword); !errors.Is(err, ErrNoSlot) {
		t.Fatalf("no slot: err = %v, want ErrNoSlot", err)
	}
	// The operator token still opens it.
	again, err := Load(path, testToken)
	if err != nil {
		t.Fatal(err)
	}
	mustOpen(t, again, sealed, "sk_live_value")
	// A slot's password is not a token.
	if _, err := Load(path, testPassword); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("password as token: err = %v, want ErrWrongToken", err)
	}
}

// A second PutSlot for the same id replaces the slot: the old password no
// longer opens it.
func TestPutSlotReplaces(t *testing.T) {
	path, box := lockedForTest(t)
	if err := PutSlot(path, box, Slot{ID: "usr_ada", Kind: SlotPassword, Tag: "t1"}, testPassword); err != nil {
		t.Fatal(err)
	}
	if err := PutSlot(path, box, Slot{ID: "usr_ada", Kind: SlotPassword, Tag: "t2"}, "a new password!"); err != nil {
		t.Fatal(err)
	}
	if lk := readLocked(t, path); len(lk.Slots) != 1 || lk.Slots[0].Tag != "t2" {
		t.Fatalf("slots = %+v", lk.Slots)
	}
	if _, err := OpenSlot(path, "usr_ada", testPassword); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("old password: err = %v, want ErrWrongToken", err)
	}
	if _, err := OpenSlot(path, "usr_ada", "a new password!"); err != nil {
		t.Fatal(err)
	}
}

// A slot is only ever added for the key the file holds, and only to a
// locked file.
func TestPutSlotRefusesAnotherKey(t *testing.T) {
	path, _ := lockedForTest(t)
	other, err := New(bytes.Repeat([]byte{7}, keySize))
	if err != nil {
		t.Fatal(err)
	}
	if err := PutSlot(path, other, Slot{ID: "usr_ada", Kind: SlotPassword}, testPassword); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("another key: err = %v, want ErrKeyMismatch", err)
	}
	plain := filepath.Join(t.TempDir(), KeyFile)
	pbox, err := LoadOrCreate(plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := PutSlot(plain, pbox, Slot{ID: "usr_ada", Kind: SlotPassword}, testPassword); !errors.Is(err, ErrNotLocked) {
		t.Fatalf("plain file: err = %v, want ErrNotLocked", err)
	}
	if slots, err := ListSlots(plain); err != nil || len(slots) != 0 {
		t.Fatalf("plain ListSlots = %+v, %v", slots, err)
	}
	if n, err := DropSlots(plain, func(Slot) bool { return true }); err != nil || n != 0 {
		t.Fatalf("plain DropSlots = %d, %v", n, err)
	}
}

// A slot moved to another id, or opened without the slot label, does not
// open: the derivation and the associated data bind it to its place.
func TestSlotIsBoundToItsPlace(t *testing.T) {
	path, box := lockedForTest(t)
	if err := PutSlot(path, box, Slot{ID: "usr_ada", Kind: SlotPassword}, testPassword); err != nil {
		t.Fatal(err)
	}
	lk := readLocked(t, path)
	s := lk.Slots[0]
	if _, err := unwrapKey(testPassword, "", s.KDF, s.Iterations, s.Salt, s.Nonce, s.SealedKey, s.slot().aad()); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("without the label: err = %v, want ErrWrongToken", err)
	}
	moved := s
	moved.ID = "usr_mallory"
	lk.Slots = append(lk.Slots, moved)
	content, err := encodeLocked(lk)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSlot(path, "usr_mallory", testPassword); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("moved slot: err = %v, want ErrWrongToken", err)
	}
}

// Rewrapping under a new token keeps the slots; storing the key plain drops
// them, and locking it again does not bring them back.
func TestRelockKeepsSlots(t *testing.T) {
	path, box := lockedForTest(t)
	if err := PutSlot(path, box, Slot{ID: "usr_ada", Kind: SlotPassword}, testPassword); err != nil {
		t.Fatal(err)
	}
	if err := Relock(path, testToken, "new-token"); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSlot(path, "usr_ada", testPassword); err != nil {
		t.Fatalf("after relock: %v", err)
	}
	if _, err := Load(path, "new-token"); err != nil {
		t.Fatal(err)
	}
	if err := Relock(path, "new-token", ""); err != nil {
		t.Fatal(err)
	}
	if slots, _ := ListSlots(path); len(slots) != 0 {
		t.Fatalf("plain key keeps slots %+v", slots)
	}
	if err := Relock(path, "", testToken); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSlot(path, "usr_ada", testPassword); !errors.Is(err, ErrNoSlot) {
		t.Fatalf("relocked plain key: err = %v, want ErrNoSlot", err)
	}
}

// A key locked with slots alone is relocked with an admin's slot instead of
// a token: under a new token it keeps its slots, plain it drops them, and a
// wrong password, an unknown slot or a plain file change nothing.
func TestRelockWithSlot(t *testing.T) {
	t.Cleanup(SetTestKDFIterations(1000))
	path := filepath.Join(t.TempDir(), KeyFile)
	box, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := LockWithSlot(path, box, Slot{ID: "usr_ada", Kind: SlotPassword}, testPassword); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, secret string
		want       error
	}{
		{"usr_ada", "wrong password", ErrWrongToken},
		{"usr_bob", testPassword, ErrNoSlot},
	} {
		if err := RelockWithSlot(path, c.id, c.secret, "new-token"); !errors.Is(err, c.want) {
			t.Fatalf("RelockWithSlot(%s) = %v, want %v", c.id, err, c.want)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("a refused relock rewrote the file")
	}

	if err := RelockWithSlot(path, "usr_ada", testPassword, "new-token"); err != nil {
		t.Fatal(err)
	}
	if info, err := Describe(path); err != nil || !info.Token || len(info.Slots) != 1 {
		t.Fatalf("after relock: %+v, %v", info, err)
	}
	for _, open := range []func() (*Box, error){
		func() (*Box, error) { return Load(path, "new-token") },
		func() (*Box, error) { return OpenSlot(path, "usr_ada", testPassword) },
	} {
		got, err := open()
		if err != nil || got.KeyID() != box.KeyID() {
			t.Fatalf("relocked key: %v", err)
		}
	}

	if err := RelockWithSlot(path, "usr_ada", testPassword, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadOrCreate(path); err != nil || got.KeyID() != box.KeyID() {
		t.Fatalf("plain key: %v", err)
	}
	if err := RelockWithSlot(path, "usr_ada", testPassword, "new-token"); !errors.Is(err, ErrNotLocked) {
		t.Fatalf("plain file: err = %v, want ErrNotLocked", err)
	}
}

func TestDropSlots(t *testing.T) {
	path, box := lockedForTest(t)
	for _, id := range []string{"usr_ada", "usr_bob"} {
		if err := PutSlot(path, box, Slot{ID: id, Kind: SlotPassword}, testPassword); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := DropSlots(path, func(s Slot) bool { return s.ID == "usr_carol" }); err != nil || n != 0 {
		t.Fatalf("DropSlots(none) = %d, %v", n, err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("dropping nothing rewrote the file")
	}
	if n, err := DropSlots(path, func(s Slot) bool { return s.ID == "usr_ada" }); err != nil || n != 1 {
		t.Fatalf("DropSlots = %d, %v", n, err)
	}
	if _, err := OpenSlot(path, "usr_ada", testPassword); !errors.Is(err, ErrNoSlot) {
		t.Fatalf("dropped slot: err = %v, want ErrNoSlot", err)
	}
	if _, err := OpenSlot(path, "usr_bob", testPassword); err != nil {
		t.Fatal(err)
	}
}

// A locked file from before slots (no key id) gets its key id when the token
// opens it; a file whose slots were made for another key loses them.
func TestLoadStampsTheKeyID(t *testing.T) {
	path, box := lockedForTest(t)
	if err := PutSlot(path, box, Slot{ID: "usr_ada", Kind: SlotPassword}, testPassword); err != nil {
		t.Fatal(err)
	}
	lk := readLocked(t, path)
	want := lk.KeyID
	if want == "" || want != box.KeyID() {
		t.Fatalf("key id = %q, box %q", want, box.KeyID())
	}
	// As a build from before slots wrote it.
	lk.KeyID, lk.Slots = "", nil
	content, err := encodeLocked(lk)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, testToken); err != nil {
		t.Fatal(err)
	}
	if got := readLocked(t, path).KeyID; got != want {
		t.Fatalf("stamped key id = %q, want %q", got, want)
	}
	// Slots that name another key's id are dropped when the token opens it.
	lk = readLocked(t, path)
	lk.KeyID = "0123456789abcdef0123456789abcdef"
	lk.Slots = []keySlot{{ID: "usr_old", Kind: SlotPassword, KDF: kdfName, Iterations: 1, Salt: []byte{1}}}
	content, _ = encodeLocked(lk)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, testToken); err != nil {
		t.Fatal(err)
	}
	if lk := readLocked(t, path); lk.KeyID != want || len(lk.Slots) != 0 {
		t.Fatalf("after open: key id %q, slots %+v", lk.KeyID, lk.Slots)
	}
	// A build from before slots reads the file as it always did.
	var old struct {
		Format string `json:"format"`
	}
	raw, _ := os.ReadFile(path)
	if err := json.Unmarshal(raw, &old); err != nil || old.Format != lockedFormat {
		t.Fatalf("format = %q, %v", old.Format, err)
	}
}

// A rewrite never undoes a change another process made after it read the
// file.
func TestReplaceKeyFileIfRefusesAChangedFile(t *testing.T) {
	path, _ := lockedForTest(t)
	was, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Relock(path, testToken, "other-token"); err != nil {
		t.Fatal(err)
	}
	now, _ := os.ReadFile(path)
	if err := replaceKeyFileIf(path, was, []byte("x")); !errors.Is(err, errChanged) {
		t.Fatalf("err = %v, want errChanged", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, now) {
		t.Fatal("the changed file was overwritten")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temporary file left behind: %v", entries)
	}
}

// plainForTest makes a plain key file and returns its path and box.
func plainForTest(t *testing.T) (string, *Box) {
	t.Helper()
	t.Cleanup(SetTestKDFIterations(1000))
	path := filepath.Join(t.TempDir(), KeyFile)
	box, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, box
}

// A plain key locked with a slot alone keeps its key, opens with that slot
// only, and refuses every token.
func TestLockWithSlotLocksAPlainKeyInPlace(t *testing.T) {
	path, box := plainForTest(t)
	sealed := sealWith(t, box, "hunter2")
	ada := Slot{ID: "usr_ada", Kind: SlotPassword, Tag: "t1"}

	other, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := LockWithSlot(path, other, ada, testPassword); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("another key: %v", err)
	}
	if err := LockWithSlot(path, box, ada, testPassword); err != nil {
		t.Fatal(err)
	}
	info, err := Describe(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.State != KeyLocked || info.Token || len(info.Slots) != 1 || info.Slots[0] != ada {
		t.Fatalf("Describe = %+v", info)
	}
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, box.key) {
		t.Fatal("the key file holds the key in the clear")
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"kdf", "iterations", "salt", "nonce", "sealed_key"} {
		if _, ok := fields[k]; ok {
			t.Fatalf("a passwords-only file has the token's %q", k)
		}
	}

	opened, err := OpenSlot(path, ada.ID, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	mustOpen(t, opened, sealed, "hunter2")
	if _, err := Load(path, ""); !errors.Is(err, ErrLocked) {
		t.Fatalf("Load without a token: %v", err)
	}
	if _, err := Load(path, testToken); !errors.Is(err, ErrPasswordsOnly) {
		t.Fatalf("Load with a token: %v", err)
	}
	if err := Relock(path, testToken, "new-token"); !errors.Is(err, ErrPasswordsOnly) {
		t.Fatalf("Relock: %v", err)
	}

	// On a locked file it adds the slot, as PutSlot does.
	bob := Slot{ID: "usr_bob", Kind: SlotPassword, Tag: "t2"}
	if err := LockWithSlot(path, box, bob, "bob-password"); err != nil {
		t.Fatal(err)
	}
	if slots, _ := ListSlots(path); len(slots) != 2 {
		t.Fatalf("slots = %+v", slots)
	}
}

// A missing key file is written locked with the slot, never plain.
func TestLockWithSlotCreatesALockedKey(t *testing.T) {
	t.Cleanup(SetTestKDFIterations(1000))
	path := filepath.Join(t.TempDir(), "state", KeyFile)
	box, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := LockWithSlot(path, box, Slot{ID: "usr_ada", Kind: SlotPassword}, testPassword); err != nil {
		t.Fatal(err)
	}
	if info, _ := Describe(path); info.State != KeyLocked || info.Token || len(info.Slots) != 1 {
		t.Fatalf("Describe = %+v", info)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", fi.Mode(), err)
	}
	opened, err := OpenSlot(path, "usr_ada", testPassword)
	if err != nil || opened.KeyID() != box.KeyID() {
		t.Fatalf("OpenSlot = %v, %v", opened, err)
	}
}

// The token's wrapping goes only when the token opens it and a slot stays;
// WrapToken puts it back, and the last slot of a key no token opens stays.
func TestDropAndWrapToken(t *testing.T) {
	path, box := lockedForTest(t)
	if _, err := DropToken(path, testToken); !errors.Is(err, ErrNoSlot) {
		t.Fatalf("drop the only wrapping: %v", err)
	}
	ada := Slot{ID: "usr_ada", Kind: SlotPassword}
	if err := PutSlot(path, box, ada, testPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := DropToken(path, "another-token"); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("drop with another token: %v", err)
	}
	if dropped, err := DropToken(path, testToken); err != nil || !dropped {
		t.Fatalf("DropToken = %v, %v", dropped, err)
	}
	if dropped, err := DropToken(path, testToken); err != nil || dropped {
		t.Fatalf("again = %v, %v", dropped, err)
	}
	if _, err := Load(path, testToken); !errors.Is(err, ErrPasswordsOnly) {
		t.Fatalf("Load after the drop: %v", err)
	}
	if _, err := OpenSlot(path, ada.ID, testPassword); err != nil {
		t.Fatal(err)
	}

	if n, err := DropSlots(path, func(Slot) bool { return true }); !errors.Is(err, ErrLastSlot) || n != 0 {
		t.Fatalf("drop the last slot = %d, %v", n, err)
	}
	if slots, _ := ListSlots(path); len(slots) != 1 {
		t.Fatalf("slots = %+v", slots)
	}

	other, _ := Generate()
	if err := WrapToken(path, other, "new-token"); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("wrap another key: %v", err)
	}
	if err := WrapToken(path, box, "new-token"); err != nil {
		t.Fatal(err)
	}
	reopened, err := Load(path, "new-token")
	if err != nil || reopened.KeyID() != box.KeyID() {
		t.Fatalf("Load with the new token = %v, %v", reopened, err)
	}
	if info, _ := Describe(path); !info.Token || len(info.Slots) != 1 {
		t.Fatalf("Describe = %+v", info)
	}
	// With the token back, the last slot may go.
	if n, err := DropSlots(path, func(Slot) bool { return true }); err != nil || n != 1 {
		t.Fatalf("DropSlots = %d, %v", n, err)
	}
}

// An account's passkeys each have a slot beside its password's: one opens
// with that passkey's secret alone, and replacing or dropping one leaves the
// others.
func TestPasskeySlots(t *testing.T) {
	path, box := lockedForTest(t)
	sealed := sealWith(t, box, "sk_live_value")
	laptop, phone := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	put := func(s Slot, secret string) {
		t.Helper()
		if err := PutSlot(path, box, s, secret); err != nil {
			t.Fatal(err)
		}
	}
	put(Slot{ID: "usr_ada", Kind: SlotPasskey, Tag: "pk_laptop"}, string(laptop))
	put(Slot{ID: "usr_ada", Kind: SlotPassword, Tag: "t1"}, testPassword)
	put(Slot{ID: "usr_ada", Kind: SlotPasskey, Tag: "pk_phone"}, string(phone))
	info, err := Describe(path)
	if err != nil || info.Count(SlotPassword) != 1 || info.Count(SlotPasskey) != 2 {
		t.Fatalf("slots = %+v, %v", info.Slots, err)
	}

	for passkey, prf := range map[string][]byte{"pk_laptop": laptop, "pk_phone": phone} {
		opened, err := OpenPasskeySlot(path, "usr_ada", passkey, prf)
		if err != nil {
			t.Fatalf("%s: %v", passkey, err)
		}
		mustOpen(t, opened, sealed, "sk_live_value")
	}
	if _, err := OpenSlot(path, "usr_ada", testPassword); err != nil {
		t.Fatalf("the password beside them: %v", err)
	}
	if _, err := OpenPasskeySlot(path, "usr_ada", "pk_phone", laptop); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("another passkey's secret: %v", err)
	}
	if _, err := OpenPasskeySlot(path, "usr_bob", "pk_phone", phone); !errors.Is(err, ErrNoSlot) {
		t.Fatalf("another account: %v", err)
	}
	if _, err := OpenSlot(path, "usr_ada", string(phone)); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("a passkey's secret as the password: %v", err)
	}

	// Which passkey a slot is for is sealed with it: renaming it in the
	// file does not move it to another passkey.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(t.TempDir(), KeyFile)
	if err := os.WriteFile(moved, bytes.ReplaceAll(raw, []byte("pk_phone"), []byte("pk_other")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPasskeySlot(moved, "usr_ada", "pk_other", phone); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("a renamed slot: %v", err)
	}

	// A new password, and the same passkey again, replace only their own.
	put(Slot{ID: "usr_ada", Kind: SlotPassword, Tag: "t2"}, "a new password!")
	put(Slot{ID: "usr_ada", Kind: SlotPasskey, Tag: "pk_laptop"}, string(phone))
	if lk := readLocked(t, path); len(lk.Slots) != 3 {
		t.Fatalf("slots = %+v", lk.Slots)
	}
	if _, err := OpenPasskeySlot(path, "usr_ada", "pk_laptop", phone); err != nil {
		t.Fatalf("the replaced slot: %v", err)
	}
	n, err := DropSlots(path, func(s Slot) bool { return s.Kind == SlotPasskey && s.Tag == "pk_laptop" })
	if err != nil || n != 1 {
		t.Fatalf("drop one passkey: %d, %v", n, err)
	}
	if _, err := OpenPasskeySlot(path, "usr_ada", "pk_phone", phone); err != nil {
		t.Fatalf("the other passkey: %v", err)
	}
	if err := PutSlot(path, box, Slot{ID: "usr_ada", Kind: SlotPasskey}, string(phone)); err == nil {
		t.Fatal("a passkey slot that names no passkey was made")
	}
}
