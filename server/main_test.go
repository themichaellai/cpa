package main

import (
	"os"
	"sync"
	"testing"
)

// TestMain caches hashPassword: argon2 takes ~80ms per call and the tests
// reuse a few passwords, so each is hashed with the real parameters once.
func TestMain(m *testing.M) {
	real := hashPassword
	var mu sync.Mutex
	cache := map[string]string{}
	hashPassword = func(password string) string {
		mu.Lock()
		defer mu.Unlock()
		if h, ok := cache[password]; ok {
			return h
		}
		h := real(password)
		cache[password] = h
		return h
	}
	os.Exit(m.Run())
}
