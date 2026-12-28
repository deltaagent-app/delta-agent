package termhost

import (
	"encoding/binary"
	"slices"
	"testing"
)

func TestDarwinArgvStopsBeforeEnvironment(t *testing.T) {
	raw := binary.NativeEndian.AppendUint32(nil, 3)
	raw = append(raw, "/bin/sh\x00\x00\x00sh\x00/a b/test\x00\x00TOKEN=value\x00"...)
	if got := darwinArgv(raw); !slices.Equal(got, []string{"sh", "/a b/test", ""}) {
		t.Fatalf("argv = %q", got)
	}
	for _, bad := range [][]byte{raw[:2], raw[:6], raw[:17]} {
		if darwinArgv(bad) != nil {
			t.Fatal("accepted truncated arguments")
		}
	}
}
