package service_test

import "crypto/sha256"

// testHash is a stand-in card hash, unique per seed ID, for tests where the
// card itself does not matter: every credential is enrolled with a card.
func testHash(id string) []byte {
	h := sha256.Sum256([]byte("test-card|" + id))
	return h[:]
}
