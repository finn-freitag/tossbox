package model

import (
	"encoding/json"
	"testing"
)

// New installs block private notification targets; an explicitly stored
// choice (including false from before the default changed) is kept.
func TestNotifyBlockPrivateTargetsDefault(t *testing.T) {
	if !DefaultSettings().NotifyBlockPrivateTargets {
		t.Fatal("default must block private targets")
	}
	for raw, want := range map[string]bool{
		`{"notify_block_private_targets":false}`: false,
		`{"notify_block_private_targets":true}`:  true,
		`{"password_length":30}`:                 true, // never stored: the default applies
	} {
		st := DefaultSettings()
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			t.Fatal(err)
		}
		if st.NotifyBlockPrivateTargets != want {
			t.Errorf("%s: got %v", raw, st.NotifyBlockPrivateTargets)
		}
	}
}
