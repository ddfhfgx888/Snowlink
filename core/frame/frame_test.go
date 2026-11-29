package frame

import "testing"

func TestAddrRoundTrip(t *testing.T) {
	for _, s := range []string{"1.2.3.4:80", "[2001:db8::1]:443", "www.example.com:8443", "a:0"} {
		b, err := AppendAddr(nil, s)
		if err != nil {
			t.Fatal(s, err)
		}
		got, n, err := ParseAddr(b)
		if err != nil || got != s || n != len(b) {
			t.Fatalf("%s -> %q %d %v", s, got, n, err)
		}
	}
	if _, _, err := ParseAddr([]byte{3, 5, 'a'}); err == nil {
		t.Fatal("short domain accepted")
	}
}

func TestHeader(t *testing.T) {
	var b [7]byte
	PutHeader(b[:], Window, 77, 4)
	h, err := ParseHeader(b[:])
	if err != nil || h.Type != Window || h.Stream != 77 || h.Length != 4 {
		t.Fatal(h, err)
	}
	b[0] = 200
	if _, err := ParseHeader(b[:]); err == nil {
		t.Fatal("bad type accepted")
	}
}
