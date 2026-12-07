package main

import (
	"os"
	"sync"
	"testing"

	"github.com/pressly/goose/v3"
)

// TestMain caches hashPassword: argon2 takes ~80ms per call and the tests
// reuse a few passwords, so each is hashed with the real parameters once.
func TestMain(m *testing.M) {
	uncached := hashPassword
	var mu sync.Mutex
	cache := map[string]string{}
	hashPassword = func(password string) string {
		mu.Lock()
		defer mu.Unlock()
		if h, ok := cache[password]; ok {
			return h
		}
		h := uncached(password)
		cache[password] = h
		return h
	}
	// The property test migrates a fresh database for every case.
	goose.SetLogger(goose.NopLogger())
	os.Exit(m.Run())
}
