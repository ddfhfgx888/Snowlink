package auth

import (
	"bytes"
	"testing"
)

func TestToken(t *testing.T) {
	a := Derive(bytes.Repeat([]byte{1}, 32))
	b := Derive(bytes.Repeat([]byte{2}, 32))
	e1, e2 := bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{8}, 32)
	if len(Token(&a, e1)) != TokenLen {
		t.Fatal("length")
	}
	if !bytes.Equal(Token(&a, e1), Token(&a, e1)) {
		t.Fatal("not deterministic")
	}
	if bytes.Equal(Token(&a, e1), Token(&b, e1)) || bytes.Equal(Token(&a, e1), Token(&a, e2)) {
		t.Fatal("token must depend on key and session")
	}
}
