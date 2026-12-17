package core

import "testing"

// A superseded upload only deletes its object when the key is its own
// (restic snapshot), never the shared name of local/S3 objects.
func TestOwnsOwnKey(t *testing.T) {
	id := "3f1c0a9e-0000-4000-8000-000000000001"
	for key, want := range map[string]bool{id: false, "": false, "abcd1234:" + id: true} {
		if got := ownsOwnKey(id, key); got != want {
			t.Errorf("ownsOwnKey(%q) = %v, want %v", key, got, want)
		}
	}
}
