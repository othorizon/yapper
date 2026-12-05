package server_test

import (
	"os"
	"testing"
)

// testDatabaseURL returns TEST_DATABASE_URL, or skips the test when it is unset.
// These tests drop and recreate the public schema, so they must never fall back
// to a shared database such as the developer's blurt_team.
func testDatabaseURL(t *testing.T) string {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL is unset; set it to a throwaway database (these tests drop its public schema)")
	}
	return dbURL
}
