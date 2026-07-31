package aead

import (
	"encoding/hex"
	"testing"
)

func TestKDFValue(t *testing.T) {
	generatedKey := KDF(
		[]byte("Demo Key for KDF Value Test"),
		"Demo Path for KDF Value Test",
		"Demo Path for KDF Value Test2",
		"Demo Path for KDF Value Test3",
	)
	const expected = "53e9d7e1bd7bd25022b71ead07d8a596efc8a845c7888652fd684b4903dc8892"
	if actual := hex.EncodeToString(generatedKey); actual != expected {
		t.Fatalf("KDF() = %s, want %s", actual, expected)
	}
}
