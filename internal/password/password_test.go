package password

import (
	"errors"
	"strings"
	"testing"
)

func check(t *testing.T, password, stored string, want bool) {
	t.Helper()
	got, err := Check(password, stored)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("Check(%q) = %v, want %v", password, got, want)
	}
}

func TestHashAndCheck(t *testing.T) {
	const right = "casă cu grădină"
	stored, err := Hash(right)
	if err != nil {
		t.Fatal(err)
	}
	check(t, right, stored, true)
	check(t, "casa cu gradina", stored, false)
	check(t, "", stored, false)
	// Another keyboard writes "ă" as "a" and a separate mark.
	check(t, "casa\u0306 cu gra\u0306dina\u0306", stored, true)

	other, err := Hash("casa\u0306 cu gra\u0306dina\u0306")
	if err != nil {
		t.Fatal(err)
	}
	check(t, right, other, true)

	again, err := Hash(right)
	if err != nil {
		t.Fatal(err)
	}
	if again == stored {
		t.Error("the same password gave the same text twice")
	}
}

// Made by the reference program: argon2 somesalt -id -t 2 -k 65536 -p 1.
func TestReadsOtherSettings(t *testing.T) {
	check(t, "password", "$argon2id$v=19$m=65536,t=2,p=1$c29tZXNhbHQ$CTFhFdXPJO1aFaMaO6Mm5c8y7cJHAph8ArZWb2GRPPc", true)
}

func TestLength(t *testing.T) {
	if _, err := Hash("ășțîâășțîâă"); !errors.Is(err, ErrTooShort) {
		t.Errorf("got %v, want ErrTooShort", err)
	}
	if _, err := Hash("ășțîâășțîâăș"); err != nil {
		t.Error(err)
	}
	if _, err := Hash(strings.Repeat("x", maxBytes+1)); !errors.Is(err, ErrTooLong) {
		t.Errorf("got %v, want ErrTooLong", err)
	}
}

func TestOldRomanianKeyboards(t *testing.T) {
	comma, cedilla := "\u0219i \u021bara \u0218i \u021aara", "\u015fi \u0163ara \u015ei \u0162ara"
	stored, err := Hash(cedilla)
	if err != nil {
		t.Fatal(err)
	}
	check(t, comma, stored, true)
	check(t, cedilla, stored, true)
	check(t, "si tara Si Tara", stored, false)
}

func TestDamagedTextIsAnError(t *testing.T) {
	stored, err := Hash("twelve or more")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"empty":           "",
		"cut off":         stored[:len(stored)-5],
		"no passes":       strings.Replace(stored, "t=3", "t=0", 1),
		"no lanes":        strings.Replace(stored, "p=4", "p=0", 1),
		"too much memory": strings.Replace(stored, "m=65536", "m=4294967295", 1),
		"extra text":      strings.Replace(stored, "p=4", "p=4,x=1", 1),
		"another kind":    strings.Replace(stored, "argon2id", "argon2i", 1),
	} {
		if ok, err := Check("twelve or more", text); err == nil || ok {
			t.Errorf("%s: got %v, %v", name, ok, err)
		}
	}
}

func TestCommonPasswords(t *testing.T) {
	for _, easy := range []string{"password1234", "Password1234", "qwerty123456", "aaaaaaaaaaaa", "121212121212"} {
		if _, err := Hash(easy); !errors.Is(err, ErrCommon) {
			t.Errorf("%s: got %v, want ErrCommon", easy, err)
		}
	}
	if strings.ToLower(common) != common || !strings.HasSuffix(common, "\n") || strings.Contains(common, "\r") {
		t.Error("common.txt isn't in the form that isCommon expects")
	}
}

func TestDummy(t *testing.T) {
	first := Dummy()
	second := Dummy()
	if err := CheckFormat(first); err != nil {
		t.Fatalf("CheckFormat(Dummy()): %v", err)
	}
	if first == second {
		t.Error("Dummy returned the same hash twice")
	}
	check(t, "casă cu grădină", first, false)
}
