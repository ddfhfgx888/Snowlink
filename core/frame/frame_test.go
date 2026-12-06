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

func TestSettingsTLV(t *testing.T) {
	var p []byte
	p = AppendSetting(p, SettingVersion, []byte{0, 1})
	p = AppendSetting(p, SettingPadScheme, []byte{0x02, 0x00, 0x04, 0x00})
	got, err := ParseSettings(p)
	if err != nil || len(got) != 2 {
		t.Fatalf("parse settings: %v %+v", err, got)
	}
	if got[0].ID != SettingVersion || len(got[0].Value) != 2 || got[1].ID != SettingPadScheme || len(got[1].Value) != 4 {
		t.Fatalf("unexpected settings: %+v", got)
	}
	if _, err := ParseSettings([]byte{1, 0, 5, 1, 2}); err == nil {
		t.Fatal("truncated setting accepted")
	}
}

func FuzzParseHeader(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0, 1, 0, 10})
	f.Add([]byte{9, 0, 0, 0, 2, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseHeader(data)
	})
}

func FuzzParseAddr(f *testing.F) {
	f.Add([]byte{1, 127, 0, 0, 1, 0, 80})
	f.Add([]byte{3, 4, 't', 'e', 's', 't', 1, 187})
	f.Add([]byte{4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 53})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = ParseAddr(data)
	})
}

func FuzzParseSettings(f *testing.F) {
	f.Add([]byte{1, 0, 2, 0, 1})
	f.Add([]byte{4, 0, 4, 2, 0, 4, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseSettings(data)
	})
}
